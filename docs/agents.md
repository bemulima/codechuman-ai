# Agents and gateways

An agent routes a question to one registered read. It can also run a known intent directly. For a complete application, run `go run ./examples/catalogue` and inspect the [Go bindings](../examples/catalogue/main.go) and [agent file](../examples/catalogue/agent.yaml).

## Building an agent

1. In Go, register each read with its authorization callback, sources and handler. Compile the JSON flows and keep immutable versions. Pass only components that this agent is permitted to reference.
2. Load a trusted YAML or JSON document with `manifest.Parse`, or build `agent.Config` directly in Go. Only the manifest package imports the YAML parser.
3. Call `agent.New` with that configuration, the capability registry, compiled programs and named gateways. Each flow code and version must resolve to one program. A selected program must have a registered read. Duplicate routes for the same intent are invalid.
4. Share the resulting agent across requests. Keep callbacks concurrency-safe. Replace an agent by building a new one and switching the host reference. Preserve earlier definitions and gateway bindings for work already accepted.

The configuration selects components already available in the process. Adding a new agent using those components takes a new configuration and a host load. A new business operation requires Go code and an authorization decision. Secrets, URLs, credentials, data sources and executable functions stay in the application.

| Field | Rules |
| --- | --- |
| `name`, `gateway` | Lowercase identifiers. A gateway name is a local registration key. |
| `version` | Positive decimal integer up to 2147483647. The host owns release history and immutability. |
| `flows` | One to 64 objects, each with a registered `code` and explicit `version`. |

A manifest is one document of up to 16 KiB. Unknown and duplicate keys, aliases, anchors, explicit tags and implicit version conversions are rejected. The config has no memory or write switches. A host should validate and authorize the configuration source before loading it.

## Choosing a gateway

For a deterministic test, wrap a Go function. Production adapters use the same interface.

```go
gateways := map[string]model.Gateway{
    "demo": model.Func(func(ctx context.Context, req model.Request) (string, error) {
        return "course.search", nil
    }),
}
```

A custom gateway implements `Generate(context.Context, model.Request) (string, error)`. Map the trusted `System` instructions and untrusted `Input` separately. Respect deadlines and return sanitized errors. A provider with its own prompt templates and auditing can implement this interface without an HTTP compatibility layer.

To register an HTTP provider, supply a trusted full endpoint such as `https://gateway.example/v1/chat/completions`, a model name and an optional bearer token from host configuration.

```go
gateway, err := chatcompletions.New(endpoint, modelName, token, nil)
if err != nil {
    return err
}
gateways["remote"] = gateway
```

Choose `gateway: remote` in the manifest. The [adapter](../model/chatcompletions/client.go) uses the text-only, non-streaming subset of [Chat Completions](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create). Its fourth argument accepts a custom Go HTTP transport. It requires HTTPS except for numeric loopback addresses, disables redirects, caps responses at 1 MiB and applies a 30-second timeout. Set a shorter deadline on the request context as needed. Only a single complete assistant text response is accepted. Tools, refusals and truncated replies are rejected. The adapter does not retry failures.

## Running a request

Authenticate the caller and decide which text may be sent to a provider **before** calling `Ask`. The gateway receives the question and instructions listing the selected intent names. Each text field is limited to 16 KiB. The SDK keeps the typed application input and handler results out of those messages. A custom gateway still receives the caller's Go context. Keep sensitive data out of provider-bound context values.

- `assistant.Ask(ctx, question, input, trace)` accepts one exact intent after trimming surrounding whitespace. An unknown name, multiple suggestions, arguments, or an abstention (`?`) returns `agent.ErrNoRoute` before any handler runs.
- `assistant.Run(ctx, "course.search", input, trace)` skips the gateway. Use it when the host already knows the intended action, for example after a menu selection.
- Both paths use the configured subset and call the operation's authorization callback before source checks. The host supplies all typed arguments. The handler returns the user-facing result. A model suggestion cannot register an operation or change the caller.

Use `errors.Is` to match returned errors, including errors wrapped with the position of a misconfigured flow.

| Outcome | Suggested host behavior |
| --- | --- |
| `agent.ErrConfig` | Keep the prior configuration active and inspect the registration set. |
| `agent.ErrNoRoute` | Ask a clarifying question or show permitted actions. |
| `model.ErrUnavailable` | Offer a direct selection. Avoid silently sending the same text to another provider. |
| `model.ErrRejected`, `model.ErrInvalid`, `model.ErrResponse` | Stop and inspect the provider contract or request policy without recording raw input. |
| `capability.ErrUnavailable` | Explain which requested information is unavailable. A later question can use an independent source. |

`Ask` and `Run` are synchronous. Use [Process with a checkpoint store](checkpoints.md) to resume a turn after a failed read and avoid repeating a saved model selection. The [read contract](read-flows.md) describes error handling, tracing and source isolation.
