# Checkpoints and recovery

A checkpoint records the next step of one execution. It can hold a short reference to a private result. The application owns that result and the original request. A later worker supplies the same authorized request and pinned release.

Run `go run ./examples/recovery` to try the [order status example](../examples/recovery). The first read fails, the host rebuilds the agent, and the next attempt returns the status. The model runs once. The capability checks current access on both attempts.

## Process a turn

Use an existing [agent](agents.md) with a host-owned `database/sql` pool and a trusted request. The application must authenticate the caller, check access to the run and approve the text sent to the model on every attempt.

```go
run := checkpoint.Run{
    Store: postgres.Store{DB: db},
    TTL:   time.Minute,
    Scope: checkpoint.Scope{
        Tenant: tenantID, RunID: eventID, Thread: threadID,
        Actor: callerID, Subject: accountID, Boundary: orderID,
        Release: policyRelease,
    },
}
err := assistant.Process(ctx, run, agent.Turn[OrderQuery]{
    Question: question,
    Input:    query,
    InputRef: requestRevision,
    Accept: func(ctx context.Context, reply flow.Reply) error {
        return outbox.StageOnce(ctx, tenantID, eventID, reply)
    },
})
```

The example names `OrderQuery` and `outbox.StageOnce` stand for application code. The host must stage the reply durably and idempotently under the same tenant and run ID. An implementation should reject a different payload under an existing key. Use a separate delivery mechanism to send a staged reply. A duplicate processor should look up the original receipt.

- Pick a unique, stable run ID within each tenant. Reuse it for retries of that event. A new question needs a new ID.
- Bind the authenticated thread, actor, subject, goal or other access boundary, and positive release number. Keep old releases available. Change the release when updating handlers, policies or the underlying model configuration.
- Set `InputRef` to the immutable identity and revision of all relevant application arguments. The SDK cannot infer the semantics of arbitrary Go values. It includes the question, input reference, agent name and version, gateway key, instructions and all compiled flow references in the binding. Changing any of them conflicts with the original execution.
- Keep the host callback idempotent and use deadlines below the lease duration. A canceled context cannot undo an operation already sent.

## Recovery boundaries

The only model output in this agent protocol is an allowed read name. The SDK saves that choice before calling the capability. It never saves a question, model transcript, typed input or reply body to the checkpoint table.

| Last committed state | Behavior on another attempt |
| --- | --- |
| New execution | Record `selecting` before invoking the gateway. |
| `selecting` | Stop with `ErrUncertain`. The provider may already have processed the request. |
| `read` with an allowed intent | Recheck capability access and execute the read again. Skip generation. |
| `accepting` | Stop with `ErrUncertain`. Check the host receipt before deciding how to continue. |
| `accepted` or `unrouted` | Return `ErrCompleted`. The gateway, read and acceptance callback are skipped. |

A failed read retains the saved choice. Only use read callbacks that can run again. When a model first returns an unsupported choice, `Process` records a terminal outcome and returns `agent.ErrNoRoute`. A terminal replay returns `checkpoint.ErrCompleted`.

Match errors with `errors.Is`. Prioritize `ErrUncertain` over an underlying gateway or transport error. When a store acknowledgement is lost, reload the same execution after its lease expires. A pending marker requires reconciliation even if the worker might have stopped before dispatch. `Process` leaves receipt checks to the host. For opt-in reconciliation and persistent attempt limits, use [ProcessWithRecovery](resilience.md). External effects require the owner's idempotency and receipt contract.

| Store error | Host action |
| --- | --- |
| `ErrBusy` | Leave the active worker in charge. Reschedule after the lease if necessary. |
| `ErrLost` | Stop this worker. Discard its uncommitted output. |
| `ErrConflict` | Verify the original scope, inputs and release. Never silently replace the binding. |
| `ErrInvalid` | Check required fields, TTL, and state limits. |
| `ErrCompleted` | Treat as a duplicate and consult the host's terminal result if needed. |

## Storage

For tests, use `&checkpoint.Memory{}`. It is local to one process. For PostgreSQL, apply [schema.sql](../checkpoint/postgres/schema.sql) once through the host's migration tooling. The same SQL is available in `postgres.Schema`. The adapter does not create tables at startup. Supply a pool that uses one trusted schema on every connection. The application provides the SQL driver. The integration suite uses `github.com/lib/pq` only in its test build.

The table contains digests, a monotonic revision, a database-clock lease, the current step, a bounded reference, terminal status and update time. Treat digests and references as sensitive metadata. Use a dedicated schema and restrict access to trusted workers. Never expose a lease or binding as an authorization token. Retain a completed execution for at least the maximum redelivery window. Removing its row removes duplicate protection. Keep unresolved rows until reconciled.

Every successful acquisition and save advances the revision. Saves and releases must still hold the current revision, state and unexpired lease. A terminal save releases ownership atomically. No transaction spans model or application calls. The lease is fixed for the attempt. Set it in whole milliseconds between one millisecond and 24 hours. An expired worker may still be running, but it cannot commit a checkpoint. External systems require their own idempotency checks.

## Custom execution

Use `checkpoint.Run.Do(ctx, definition, input, work)` for a custom flow. Supply stable, deterministic JSON projections for the versioned definition and input. Unexported fields and custom encoding affect identity. Inside the callback, use `cursor.State()` to choose the next step, then `cursor.Save(ctx, checkpoint.State{Step: "deliver", Ref: resultID})` to persist progress. Store only an opaque result ID or a validated operation name in `Ref`. Mark a final state with `Done: true`. Each save commits independently. The cursor is synchronous and valid only inside that callback.

Applications with an existing durable runtime can implement [checkpoint.Store](../checkpoint/store.go) against their canonical execution records. Use one storage authority per run. Keep legacy keys and previously accepted work on their original path until compatibility is verified.

### Resume and conditional saves

[Interactive approvals](interrupts.md) require the optional `checkpoint.TimedStore` interface. Both built-in adapters implement it with the original v1 schema. An existing `Store` still supports ordinary turns. `Run.Resume` only opens a known execution. Missing keys return `ErrNotFound` without creating a row. A completed execution with the same binding can be read through this path without taking a lease or changing the revision. Its cursor rejects saves with `ErrCompleted`.

`Cursor.SaveUntil(ctx, next, deadline, fallback)` tests the lease and the deadline under the same lock using the store clock. Only a strictly earlier instant selects `next`. Supply a positive millisecond-aligned instant and two valid states. Check `cursor.State()` after success. The fallback can preserve an active proposal or close it. Both choices advance the revision.

## Test a real restart

The standard suite runs without PostgreSQL. On a Unix host with PostgreSQL 16 binaries `initdb` and `postgres` in PATH, run the opt-in test as a non-root user.

```sh
go test -race -count=1 ./...
go test -tags=integration -race -count=1 -v ./checkpoint/postgres
```

The integration test creates a disposable cluster with a private Unix socket, disables TCP and applies the schema there. It exits a child process immediately after committing the selection. A fresh agent using a different pool resumes after lease expiry. Database counters verify one model invocation, one read and one acceptance across the crash, restart and duplicate. Other cases cover simultaneous acquisition, competing saves and expiration while waiting for a row lock.

The [approval test](../checkpoint/postgres/interrupts_test.go) also exits one process while waiting and another after the owner commits. It checks access after restart, competing decisions, receipt recovery and a deadline crossed while waiting for a row lock.
