package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

type session struct{ actor, thread string }

var denied = errors.New("source access denied")

type readResult struct {
	Intent    string `json:"intent"`
	Outcome   string `json:"outcome"`
	Profile   int    `json:"profile_checks"`
	Catalogue int    `json:"catalogue_checks"`
	Loyalty   int    `json:"loyalty_checks"`
	Handler   int    `json:"handler_calls"`
}

// One breaker per upstream, shared across turns. Only the callback is fake.
// The SDK controls the two attempts, timeout and open circuit.
func source(name, mode string, calls *int) (capability.Source[session], error) {
	dep, err := resilience.NewDependency(1, 2, time.Minute)
	if err != nil {
		return capability.Source[session]{}, err
	}
	first := true
	check := func(ctx context.Context, _ session) error {
		(*calls)++
		switch mode {
		case "down":
			return capability.ErrUnavailable
		case "slow":
			<-ctx.Done()
			return ctx.Err()
		case "denied":
			return denied
		case "flaky":
			if first {
				first = false
				return capability.ErrUnavailable
			}
		}
		return nil
	}
	policy := resilience.Policy{MaxAttempts: 2, AttemptTimeout: 40 * time.Millisecond, Budget: time.Second, Backoff: time.Millisecond, MaxBackoff: time.Millisecond}
	return capability.Protect(capability.Source[session]{Name: name, Check: check}, dep, policy)
}

func authorize(_ context.Context, s session) error {
	if s.actor != "demo" || s.thread != "visit" {
		return denied
	}
	return nil
}

func (row *readResult) read(intent string, required, optional []capability.Source[session]) capability.Read[session] {
	return capability.Read[session]{
		Name: intent, Authorize: authorize, Required: required, Optional: optional,
		Execute: func(_ context.Context, _ session, available capability.Availability) (flow.Reply, error) {
			row.Handler++
			reason := "ok"
			if intent == "menu.read" {
				reason = "basic_menu"
				if available.Has("loyalty") {
					reason = "rewards_menu"
				}
			}
			return flow.Reply{Body: "demo", Reason: reason}, nil
		},
	}
}

// All fixture reads use the same three steps. Only trusted application
// registrations supply these names.
func build(gateway model.Gateway, reads ...capability.Read[session]) (*agent.Agent[session], error) {
	registry, err := capability.New(reads...)
	if err != nil {
		return nil, err
	}
	const definition = `{"code":%q,"version":1,"intent":%q,"entry":"load","steps":[
 {"id":"load","kind":"read","action":%q,"next":{"ok":"show"}},
 {"id":"show","kind":"respond","next":{"ok":"finish"}},
 {"id":"finish","kind":"end"}]}`
	cfg := agent.Config{Name: "simulator", Version: 1, Gateway: "local"}
	parts := agent.Components[session]{Reads: registry, Gateways: map[string]model.Gateway{"local": gateway}}
	for _, r := range reads {
		code := strings.ReplaceAll(r.Name, ".", "_")
		p, err := flow.Compile([]byte(fmt.Sprintf(definition, code, r.Name, r.Name)))
		if err != nil {
			return nil, err
		}
		parts.Programs = append(parts.Programs, p)
		cfg.Flows = append(cfg.Flows, agent.FlowRef{Code: code, Version: 1})
	}
	return agent.New(cfg, parts)
}

func simulate(ctx context.Context, cfg settings) (report, error) {
	var row readResult
	profile, err := source("profile", cfg.Profile, &row.Profile)
	if err != nil {
		return report{}, err
	}
	catalogue, err := source("catalogue", cfg.Catalogue, &row.Catalogue)
	if err != nil {
		return report{}, err
	}
	loyalty, err := source("loyalty", cfg.Loyalty, &row.Loyalty)
	if err != nil {
		return report{}, err
	}
	owner := newOwner(cfg.Ack)
	a, err := build(model.Func(owner.selectOrder),
		row.read("progress.read", []capability.Source[session]{profile}, nil),
		row.read("course.search", []capability.Source[session]{catalogue}, nil),
		row.read("menu.read", nil, []capability.Source[session]{loyalty}),
		row.read("order.status", nil, nil),
	)
	if err != nil {
		return report{}, err
	}
	// These four requests are explicit selections in the same visit.
	caller := session{actor: "demo", thread: "visit"}
	result := report{Settings: cfg}
	for _, intent := range []string{"progress.read", "course.search", "progress.read", "menu.read"} {
		row = readResult{Intent: intent}
		reply, err := a.Run(ctx, intent, caller, nil)
		switch {
		case err == nil:
			row.Outcome = reply.Reason
		case errors.Is(err, resilience.ErrOpen):
			row.Outcome = "circuit_open"
		case errors.Is(err, capability.ErrUnavailable):
			row.Outcome = "unavailable"
		case errors.Is(err, denied):
			row.Outcome = "denied"
		default:
			return report{}, err
		}
		result.Reads = append(result.Reads, row)
	}
	result.Delivery, err = owner.process(ctx, a, caller)
	return result, err
}
