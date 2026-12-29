# Memory and consent

Run `go run ./examples/memory` to try the [complete offline example](../examples/memory/main.go). A learner permits terminal examples in two Go chats. That preference has no effect on a Python chat. The application then withdraws permission and tests an old search hit.

Memory is opt-in. The SDK never scans history, imports [conversation drafts](conversation.md) or automatically adds facts to model requests. A checkpoint records where a process should resume. A memory slot contains one currently approved value, such as a formatting preference. Fetch authoritative business state such as balances, roles and progress from its owner.

## Choose a slot

A slot identifies a single value by tenant, agent, subject, boundary, purpose, reach and versioned key. All scope strings, including the current thread, must be present. Reconstruct them from trusted records on every request. Authenticate the caller from the request context. Temporary scopes cannot use durable memory.

```go
slot := memory.Slot{
    Scope: memory.Scope{
        Tenant: tenantID, Agent: "guide", Subject: learnerID,
        Boundary: projectID, Purpose: "tutorial", Thread: chatID,
    },
    Key: "command.format.v1",
}
engine := memory.Engine[Preference]{
    Store:     store,
    Authorize: checkAccess,
    Verify:    checkEvidence,
    Validate:  checkPreference,
}
```

The default `ThreadOnly` binds the slot to this chat. For an explicit request to remember across chats, choose `AcrossThreads` **before** proposing. It creates a distinct slot with the same tenant, agent, subject, boundary, purpose and key. The original thread remains bound to the decision. Recheck access for each destination. There is no wildcard or automatic fallback across slots. To change reach, create a separate candidate and decide whether the earlier slot should also be removed.

## Verify a candidate

The application may extract a suggestion from an authenticated message, a form or a model response. Require supporting evidence. Only propose information the person actually supplied. Never store credentials, complete messages, private solutions, unrestricted model text or instructions disguised as preferences.

Three application callbacks enforce policy. They must be concurrency-safe, side-effect free and respect cancellation.

| Callback | Responsibility |
| --- | --- |
| `Authorize(ctx, access)` | Check identity, operation, subject, destination thread, reach and purpose before any lookup. Reserve `Inspect`, `Revoke` and `Forget` for authorized management. |
| `Verify(ctx, evidence)` | Verify source ownership, access and exact source revision against current owner data. During confirmation and recall, also require a live user decision matching the entire ticket and permitting this use. A decision ID alone proves nothing. |
| `Validate(ctx, evidence, value)` | Enforce allowed keys, the typed schema and allowed values. Compare the value with its source. Reject unsupported inferences, secrets and sensitive content. |

```go
candidate := memory.Candidate[Preference]{
    Slot: slot, Expected: 0,
    Source: memory.Source{Ref: messageRef, Revision: messageRevision},
    Value: Preference{Format: "terminal"},
    ExpiresAt: deadline,
}
ticket, err := engine.Propose(ctx, candidate)
```

Use a stable, lossless JSON representation of at most 4096 bytes. The SDK checks round trips through the Go type. Update the versioned key when changing the schema. Source and decision references are opaque identifiers of 1–128 ASCII letters, digits or characters from `_./:-`. Treat digests and handles as sensitive metadata.

`Propose` checks the current revision, source and value without writing the candidate. Keep the candidate privately while awaiting a decision. Show the value, source, intended use, destination scope and expiry. Rejecting the proposal simply discards it. Keep the existing confirmed value unchanged. An [approval gate](interrupts.md) can coordinate the review. The host still needs a durable record of consent for subsequent reads.

```go
// After an authenticated decision covering the exact displayed candidate.
ref, err := engine.Confirm(ctx, candidate, memory.Consent{
    Ticket: ticket, Ref: approvedDecisionID,
})
```

The ticket covers the slot, originating thread, intended new revision, source, value and absolute expiry rounded down to milliseconds. The host must verify this decision again at confirmation. Use `Expected: 0` only for a new slot. For a correction, use the revision of the fact the person actually reviewed. Reuse identical inputs after a lost acknowledgement. The same live confirmation is idempotent. A competing update returns `ErrConflict`. Resolve the conflict with the person instead of rebasing an old decision.

## Read and withdraw

| Call | Behavior |
| --- | --- |
| `Recall(ctx, slot)` | Retrieve the current authorized value, revision, source and expiry by structured key. No search engine is required. |
| `Resolve(ctx, slot, ref)` | Accept an untrusted ID and revision as a hint. A stale hit cannot select another version or supply its own content. |
| `Inspect(ctx, slot)` | Return the authorized management view with the revision and status only. |
| `Revoke(ctx, slot, ref)` | Withdraw access and clear the value, origin, source and grant references. |
| `Forget(ctx, slot, ref)` | Erase a confirmed, expired or revoked value. Preserve a revision marker to block late replay. |

Recall and resolution recheck the owner evidence and read the authoritative row again after validation. If a correction, expiry or withdrawal intervenes, no value is returned. A missing, non-current or withdrawn reference produces `ErrNotFound`. Authorization errors and outages propagate. For optional personalization the host can omit the fact and continue. Required data must remain unavailable until it can be verified.

Use `Resolve` again before disclosing a delayed answer. If the check fails, discard any derived output that depends on the fact. No library can withdraw data already delivered. Never pass raw index snippets straight to a model.

See [search and events](search.md) for optional ranking, explicit export permissions, an outbox and cleanup of stale projections.

For withdrawal, invalidate the owner's grant and use the exact current reference. After `Revoke`, pass its returned reference to `Forget` if requested. Both operations require management authorization even when the original evidence service is offline. A marker retains only the slot digest, revision and status. Re-enabling a preference requires the current marker revision and fresh consent. Deleting a fact does not delete the original message or the host's records.

## Storage and recovery

Use `&memory.InMemory{}` for local tests. For durable storage apply [schema.sql](../memory/postgres/schema.sql) once via the application's migration tooling. Import `github.com/bemulima/codechuman-ai/memory/postgres` and pass `postgres.Store{DB: db}`. The application supplies the driver and a trusted schema. The SDK never migrates at startup. The table is independent of the checkpoint schema and needs no search extensions.

The adapter stores one current row per slot with the bounded JSON value as text. Protect database access, logs and backups accordingly. Writes check the revision and deadline while holding the slot lock. Expired values are hidden on read and can be cleared with `Forget`. The host owns retention schedules, physical cleanup, replicas, search indexes and backups. Reapply withdrawals before serving a restored copy. Do not remove markers while old decisions can still replay.

Custom adapters must implement [Store](../memory/store.go), apply `Record.At` on reads and call `CheckTransition` atomically with the write. Keep low-level storage private. It bypasses the engine's application callbacks.

The [PostgreSQL test](../memory/postgres/postgres_test.go) uses a private Unix socket, exits a worker after commit and tests concurrent corrections, expiry under a lock and withdrawal during retrieval. Run as a non-root user on Unix with PostgreSQL 16 binaries in PATH.

```sh
go test -race ./memory/... ./examples/memory
go test -race -tags=integration -count=1 -v ./memory/postgres
```
