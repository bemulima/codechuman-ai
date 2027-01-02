# Codechuman AI

An embedded Go SDK for agents that need to keep working through service outages, wait for human decisions and resume interrupted work. Register operations in Go, choose a model gateway and assemble an agent in Go or YAML.

**v0.3.0** · Go 1.23+ · [MIT](LICENSE) · [Integration](docs/integration.md) · [Migration and compatibility](docs/migration.md) · [Changelog](CHANGELOG.md)

## Flow v2

The checkout includes [Flow v2](docs/flow-v2.md) for conditional reads,
local replies, optional model introductions and versioned catalogs. Try
the [offline simulator](docs/simulator.md#flow-v2) with synthetic data.

```sh
go run ./cmd/cai-sim -scenario parcel -case down -json
go run ./cmd/cai-sim -scenario consultation -case model-limit
```

Run these commands from the repository root or use the versioned simulator command below with the same flags.

## Try the delivery agent

Run `go run github.com/bemulima/codechuman-ai/examples/delivery@v0.3.0` to check a parcel with a private profile and look up public pickup hours during an outage. The [delivery example](examples/delivery) uses two local gateways and [bounded admission](docs/resilience.md#wait-for-capacity). The optional [attempt budget](docs/budget.md) tracks concurrent requests and token reservations. See the [v0.3.0 upgrade guide](docs/migration.md#upgrade-from-v020).

## Try a failure in one command

```sh
go run github.com/bemulima/codechuman-ai/cmd/cai-sim@v0.3.0
```

The profile service fails twice. The next question finds courses with zero profile calls. A missing loyalty service leaves the basic menu available. A separate order lookup loses two acknowledgements and still makes one model call and one reply submission.

The [simulator](docs/simulator.md) uses local callbacks and real SDK execution. It needs no API keys, database or Docker. Try `-profile=slow -loyalty=denied -ack=late -json` to change the failures and inspect the call counts.

## Add the SDK to a Go module

```sh
go get github.com/bemulima/codechuman-ai/agent@v0.3.0
```

Start with the [parcel tracking example](example_test.go) or follow the [integration guide](docs/integration.md). The model selects a registered read. Your application owns identity, access checks, business rules and external effects. JSON flows are read-only.

| What you need | What to add |
| --- | --- |
| An authorized read or a question | [Agent, capability and flow](docs/agents.md) with a gateway of your choice |
| Independent timeouts and retries | [A separate guard per dependency](docs/resilience.md) |
| Restart recovery and approvals | [Checkpoints](docs/checkpoints.md) and [interrupts](docs/interrupts.md) with an application-owned store |
| Corrections and follow-up questions | [Conversation](docs/conversation.md) and private drafts |
| Explicitly confirmed facts | [Memory](docs/memory.md) with your consent and source checks |
| Ranking or notifications | [Search and events](docs/search.md) with optional Manticore, PostgreSQL outbox or JetStream |

## Run the examples from a checkout

The catalogue and delivery examples use `go.yaml.in/yaml/v3`. Once the dependencies are cached, the examples and default tests run offline.

```sh
go run ./examples/catalogue
go run ./examples/coffee
go run ./examples/order
go run ./examples/recovery
go run ./examples/receipts
go run ./examples/approval
go run ./examples/conversation
go run ./examples/memory
go run ./examples/search
go run ./examples/delivery
go test ./...
```

<details>
<summary>Expected output from the ten examples, in order</summary>

```text
Show my progress: temporarily unavailable (profile checks: 1)
Find Go courses: Go basics, Go concurrency (profile checks: 0)
Espresso, latte
Espresso, latte (rewards available)
Ask for size
Ask for pickup
Large coffee for 10:30
Order service offline. Selection saved.
Order 12 is ready
Model calls 1, authorization checks 2, accepted replies 1
Checking receipt for selecting
Outbox received Espresso and tea
Checking receipt for accepting
Model calls 1, outbox calls 1, receipt checks 2
Review v1: 1 x Latte
Review v2: 2 x Latte
Old approval rejected
Approved v2, orders so far 0
Recovered orders/42, purchase calls 1
What would you like to do with JavaScript?
For example, build a command-line tool.
What would you like to do with Go?
Draft: Go to write a CLI
Catalogue: Go basics and Go concurrency
Plan approval: waiting
Before consent: no saved preference
Other Go chat: terminal (source message/42, revision 1)
Python chat: no saved preference
After withdrawal: stale search hit ignored
Memory: forgotten (revision 3)
Coffee preference: small latte
Index offline, direct lookup: small latte
After withdrawal, results before index cleanup: 0
Index cleared: true
Profile offline
09:00-18:00
Ready for pickup
```

</details>

## Assemble an agent

The [catalogue agent](examples/catalogue/agent.yaml) selects two registered flows and a deterministic test gateway.

```yaml
name: catalogue-assistant
version: 1
gateway: demo
flows:
  - code: read_progress
    version: 1
  - code: find_course
    version: 1
```

In [Go](examples/catalogue/main.go), register trusted handlers, compile the flows and call `agent.New`. Use `Ask` to let a gateway suggest a read, or `Run` for an explicit selection. Both check the same permissions. The host supplies the authenticated input and produces the final reply.

See [agent configuration and gateways](docs/agents.md) for a custom gateway, the OpenAI-compatible adapter and failure handling.

## Define a read

1. Register a named [capability](capability/registry.go) with an authorization callback, any required and optional sources, and a handler. The handler decides what to show when optional data is unavailable.
2. Compile a [flow document](examples/catalogue/search.json) once with `flow.Compile`. Keep the returned program alongside its version and digest.
3. For each request, select a trusted program and call `registry.Run(ctx, program, request, trace)`. The registry only inspects the chosen operation. Trace callbacks receive step IDs and outcomes without message bodies.

See the [catalogue](examples/catalogue/main.go) for two operations sharing one registry and the [coffee menu](examples/coffee/main.go) for an explicit fallback. The host supplies the authenticated request, deadlines and final checks on returned data.

## Collect fields and call a child

The [order example](examples/order) asks for one missing field at a time, then runs a typed preview with a nested formatter. A host can retain a pin to verify the same input, scope and version on resume. The application still owns durable storage, authorization and idempotency.

[Collection and subgraph contract](docs/subgraphs.md)

## Recover after a failed read

Use `agent.Process` for a checkpointed turn. It saves the selected operation before reading application data. On resume, it runs authorization again and skips the model call. The host stages the reply under the original execution ID. An ambiguous model call or delivery stops for reconciliation.

The [recovery example](examples/recovery) uses an in-memory store. A [PostgreSQL adapter](checkpoint/postgres) supports recovery across processes through an application-owned `database/sql` pool. See [checkpoints and crash testing](docs/checkpoints.md) for the schema, failure cases and opt-in integration test.

## Handle timeouts and lost acknowledgements

Give each independent service its own concurrency limit and circuit breaker. Use `capability.Protect` to apply a time and attempt budget to a repeatable source check. A profile outage then affects operations that depend on the profile.

For owners that can verify earlier operations, `ProcessWithRecovery` checks receipts before retrying a model call or reply submission. The [receipts example](examples/receipts) loses both acknowledgements and finishes with one call to each owner. See [failure handling](docs/resilience.md) for the owner contract and retry limits.

## Wait for a decision

Use `interrupt.Gate[T]` when a person must review an action. The [approval example](examples/approval) changes a coffee order, rejects the old button and recovers a lost reply from the shop. The application stores the private draft, checks current access and supplies the order handler. An approval alone creates no order.

The [approval contract](docs/interrupts.md) covers restart, revision, cancellation, expiry and receipt verification. The existing PostgreSQL checkpoint table supports waiting across restarts. JSON flows remain read-only.

## Keep a conversation on track

In the [conversation example](examples/conversation), a learner asks for an explanation, corrects the programming language and looks up courses while a study plan awaits approval. The catalogue answers without opening the draft or touching the pending approval.

Use `conversation.Session` with a compiled collection and private, versioned drafts. Resume the next question after restart. Use `conversation.Ask` with a registered read agent for an independent question in the same thread. See [turns, corrections and independent questions](docs/conversation.md) for message binding and storage requirements.

## Remember a preference with permission

The [memory example](examples/memory) shares a command format across two chats about Go. A Python chat stays separate. Withdrawing consent makes the previously saved search reference unusable.

Use `memory.Engine[T]` with typed, application-validated values. Candidates stay outside durable memory until the user agrees. A process-local store and an [optional PostgreSQL table](memory/postgres/schema.sql) provide the same version checks. [Memory and consent](docs/memory.md) explains scope, correction, erasure and how to verify search hits.

## Search approved facts

The [search example](examples/search) indexes a category such as “coffee” and reads the actual order preference from memory. It handles an offline index and revokes access while a stale document still exists.

Use [search and events](docs/search.md) to add full-text, vector or hybrid ranking. Manticore, the PostgreSQL outbox and NATS JetStream are independent options. The host chooses which fields can leave the application. No embedding model or search service is required for structured memory.

## Releases and license

Pin an exact version. Review the [compatibility policy and rollback steps](docs/migration.md) before upgrading an application with in-flight work. The project is distributed under the [MIT License](LICENSE).

[Execution contract and migration checks](docs/read-flows.md)
