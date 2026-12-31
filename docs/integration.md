# Integrate Codechuman AI

Start with one operation that your application already knows how to authorize. The [parcel example](../example_test.go) checks the authenticated customer against a shipment record and answers “Where is my parcel?”. The gateway sees the question and a list of allowed reads. It never needs the shipment ID.

## Start in a Go project

The commands below use the published v0.1.0 module. For the v0.2.0 candidate,
follow the [upgrade guide](migration.md#upgrade-from-v010).

Use Go 1.23 or later. In an empty directory, run the following commands. Skip `go mod init` in an existing module.

```sh
go mod init example.org/shop
go get github.com/bemulima/codechuman-ai/agent@v0.1.0
go test -count=1 -run '^Example$' github.com/bemulima/codechuman-ai
```

The test runs the complete [parcel example](../example_test.go). To turn it into a standalone program, save that file as `main.go`, change `package codechuman_test` to `package main` and change `func Example()` to `func main()`. Run `go run .` to print `Out for delivery`. Swap the customer ID to exercise the denial path. In a server, handle errors at the request boundary and build the agent once at startup.

For an application with two reads and a YAML manifest, run the [catalogue](../examples/catalogue) directly.

```sh
go run github.com/bemulima/codechuman-ai/examples/catalogue@v0.1.0
```

## Wire the first operation

1. **Own the input.** Authenticate the request. Resolve the customer, tenant and shipment from trusted application data. Include a deadline in the request context. Check whether the question can be sent to a provider before using `Ask`.
2. **Register the read.** Use `capability.New` with a `capability.Read[Request]`. Its `Authorize` callback runs before any source checks. Keep the final ownership check and actual lookup consistent if data can change during the read. The example uses an immutable map.
3. **Isolate dependencies.** Give each read its own required and optional sources. A required failure stops that operation. An optional outage can omit a benefit. The handler inspects `Availability.Has` and chooses the response. A denial must stop the read. Bound repeatable lookups with [source protection](resilience.md).
4. **Compile and assemble.** Compile [read-only JSON](read-flows.md) with `flow.Compile`. Register the programs, reads and allowed gateways in `agent.Components`. Call `agent.New` with explicit versions. A new YAML file can reuse registered operations. A new operation needs a Go handler and access checks.
5. **Execute.** Use `assistant.Run(ctx, "shipment.status", request, nil)` when the user explicitly selects tracking. Use `assistant.Ask(ctx, question, request, nil)` for intent selection. Both paths enforce the registry checks. Return a clarification on `agent.ErrNoRoute`. Discard partial results when a call fails.

## Replace the gateway

Keep the agent configuration and change the registered implementation. A custom gateway implements `model.Gateway`. It can call your own AI service, a local model or a provider through [the HTTP adapter](agents.md#choosing-a-gateway). Keep credentials and network endpoints in trusted application configuration. A gateway receives the Go context, so filter any values you forward.

```go
type Gateway struct {
    Select func(ctx context.Context, instructions, question string) (string, error)
}

func (g Gateway) Generate(ctx context.Context, req model.Request) (string, error) {
    return g.Select(ctx, req.System, req.Input)
}

var _ model.Gateway = Gateway{}
```

Initialize `Select` with a function that respects cancellation and returns an exact registered intent, or `?` for an ambiguous question. Register the value under the chosen gateway name. Keep a direct selection available during an outage where the business policy allows it.

## Add persistence when needed

| Feature | Application responsibility | Optional schema |
| --- | --- | --- |
| [Recover a read](checkpoints.md) | Keep the event ID, original request, deployment binding and idempotent reply destination. | [Checkpoints](../checkpoint/postgres/schema.sql) |
| [Collect fields](conversation.md) and [request approval](interrupts.md) | Store private drafts, authenticate decisions and verify operation receipts. | Same checkpoint table |
| [Remember a fact](memory.md) | Verify source, scope, user decision and lifetime on every use. | [Memory](../memory/postgres/schema.sql) |
| [Deliver changes](search.md#transactional-delivery) | Run a relay and idempotent consumers. Keep retries observable. | [Outbox](../events/postgres/schema.sql) after memory |

For PostgreSQL, supply your own driver, pool and trusted schema. Apply selected migrations once through your deployment tooling. The SDK runs no background workers. Process-local stores are useful for tests and lose state on exit. Search, embeddings and JetStream are independent choices. No model or broker account is needed for the offline examples.

## Check the failure paths

Try the [simulator](simulator.md), then exercise the same cases against your own adapters. With the profile offline, a catalogue query should still succeed without consulting it. After a lost acknowledgement, verify the owner receipt under the original key before retrying. If access changes while a reply is waiting, recheck it before disclosure. Use the [migration guide](migration.md) to move traffic gradually.
