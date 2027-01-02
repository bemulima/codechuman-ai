# Changelog

## v0.3.0

- Compile Flow v2 YAML and JSON with typed conditions and bounded read paths.
- Bind authorized reads, local language bundles and optional model introductions with an independent budget.
- Select an intent or button from a versioned in-process catalog, disable routes and recover pinned versions through host storage.
- Simulate delivery and consultation cases using embedded offline fixtures. Existing v1 APIs and default CLI output remain available.

See [migration and limitations](docs/migration.md#upgrade-from-v020).

## v0.2.0

- Add optional waiting for read capacity with `resilience.NewWaitingDependency`. Existing constructors still reject saturation immediately.
- Add an offline delivery agent with independent source limits, parcel authorization and two local gateway bindings.
- Add the optional `budget` package for per-attempt request, byte and token accounting. No schema changes or additional dependencies.
- Allow reservations again when a pending estimate is settled below its estimate or released by a cache hit. Actual overspend still blocks new requests.

See the [upgrade and rollback guide](docs/migration.md#upgrade-from-v010).

## v0.1.0

First tagged release of Codechuman AI for Go 1.23 and later. [MIT License](LICENSE).

### Build an agent

- Register authorized reads, compile bounded JSON flows and assemble an agent with Go or YAML. Choose a custom gateway or the OpenAI-compatible HTTP adapter.
- Collect missing fields, correct answers, call typed subgraphs and handle independent questions while a decision is pending.
- Isolate required and optional sources with per-service deadlines, concurrency limits, retries and circuit breakers.

### Recover and remember

- Checkpoint interrupted work, verify lost acknowledgements against owner receipts and resume versioned human approvals.
- Keep confirmed facts in a separate, scoped memory store. Recheck permissions, source and consent when reading ranked results.
- Choose process-local or PostgreSQL storage. Add Manticore search, a transactional event outbox and JetStream independently.

### Try it

Run `go run github.com/bemulima/codechuman-ai/cmd/cai-sim@v0.1.0` to try outages and lost acknowledgements locally. The [integration guide](docs/integration.md) starts with parcel tracking. The repository also includes examples for a course catalogue and a coffee shop.

### Upgrading

No runtime API, database or event format changes from [CAI-10](https://github.com/bemulima/codechuman-ai/commit/3562bf8741a52f361f638b052239d2c6bcf3aca8). Review the [compatibility policy and migration steps](docs/migration.md). Applications own identity, credentials, private data, business writes and delivery. Ambiguous writes require owner reconciliation.
