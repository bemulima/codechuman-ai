# Read flows

## Ownership

| Layer | Responsibility |
| --- | --- |
| Application | Authenticate the caller, select a permitted program, implement business rules and deliver results. |
| Capability registry | Resolve a registered name, authorize the request, check declared sources and execute the handler. |
| Flow | Validate structure, bound work, identify the definition and emit transitions. |

The flow engine starts no workers and opens no network connections. A handler is trusted Go code. Register only read operations in this API. A JSON declaration cannot install code, choose a URL, supply user identity or grant permissions. Applications using the lower-level `Program.RunRead` API provide their own authorized reader.

## Definition

The [catalogue example](../examples/catalogue/search.json) illustrates the entire format. Fields are case sensitive. Unknown, repeated and null fields are rejected. The compiler accepts at most 16 KiB, 32 steps and a positive 32-bit signed version. The code and step IDs use lower-case ASCII letters, digits, underscores and hyphens, start with a letter and have a maximum length of 64. Intent names can contain dot-separated segments and have a total limit of 128 characters.

| Kind | Action | Transitions |
| --- | --- | --- |
| `read` | Must match the program intent | `ok` |
| `guard` | `reply.present` checks nonblank body and reason | `true`, `false` |
| `respond` | Validate the reply for return to the caller | `ok` |
| `end` | Return the reply | Terminal |
| `fail`, `cancel` | Discard the reply and return `flow.ErrStopped` | Terminal |

All steps must be reachable. Every successful path performs one read and one response. Repeated reads, cycles and missing targets fail compilation. A handler error aborts immediately, even if it includes partial data. A blank reply that reaches `respond` without a guard returns `flow.ErrInvalid`.

## Dependency rules

- The registry snapshots the operation list at construction. Programs and registries may be shared across goroutines. The host must provide concurrency-safe callbacks.
- Check authorization before looking up any data. Stop on unknown operations or denial. The registry performs one read by default. [Source protection and recovery](resilience.md) can add bounded retries for transient errors.
- Checks run in declaration order, required sources first. Use a request-local value, a cached availability signal or a bounded lookup. Avoid probing unrelated services.
- An optional check can return `capability.ErrUnavailable` directly or wrapped as a single cause. The handler receives `Availability.Has(name) == false`. Joined errors, permission failures and cancellation stop the run. A failed required check always stops the run.
- A successful check cannot guarantee future availability. The handler must still validate the actual read. Errors from the handler propagate to the host. Callbacks must respect the context deadline.

## Migration checks

| Existing behavior | Treatment |
| --- | --- |
| Read, guard, respond and stop transitions | Preserve the observable sequence, including the read error path. |
| Definition identity | Compare code, version and SHA-256 digest of normalized JSON. Preserve step array order. |
| Domain vocabulary, account checks and integration clients | Keep in the host. Only the selected operation may consult its sources. |
| Previously accepted work | Keep its original program, policy, keys and delivery obligations until completion. |
| Writes, long-running work and approvals | Keep on the existing path until durable recovery has been verified. |

Replay sanitized fixtures offline before switching a route. Compare handler counts, replies, error classes and ordered transitions for success, empty results, source errors and cancellation. Dispatch a real operation through one implementation only. Roll back by routing new work to the prior version.

## Local verification

```sh
go test -race -cover ./...
go vet ./...
go test ./flow -fuzz=FuzzCompile -fuzztime=10s
```
