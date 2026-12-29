package main

import (
	"context"
	"errors"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

type deliveryResult struct {
	First       string `json:"first"`
	Replay      string `json:"replay"`
	ModelCalls  int    `json:"model_calls"`
	Submissions int    `json:"reply_submissions"`
	Lookups     int    `json:"receipt_checks"`
}

// The two simulated owners commit before losing their acknowledgements.
// The fixture is single-threaded and retains its receipts across both runs.
type owner struct {
	mode     string
	receipts map[string]agent.Receipt
	stats    deliveryResult
}

func newOwner(mode string) *owner {
	return &owner{mode: mode, receipts: make(map[string]agent.Receipt)}
}

func (o *owner) commit(ctx context.Context, intent string, lose bool) error {
	op, ok := agent.CurrentOperation(ctx)
	if !ok {
		return errors.New("missing operation binding")
	}
	if _, exists := o.receipts[op.Key()]; exists {
		return errors.New("duplicate dispatch")
	}
	o.receipts[op.Key()] = agent.Receipt{Operation: op, Outcome: agent.Applied, Intent: intent}
	if lose {
		return context.DeadlineExceeded
	}
	return nil
}

func (o *owner) selectOrder(ctx context.Context, _ model.Request) (string, error) {
	o.stats.ModelCalls++
	if err := o.commit(ctx, "order.status", o.mode == "model" || o.mode == "both"); err != nil {
		return "", err
	}
	return "order.status", nil
}

func (o *owner) accept(ctx context.Context, _ flow.Reply) error {
	o.stats.Submissions++
	return o.commit(ctx, "", o.mode != "none" && o.mode != "model")
}

func (o *owner) lookup(_ context.Context, op agent.Operation) (agent.Receipt, error) {
	o.stats.Lookups++
	if o.mode == "unknown" || (o.mode == "late" && o.stats.Lookups == 1) {
		return agent.Receipt{}, nil
	}
	return o.receipts[op.Key()], nil
}

func (o *owner) process(ctx context.Context, a *agent.Agent[session], caller session) (deliveryResult, error) {
	run := checkpoint.Run{Store: &checkpoint.Memory{}, TTL: time.Minute,
		Scope: checkpoint.Scope{Tenant: "shop", RunID: "event-1", Thread: caller.thread, Actor: caller.actor, Subject: caller.actor, Boundary: "order", Release: 1}}
	turn := agent.Turn[session]{Question: "Is my order ready?", Input: caller, InputRef: "order-1", Accept: o.accept}
	recovery := agent.Recovery{Lookup: o.lookup, Policy: resilience.Policy{
		MaxAttempts: 3, AttemptTimeout: time.Second, Budget: 5 * time.Second,
		Backoff: time.Millisecond, MaxBackoff: time.Millisecond,
	}}
	execute := func() (string, error) {
		err := a.ProcessWithRecovery(ctx, run, turn, recovery)
		switch {
		case err == nil:
			return "accepted", nil
		case errors.Is(err, checkpoint.ErrCompleted):
			return "completed", nil
		case errors.Is(err, checkpoint.ErrUncertain):
			return "uncertain", nil
		default:
			return "", err
		}
	}
	var err error
	o.stats.First, err = execute()
	if err != nil {
		return deliveryResult{}, err
	}
	o.stats.Replay, err = execute()
	if err != nil {
		return deliveryResult{}, err
	}
	if o.stats.ModelCalls != 1 || o.stats.Submissions != 1 {
		return deliveryResult{}, errors.New("expected one model call and one reply submission")
	}
	return o.stats, nil
}
