# Search and events

Run `go run ./examples/search` for a [complete offline example](../examples/search/main.go). A customer lets a coffee shop remember a drink. The index receives the category “coffee”. The order flow can read “small latte” only after the customer's grant and source pass a fresh check. When the customer withdraws consent, the old search document can remain visible to the index during cleanup.

## Choose the pieces

| Need | Use | External requirements |
| --- | --- | --- |
| Read a known fact | [Memory](memory.md) and `Engine.Recall` | None for the process-local store |
| Rank known candidates | [Finder](../search/search.go) with a `Ranker` | Your adapter, optionally [Manticore](../search/manticore) |
| Project authorized fields | [Projector](../search/projector.go) with a `Writer` | Your private slot catalogue and projection policy |
| Deliver a committed change | [Change](../events/change.go) and `events.Publish` | Your delivery mechanism or the [PostgreSQL outbox](../events/postgres) |
| Decouple workers | [JetStream](../events/jetstream.go) | An application-owned connection, stream and consumer |

All components are opt-in. The SDK starts no workers, provisions no services and performs no automatic migrations. You can connect the outbox directly to a projector. You can also use a different broker or consume committed changes from your existing storage.

## Read path

1. Reconstruct the authenticated scope in application code. Choose up to 32 slots in that exact scope. This API ranks a bounded set of known memory keys. Use a separate capability for unrestricted catalogue search.
2. `Finder.Authorize` must approve sending the specific query and any vector to the chosen service. `Engine.Recall` checks each slot, including source, consent and lifetime. `Allow` separately approves using that revision in this index. An excluded revision or missing fact is skipped. A failed permission check aborts the request.
3. The ranker receives the query and eligible ID/revision pairs. The finder discards foreign, stale and duplicate hits and rejects oversized replies. It checks `Allow` again and calls `Engine.Resolve` on each accepted hit. Only current typed values enter the result. A correction cannot silently substitute a different value.
4. Revalidate permission and evidence again before using delayed output. If a necessary fact disappears, discard the derived answer. Treat embeddings, queries, slot digests and projections as private. Keep the low-level ranker, writer and raw storage out of untrusted code.

```go
finder := search.Finder[Preference]{
    Engine: engine, Index: index, Allow: mayIndex, Authorize: maySendQuery,
}
hits, err := finder.Find(ctx, search.Query{Text: "coffee", Limit: 3}, slots)
```

The host supplies the policies and authenticated context. Missing optional dependencies can be isolated per operation. When search returns `search.ErrUnavailable`, the application may omit personalization or call `engine.Recall(ctx, knownSlot)` for a key independently permitted by the workflow. Authorization failures must propagate. Keep a separate time budget for fallback. An empty index result can mean a pending update. Direct reads and writes have no dependency on the ranker or broker.

## Indexing path

Maintain a private mapping from `ticket.Ref.ID` to an authorized `memory.Slot` before confirmation can emit a change. Keep the mapping available through withdrawal and cleanup. An ID is a lookup hint. The worker needs its own authorized context for management and for any permitted read. For existing data register the catalogue before enabling backfill.

```go
projector := search.Projector[Preference]{
    Engine: engine, Index: index, Slot: lookupSlot, Allow: mayIndex,
    Project: approvedFields,
}
```

- `Slot(ctx, id)` retrieves the private scope and key. The projector inspects the actual head before acting. It rejects mismatched IDs and future revisions.
- `Allow(ctx, slot, ref)` returns `false, nil` for a deliberate exclusion. Use an error when the policy service is unavailable. Denied projections are removed. A failed check is retryable by the worker.
- `Project(ctx, slot, fact)` returns a positive numeric document ID, approved text and optionally a vector. Assign one unique ID per **slot and revision** across the table. Persist that assignment, for example with a sequence and a unique constraint on the pair. Reuse it on retries. A new revision needs a fresh ID so a delayed write cannot overwrite the correction. Make projection deterministic and cache paid work under an authorized revision and model version.
- Permissions and the exact revision are checked again after projection and after the write. A withdrawal during a write triggers a cleanup attempt. Removing through revision N preserves newer revisions. Withdrawn, forgotten and expired heads need only management access for removal.
- A change in an external policy or grant does not itself write a memory row. Revoke the fact through the engine, or requeue its current change for a policy-only update. Reconcile interrupted or ambiguous writes periodically. Authorization protects the read path while physical cleanup catches up. Include old indexes, logs, backups and embedding services in retention planning.

## Optional Manticore adapter

```go
index, err := manticore.New("https://index.example.org", "preferences_v1", 3, transport)
if err != nil {
    return err
}
ddl := index.Schema() // Apply once through the application's migration tooling.
```

Use a trusted HTTPS endpoint and a transport with the required credentials. HTTP is accepted only for loopback IPs. The client refuses redirects, caps responses at 256 KiB and uses a three-second timeout. Set a shorter context deadline when appropriate. Keep clocks synchronized.

| Query fields | Ranking | Table dimensions |
| --- | --- | --- |
| `Text` | Full text on the approved `content` field | Zero for text only, or an existing vector table |
| `Vector` | [K nearest neighbors](https://manual.manticoresearch.com/Searching/KNN) with cosine distance | Exact configured dimension |
| Both | [Hybrid search](https://manual.manticoresearch.com/Searching/Hybrid_search) with reciprocal rank fusion | Exact configured dimension |

The host provides nonzero finite vectors of up to 4096 dimensions. Use the same embedding model for queries and every document in a vector table. Text is limited to 4096 UTF-8 bytes. The SDK adds no vector columns to PostgreSQL. Rebuild into a new table when changing models, dimensions or representation.

The adapter uses [REPLACE](https://manual.manticoresearch.com/Data_creation_and_modification/Updating_documents/REPLACE?client=JSON) with a numeric ID. Queries filter by exact slot/revision tags and expiry, requesting only reference fields. [Deletion](https://manual.manticoresearch.com/Data_creation_and_modification/Deleting_documents?client=JSON) is bounded by revision. Schedule `index.PurgeExpired(ctx)` for the whole table. Time passing alone produces no change event.

## Transactional delivery

Apply [the outbox migration](../events/postgres/schema.sql) in one transaction after [memory storage](../memory/postgres/schema.sql) in the same trusted schema. Its trigger enqueues committed confirmations, corrections, revocations and erasures. It also seeds the current revision of existing slots. Grant the writer permission to insert notifications and the relay permission to claim and delete them. The outbox shares the memory database. A local trigger failure rolls back the write. A broker outage leaves committed changes queued.

```go
outbox := eventpg.Outbox{DB: db, Lease: 30 * time.Second}
delivered, err := outbox.Deliver(ctx, projector.Publish)
```

Here `eventpg` is `github.com/bemulima/codechuman-ai/events/postgres`. One call attempts one change. A successful acknowledgement removes that attempt's row. `false, nil` means no ready row. Schedule another poll with backoff. Set the lease above the handler time budget. Workers release the database connection before publishing. A failed or interrupted claim becomes available after its lease. A superseded worker cannot remove a newer claim. Pending predecessors block only the same slot. Monitor queue age, attempts and permanent failures.

Delivery is **at least once**. Use an idempotent destination and acknowledge only after successful processing. Choose one durable destination per queue. For multiple independent subscribers use broker fan-out. An in-process memory store plus an explicit `events.Change` after a write is suitable for the demo. Separate calls alone cannot guarantee delivery across a crash.

## Optional JetStream bridge

Use a provisioned stream and an authenticated connection. The following adapter uses an existing `*nats.Conn` from the host application. The SDK has no NATS client dependency.

```go
broker := events.JetStream{
    Stream: "MEMORY", Subject: "cai.memory",
    Request: func(ctx context.Context, subject, id string, data []byte) ([]byte, error) {
        msg := nats.NewMsg(subject)
        msg.Header.Set("Nats-Msg-Id", id)
        msg.Data = data
        ack, err := nc.RequestMsgWithContext(ctx, msg)
        if err != nil {
            return nil, err
        }
        return ack.Data, nil
    },
}
delivered, err := outbox.Deliver(ctx, broker.Publish)
```

The [publish acknowledgement](https://docs.nats.io/learn/jetstream/publishing) must contain the configured stream and a positive sequence. Reuse the [message ID](https://docs.nats.io/reference/jetstream/api/headers/) across retries. Broker deduplication has a limited window. Each consumer still needs idempotent processing and its own retry policy.

Pass the original bytes to `events.Consume(ctx, msg.Data, projector.Publish)` and acknowledge the consumer message only on success. Use a durable consumer and restrict who can publish and subscribe. The canonical v1 payload contains a slot digest, revision and status. Re-encoding, extra fields or unknown versions are rejected. Keep identity, fact values, evidence, prompts and vectors out of event payloads and transport logs.

## Checks

```sh
go test -race ./events/... ./search/... ./examples/search
go test -race -tags=integration -count=1 ./events/postgres
CAI_MANTICORE_TEST=1 go test -tags=manticore -count=1 -run '^TestLive$' ./search/manticore
```

The first command runs offline. The PostgreSQL test starts a disposable cluster on a private Unix socket and requires PostgreSQL 16 binaries in PATH and a non-root account. The last command requires a disposable Manticore instance with the HTTP API on `127.0.0.1:9308`. It creates and drops dedicated tables. Tested on Manticore 32.1.3 with text, vector and hybrid queries, replay, time filtering and withdrawal during a live search.
