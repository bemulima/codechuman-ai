# Codechuman AI

An embedded Go SDK for business workflows used by AI agents. The SDK runs **read-only JSON flows**, selects missing fields and binds typed child calls to a specific execution. A Go application decides which operations exist, who may call them and which sources each operation needs.

A profile outage should stop a progress lookup while a public catalogue stays available. A missing loyalty service should leave the coffee menu usable. The examples demonstrate these policies with local Go callbacks.

## Try it

Use Go 1.23 or later. These commands run offline with the standard library.

```sh
go run ./examples/catalogue
go run ./examples/coffee
go run ./examples/order
go test ./...
```

Expected output from the three examples, in order

```text
progress.read: temporarily unavailable (profile checks: 1)
course.search: Go basics, Go concurrency (profile checks: 0)
Espresso, latte
Espresso, latte (rewards available)
Ask for size
Ask for pickup
Large coffee for 10:30
```

## Define a read

1. Register a named [capability](capability/registry.go) with an authorization callback, any required and optional sources, and a handler. The handler decides what to show when optional data is unavailable.
2. Compile a [flow document](examples/catalogue/search.json) once with `flow.Compile`. Keep the returned program alongside its version and digest.
3. For each request, select a trusted program and call `registry.Run(ctx, program, request, trace)`. The registry only inspects the chosen operation. Trace callbacks receive step IDs and outcomes without message bodies.

See the [catalogue](examples/catalogue/main.go) for two operations sharing one registry and the [coffee menu](examples/coffee/main.go) for an explicit fallback. The host supplies the authenticated request, deadlines and final checks on returned data.

## Collect fields and call a child

The [order example](examples/order) asks for one missing field at a time, then runs a typed preview with a nested formatter. A host can retain a pin to verify the same input, scope and version on resume. The application still owns durable storage, authorization and idempotency.

[Collection and subgraph contract](docs/subgraphs.md)

## Scope

This is an early development snapshot. The API can change. Today the host selects the intent and handles delivery. Model adapters, YAML agent configuration, persistent execution, memory and search are tracked in [epic #1](https://github.com/bemulima/codechuman-ai/issues/1).

[Execution contract and migration checks](docs/read-flows.md)
