# Failure handling

The [receipts example](../examples/receipts/main.go) simulates two successful operations whose acknowledgements never arrive. The gateway chooses a read and the application stages a reply. The agent verifies each receipt and completes the turn with one call to each owner.

```sh
go run ./examples/receipts
```

## Bound the cost of a read

Create a policy and a shared dependency guard in the host. A guard belongs to one upstream service or failure domain. Use the same guard for all calls competing for that service's capacity. Keep catalogue and profile limits independent.

```go
policy := resilience.Policy{
    MaxAttempts:    3,
    AttemptTimeout: 250 * time.Millisecond,
    Budget:         2 * time.Second,
    Backoff:        20 * time.Millisecond,
    MaxBackoff:     200 * time.Millisecond,
}
profile, err := resilience.NewDependency(8, 4, 15*time.Second)
if err != nil {
    return err
}
guarded, err := capability.Protect(profileSource, profile, policy)
if err != nil {
    return err
}
```

Register `guarded` as a required or optional source. In this example eight calls may run concurrently. Further calls fail immediately. Four transient failures without a success open the circuit for 15 seconds. One probe is admitted after the cooldown. Its success restores normal operation. An older in-flight response cannot reset an opened circuit. These limits are local to the process.

A protected source can degrade to the existing optional-source fallback after an outage, a local timeout or a capacity rejection. A parent cancellation, access denial or a joined error containing multiple causes stops the operation. Only put a source in the optional list if the host can safely answer without that source. Authorization must be independent of optional data.

For a separate read-only operation, use `policy.Read(ctx, fn)`. Pass the provided context through the entire call chain. Only `resilience.ErrUnavailable` (also `capability.ErrUnavailable`) and `context.DeadlineExceeded` with a live parent allow another attempt. The circuit-open and concurrency-limit errors shed load immediately. The callback must observe the deadline. The SDK runs it synchronously and rejects late results. It cannot stop a callback that ignores its context.

The policy counts the initial attempt. Configure 1 to 16 attempts and a positive per-attempt timeout within a total budget of at most 24 hours. For multiple attempts provide a positive base delay and a maximum delay between the base delay and the budget. The delay doubles up to the cap, with random jitter over the upper half of the interval. Backoff honors cancellation and consumes the time budget. Nested SDK reads inherit the outer retry owner and may shorten their timeout. Disable independent retries in clients where appropriate.

## Reconcile a checkpointed turn

Use [checkpoint.Run and agent.Turn](checkpoints.md) as for `Process`. The time budget must be shorter than the checkpoint lease. The host authenticates the user, checks the current boundary and release, and authorizes disclosure to the model on every invocation.

```go
err := assistant.ProcessWithRecovery(ctx, run, turn, agent.Recovery{
    Policy: policy,
    Lookup: owners.Lookup,
    Trace:  observeAttempt,
})
```

`Lookup` is a trusted host callback with signature `func(context.Context, agent.Operation) (agent.Receipt, error)`. It reads the authoritative owner's record. `Trace` is optional and receives a stage and attempt number without payloads or identifiers.

### Owner contract

1. Inside the model gateway or the turn's `Accept` callback, obtain the exact operation with `op, ok := agent.CurrentOperation(ctx)`. Use `op.Key()` for deduplication or map it to an existing owner key. The key stays stable across retries of that stage. Forward metadata separately from model messages.
2. At the owner, check current authorization, bind the key to the request and persist the outcome atomically with the effect. Reject a different payload under the same key. Keep these records through the full replay window.
3. On lookup, load the stored receipt by key and validate it against the original request. A receipt must identify the actual execution, request fingerprint, stage, attempt and, for new acceptance attempts, exact reply digest. Copying the lookup request into a success response without checking the owner's records defeats this protection.
4. Return the owner's verified outcome. The SDK compares the entire operation and rejects a different run, stage, attempt, payload or unregistered model choice.

| Outcome | Meaning and behavior |
| --- | --- |
| `agent.Applied` | The owner committed. A selection receipt supplies the allowed intent in `Receipt.Intent`. Acceptance receipts leave that field empty. The agent skips the committed operation. |
| `agent.NotApplied` | The owner guarantees that no effect occurred, no attempt remains in flight and the earlier attempt cannot commit later. Only an explicit transient failure with budget remaining permits another dispatch. A repeated acceptance requires fresh authorization, another pure read and an identical reply digest. |
| `agent.Unknown` | No reliable proof, including a missing record, pending result or unsupported lookup. Return `checkpoint.ErrUncertain` and keep the pending marker. |

`model.ErrUnavailable` is a transient signal for the gateway. A 429, 5xx or timeout alone never proves that the owner did no work. The built-in HTTP adapter does not invent an idempotency header or receipt service. Use a gateway or transport that implements the owner's protocol. Without proof, keep `Unknown`. An explicit malformed response, rejected request or invalid model input ends the turn without retry. A transient application acceptance failure can be signaled by `resilience.ErrUnavailable` or a deadline error.

### Restart behavior and limits

The total deadline applies to one invocation. Attempt counts survive restarts. The agent reserves a slot in the existing checkpoint before each provider dispatch, read, acceptance and lookup. A crash can consume a slot before the callback starts. Selection, read and acceptance each have a separate limit. Lookup attempts are counted for each pending dispatch. A new read after a verified negative acceptance also costs a read slot. An unavailable receipt lookup may retry as a read within that limit.

The agent persists its policy fingerprint and bounded counters in versioned checkpoint state. Resume with the same configuration. A previous `Process` read can continue under the new policy. A legacy pending selection or acceptance requires the original owner identity and a verified positive receipt to advance. No prior failure classification is assumed. Once the new format is saved, continue using `ProcessWithRecovery`. No schema change is required.

Match errors with `errors.Is`. Prioritize `checkpoint.ErrUncertain` over any underlying transport error. Keep unresolved records for reconciliation. `resilience.ErrExhausted` means the current stage has no remaining attempts. `agent.ErrNotApplied` means the owner ruled out the effect but a safe retry was not established. A changed binding or reply yields `checkpoint.ErrConflict`. Never manufacture a fresh run ID to bypass these safeguards. An operator must resolve remaining ambiguities using the owner's audit trail.

## Exercise crash recovery

The [PostgreSQL integration suite](../checkpoint/postgres/receipts_test.go) uses a temporary database and test owners. The first worker exits after the selection commits. The second verifies it, reads the data and exits after the reply commits. The third verifies acceptance. A duplicate then observes completion. The test checks dispatch counts separately from the owner's unique keys. See [integration prerequisites](checkpoints.md#test-a-real-restart).

```sh
go test -tags=integration -race -count=1 -v ./checkpoint/postgres
```

## Wait for capacity

Use one shared guard for reads competing for the same upstream limit.

```go
guard, err := resilience.NewWaitingDependency(8, 3, 15*time.Second, 100*time.Millisecond)
```

Check the error, then pass the guard to `capability.Protect` just like a
regular dependency. The attempt starts before admission. A slot becoming
available does not extend its deadline. A canceled waiter does not dispatch.
An open circuit returns ErrOpen immediately. Local queue expiry returns
ErrSaturated and consumes no circuit failure. Neither admission error is
retryable. A policy can still retry an actual transient read failure within
its original budget.

The wait limit applies per attempt. Zero is equivalent to NewDependency.
Callers compete for a released slot without FIFO guarantees. Limit incoming
workers separately to bound the number of waiting goroutines. Avoid stacking
two queues for the same dependency. Use this only for repeatable reads.
See the [delivery example](../examples/delivery).
