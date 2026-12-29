# Codechuman AI

An embedded Go SDK for business workflows used by AI agents. Choose a gateway, assemble an agent from YAML or Go and run **read-only JSON flows**. The SDK also selects missing fields and binds typed child calls to a specific execution. The application decides which operations exist, who may call them and which sources each operation needs.

A profile outage should stop a progress lookup while a public catalogue stays available. A missing loyalty service should leave the coffee menu usable. The examples demonstrate these policies with local Go callbacks.

## Try it

Use Go 1.23 or later. The catalogue example uses `go.yaml.in/yaml/v3`. Once the dependency is cached, the examples and tests run offline without API keys or services.

```sh
go run ./examples/catalogue
go run ./examples/coffee
go run ./examples/order
go test ./...
```

Expected output from the three examples, in order

```text
Show my progress: temporarily unavailable (profile checks: 1)
Find Go courses: Go basics, Go concurrency (profile checks: 0)
Espresso, latte
Espresso, latte (rewards available)
Ask for size
Ask for pickup
Large coffee for 10:30
```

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

## Scope

This is an early development snapshot. The API can change. The agent can select a read. The host owns delivery, writes and durable execution. Checkpoints, memory and optional search are tracked in [epic #1](https://github.com/bemulima/codechuman-ai/issues/1).

[Execution contract and migration checks](docs/read-flows.md)
