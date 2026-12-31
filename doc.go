// Package codechuman is the documentation entry point for Codechuman AI,
// an embedded Go SDK for building agent workflows. Applications import the
// individual packages they use. The example runs an authorized read with a
// local gateway and no external services.
//
// Use [agent] to assemble registered [capability] reads and compiled [flow]
// programs. A [model] gateway selects an allowed intent. The application
// supplies the authenticated input and decides which data it may disclose.
//
// Use [checkpoint] and [resilience] for recovery, [conversation] for
// multi-turn requests and [interrupt] for human decisions. User-approved
// facts live in [memory]. [search] and [events] are optional.
//
// [budget] tracks optional per-attempt request and token limits.
//
// [budget]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/budget
// [agent]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/agent
// [capability]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/capability
// [flow]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/flow
// [model]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/model
// [checkpoint]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/checkpoint
// [resilience]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/resilience
// [conversation]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/conversation
// [interrupt]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/interrupt
// [memory]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/memory
// [search]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/search
// [events]: https://pkg.go.dev/github.com/bemulima/codechuman-ai/events
package codechuman
