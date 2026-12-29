# Wait for a human decision

Run `go run ./examples/approval` for a [complete example](../examples/approval/main.go). The buyer changes a quantity from one to two. The first approval button becomes stale. The shop records a single order even though its response gets lost.

Use an `interrupt.Gate[T]` in trusted Go code alongside an agent. The model may suggest a draft. The application controls the action, the permitted choices and the transition from a user event to a decision. A read flow, a YAML manifest or text produced by a model cannot authorize a purchase.

## Open a review

Allocate one stable run ID for this logical operation. Keep it separate from the model turn and other approvals in the same conversation. Store each draft privately with its revision and expiry before calling `Open`. Keep earlier versions until the new checkpoint is confirmed. An ambiguous save can be resolved with `Inspect`.

```go
gate := interrupt.Gate[Order]{
    Run: checkpoint.Run{
        Store: postgres.Store{DB: db},
        Scope: authenticatedScope,
        TTL:   time.Minute,
    },
    Action:    "order.create",
    Authorize: checkCurrentAccess,
}
proposal := interrupt.Proposal[Order]{
    Revision:  1,
    Payload:   draft,
    ExpiresAt: deadline,
    Allowed:   interrupt.Approve | interrupt.RequestRevision | interrupt.Cancel,
}
review, err := gate.Open(ctx, proposal)
```

Return control after a successful call. Waiting holds no worker, database connection or lease. The TTL bounds each individual attempt. The proposal deadline can be much later. Use the existing [PostgreSQL schema](checkpoints.md) for cross-process recovery. A process-local `checkpoint.Memory` is suitable for tests. Custom stores must implement `checkpoint.TimedStore`.

- Reconstruct the tenant, run, thread, actor, subject, boundary and positive release from trusted application records on every request. `Authorize` receives the scope, action, purpose and, for decisions, the selected choice. Verify the authenticated participant, permissions and event context on every call, including reads of completed results. Bind the UI response to the intended message and review in your application.
- Use an immutable, deterministic JSON projection with every field relevant to consent, including source versions, quantities, prices and currency when applicable. Omitted fields and custom encoding affect identity. Keep the exact approved projection available for recovery.
- Send the user the matching draft and associate its `Ticket` with that specific review. The ticket digest covers the run binding, revision, payload, allowed choices and absolute deadline rounded down to UTC milliseconds. A ticket identifies a version and grants no access. Never replace a submitted ticket with the latest one.
- The checkpoint stores digests, status, revision, expiry, allowed choices and optionally an opaque receipt reference. The draft stays in host storage. Treat all identifiers and digests as sensitive metadata.

## Accept a decision

| Current state | Authenticated call | Result |
| --- | --- | --- |
| New | `Open(ctx, proposal)` | `Waiting` |
| Waiting | `Decide(ctx, ticket, interrupt.RequestRevision)` | `RevisionRequested` |
| RevisionRequested | `Revise(ctx, ticket, replacement)` with a higher revision | `Waiting` with a new ticket |
| Waiting | `Decide(ctx, ticket, interrupt.Cancel)` | `Cancelled` |
| Waiting | `Decide(ctx, ticket, interrupt.Approve)` | `Approved` with no business effect |
| Waiting, RevisionRequested or Approved | `Inspect(ctx)` or a valid transition at or past the deadline | `Expired` |
| Approved | `Execute(ctx, proposal, owner)` after fresh checks | `Dispatching`, then `Applied` on a verified receipt |
| Dispatching | `Execute(ctx, proposal, owner)` | Receipt lookup only |

Offer only the choices in `Allowed`. Each decision must select exactly one. A replacement needs its own explicit approval. The previous request must still be live when a replacement is admitted. An already expired replacement leaves a live request intact. Expiry is lazy. The store checks time under the write lock, including after validation. No scheduler is required.

`Inspect` returns the authorized status, including terminal results. `Open` with an identical active draft preserves the current decision. A changed ticket returns `ErrStale`. Disallowed choices and wrong states return `ErrDecision` and `ErrTransition`. A terminal cancellation or successful delivery prevents further decisions. An expired ticket returns `ErrExpired`. A competing worker may receive `checkpoint.ErrBusy`. Reload the original review after the active attempt ends. For missing runs or binding drift, stop and check the trusted context.

For a [typed child](subgraphs.md), keep its host-owned pin, set `Run.Scope.RunID` to the pin ID, match its release and set `Gate.Child`. Rebuild the parent and use `subgraph.Resume` with the original input and pin before entering the child after a restart. The checkpoint binds the complete pin. Use a distinct step for each review.

For an independent question while a review is pending, use [conversation.Ask](conversation.md#answer-a-separate-question) with the read's own boundary and message ID. Leave the approval untouched. Return to it with `Inspect` and check its current status before displaying any buttons.

## Apply an approved action

Supply an `interrupt.Owner[Order]` with three callbacks. Only the owner can guarantee that its own write and receipt agree.

1. `Validate` reads current source state. Compare the item, price, version and other business constraints to the approved draft. Return an error on drift or unavailable required data. The gate checks access and the proposal again, then saves a dispatch marker before invoking the owner.
2. `Commit` must check authorization, business preconditions and expiry atomically with the effect. Deduplicate on `op.Key()`, persist the complete operation and receipt with the effect and reject conflicting uses of the same key. Return a committed `interrupt.Receipt{Operation: op, Ref: id}`. Use a non-sensitive reference of 1–96 ASCII letters, digits or characters from `_./-`.
3. `Lookup` reads authoritative evidence for the original operation without issuing a new command. Verify ownership and return the stored operation as recorded. Never manufacture a match by copying the incoming operation over a different receipt.

An error, missing receipt or mismatch after dispatch leaves the outcome uncertain. Check `errors.Is(err, checkpoint.ErrUncertain)` and inspect the original run. If it is still dispatching, retrying `Execute` only checks the receipt, even past expiry. A crash between marking dispatch and sending can leave no receipt. Keep the run unresolved for owner reconciliation. Creating a second run or blindly resending could duplicate an effect. If a final save succeeded despite a lost reply, `Inspect` returns `Applied`.

The [PostgreSQL integration test](../checkpoint/postgres/interrupts_test.go) kills workers at both waiting and dispatch boundaries. The [unit tests](../interrupt/execute_test.go) also exercise revoked access, an edited payload, timeouts, an expired approval and mismatched receipts.
