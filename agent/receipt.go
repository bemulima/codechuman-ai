package agent

import (
	"context"
	"errors"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/resilience"
)

// Operation identifies a pending provider call or acceptance. The application
// must bind its owner receipt to the exact operation, including the attempt.
type Operation struct {
	Binding     checkpoint.Binding
	Stage       string
	Attempt     int
	Intent      string
	ReplyDigest string
}

// Key is stable across retries of one stage. Use it for owner deduplication.
// Existing hosts can map it to their original immutable idempotency key.
func (op Operation) Key() string { return op.Binding.Key + "/" + op.Stage }

type operationKey struct{}

// CurrentOperation lets a gateway or Accept callback forward the original key
// and request binding to its owner. Keep these values out of model messages.
func CurrentOperation(ctx context.Context) (Operation, bool) {
	op, ok := ctx.Value(operationKey{}).(Operation)
	return op, ok
}

type Outcome uint8

const (
	Unknown Outcome = iota
	Applied
	// NotApplied is authoritative proof there is no effect or in-flight
	// request and no old attempt can commit later. A missing row is insufficient.
	NotApplied
)

var ErrNotApplied = errors.New("operation not applied and ineligible for replay")

// Receipt is returned by trusted, read-only host code. The owner must verify
// the request binding and authorization. Intent is set only for a completed
// model selection. An acceptance receipt has no result body.
type Receipt struct {
	Operation Operation
	Outcome   Outcome
	Intent    string
}

// Attempt carries diagnostics without content, identifiers or raw errors.
type Attempt struct {
	Stage  string
	Number int
}

// Recovery is opt-in. Lookup must query the authoritative owner. For operations
// without a receipt protocol return Unknown. Trace must be concurrency-safe.
type Recovery struct {
	Policy resilience.Policy
	Lookup func(context.Context, Operation) (Receipt, error)
	Trace  func(Attempt)
}

// ProcessWithRecovery applies a total time limit per invocation and a durable
// attempt budget per stage. Before each external retry it requires both an
// explicit transient failure and proof that the prior attempt had no effect.
func (a *Agent[Q]) ProcessWithRecovery(ctx context.Context, run checkpoint.Run, turn Turn[Q], r Recovery) error {
	if r.Lookup == nil || !r.Policy.Valid() || r.Policy.Budget >= run.TTL {
		return resilience.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, r.Policy.Budget)
	defer cancel()
	return a.process(ctx, run, turn, &r)
}
