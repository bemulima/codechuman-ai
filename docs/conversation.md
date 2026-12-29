# Conversations across turns

Run `go run ./examples/conversation`. In the [example](../examples/conversation/main.go) the learner changes JavaScript to Go while the question about their goal is still open. They then ask about courses during review. The catalogue returns results and the plan still needs a decision.

## Separate the thread, task and message

A thread can contain several tasks. Give each task a unique run ID within its tenant, even across chats. A new task leaves the previous one available to resume. Use another ID for each [approval](interrupts.md). Keep the original scope and pinned release for each continuation.

The host authenticates the user, classifies each message and decides what the user is replying to. A button or an application-validated model suggestion can provide the kind of turn. Treat ambiguous text as a request to clarify. A bare “yes” must never select an approval or fill in a guessed value. Persist the original event, interpretation and target ticket in the host inbox before processing. Never reclassify a redelivery against a newer prompt.

## Start and resume a task

Compile a [collection](subgraphs.md) with the field names the application recognizes. Keep private answers under immutable draft references. Use the existing [PostgreSQL adapter](checkpoints.md) for restart recovery. No additional SDK tables are needed. Both built-in stores implement `checkpoint.TimedStore`. The process-local memory store is for tests and development.

```go
session := conversation.Session{
    Run:       checkpoint.Run{Store: store, Scope: scope, TTL: time.Minute},
    Questions: questions,
    Authorize: checkAccess,
    Stage:     prepareVersion,
}
first, err := session.Start(ctx, conversation.Draft{
    Ref: "draft/1", Missing: []string{"topic", "goal"},
})
```

On success render `first.Prompt` and `first.Field` in the user's language. Bind the outgoing question to `first.Ticket` in trusted storage. Waiting holds no lease. Use `session.Resume(ctx)` to read the current snapshot after a restart. Missing tasks return `checkpoint.ErrNotFound`. Reusing a run with a different actor, subject, thread, boundary, release or collection returns `checkpoint.ErrConflict`.

`Authorize` checks the authenticated principal, scope, permitted kind and event before a lookup, including terminal reads. The application must also check ownership of the exact inbound message and its target. The ticket digest identifies a version. Possessing it grants no access. Keep the application inbox, drafts and business records under their existing access controls.

## Handle an incoming message

```go
next, err := session.Respond(ctx, conversation.Turn{
    ID:     messageID,
    Ticket: ticketFromTheOriginalQuestion,
    Kind:   conversation.Correct,
    Fields: []string{"topic"},
})
```

| Turn | Effect on the draft and next prompt |
| --- | --- |
| `Answer` | Stage one or more verified missing fields. A user can answer a later question first. |
| `Correct` | Stage a correction to previously resolved fields. Reopen dependent questions when the correction invalidates earlier answers. |
| `Clarify` | Keep the current field and return `Rephrase`. Further uncertainty prompts `OfferHelp` so the host can offer choices or assistance. |
| `Explain` | Return `ExplainField` for the pending field. The host supplies the explanation. |
| `Repeat` | Present the same prompt again without staging a draft or rerunning a read. |
| `Seal` | Freeze a complete draft in `Review`. The terminal snapshot can be used to open a separate approval. |
| `Cancel` | Close this task without executing the business action. |

Every accepted turn issues a new ticket, including clarification and repeat. `Resume` preserves it. A message can fill several missing fields together or correct several existing ones. Resolve conflicting interpretations in the application before accepting a turn.

Only `Answer` and `Correct` invoke `Stage`. Load the authorized original message with `Edit.Access.EventID` and the private draft with `Edit.Before.Ref`. Check supporting evidence, field permissions, current source versions and business rules. Reject uncertain claims. Prepare an immutable candidate under `Edit.Key`, which is stable across retries. Return a fresh opaque reference and the complete set of still-required fields. Each named edit must be resolved. Other unanswered fields must stay pending. The host can reopen additional questions. Access is checked again before saving.

A process can stop after staging and before the checkpoint changes. Keep the previous version readable and treat the checkpoint reference as the only current draft. Staging must be idempotent and free of business effects. Never assign a course, send a reply or publish a new fact in this callback. For actual writes, use the authorized owner and receipt contract in [approvals](interrupts.md). Once sealed, use that review's revision protocol for any further changes.

## Answer a separate question

Pass the authenticated thread, a registered [read agent](agents.md), a stable event ID, a read-specific authorization callback and an `agent.Turn` to `conversation.Ask`. See the [catalogue implementation](../examples/conversation/catalogue.go).

```go
read := session.Run
read.Scope.Boundary = catalogueBoundary
err := conversation.Ask(ctx, read, catalogue, conversation.Read[Query]{
    ID:        questionEventID,
    Authorize: checkCatalogueAccess,
    Turn:      approvedReadTurn,
})
```

The read uses a separate run derived from tenant, thread and event ID. Reserve the `question.v1/` run prefix. The foreground run ID can change without repeating the read. The read scope and release must match its original admission on retries. Only the approved question and registered read names go to the gateway. The SDK never loads the draft, consults the approval or sends chat history to answer the question.

Authorize the read independently and keep the typed input specific to the chosen operation. A catalogue query can continue when a required profile service for a progress query is down. Authorization runs again before the host accepts the reply. Use the original event as the host's outbox key. Optional `Read.Recovery` enables [receipt-based recovery](resilience.md). A failed or unsupported read leaves the foreground task intact. Use `Resume` or `Gate.Inspect` to find the current prompt when the user returns.

## Remembering a preference

A correction changes this draft only. To carry a preference into a later task, create an explicit [memory candidate](memory.md) from verified evidence. The host chooses the minimum permitted scope and obtains a separate decision. Opening, editing or sealing a draft never publishes a memory fact.

## Recovery and privacy

- The checkpoint holds the prompt kind, revision, missing-field mask, opaque draft reference and digests for the latest event. A reference can contain 1–96 ASCII letters, digits and characters from `_./-`. Do not put answers or personal details in a reference.
- An exact replay of the most recently accepted turn returns `ErrDuplicate`. Reusing that ID with a different turn returns `checkpoint.ErrConflict`. Older tickets are stale or the task is complete. Always preserve the original ticket. Full message history, long-term deduplication and exactly-once reply delivery belong to the host.
- `ErrInvalid` indicates malformed input or a bad draft. `ErrTransition` rejects a choice that does not fit the current state. `checkpoint.ErrBusy` means another worker holds the lease. After a lost reply check the current state before retrying. Never substitute a newer ticket.
- The [integration test](../checkpoint/postgres/conversation_test.go) exits one worker after staging and another after the checkpoint save. It verifies a single private version, duplicate rejection and a correction that preserves the outstanding question. Run it with the [PostgreSQL test instructions](checkpoints.md#test-a-real-restart).
