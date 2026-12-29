package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

// Captured from this example at 3562bf8 using the published CAI-10 module.
// The owner accepted the reply, then the first lookup returned Unknown.
// Keep this synthetic record frozen across SDK upgrades.
//
//go:embed testdata/cai10.json
var pending []byte

func TestResumeCAI10(t *testing.T) {
	ctx := context.Background()
	var old struct {
		State   checkpoint.State
		Key     string
		Receipt agent.Receipt
	}
	if err := json.Unmarshal(pending, &old); err != nil {
		t.Fatal(err)
	}
	// Seed a fresh store with the previously committed state and binding.
	store := &checkpoint.Memory{}
	lease, err := store.Acquire(ctx, old.Receipt.Operation.Binding, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	lease, err = store.Save(ctx, lease, old.State)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Release(ctx, lease); err != nil {
		t.Fatal(err)
	}

	p, err := flow.Compile([]byte(menu))
	if err != nil {
		t.Fatal(err)
	}
	registry, err := capability.New(capability.Read[string]{
		Name:      "menu.read",
		Authorize: func(context.Context, string) error { return nil },
		Execute: func(context.Context, string, capability.Availability) (flow.Reply, error) {
			t.Fatal("unexpected second read")
			return flow.Reply{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	gateway := model.Func(func(context.Context, model.Request) (string, error) {
		t.Fatal("unexpected second generation")
		return "", nil
	})
	a, err := agent.New(agent.Config{Name: "cafe", Version: 1, Gateway: "demo", Flows: []agent.FlowRef{{Code: "menu", Version: 1}}},
		agent.Components[string]{Gateways: map[string]model.Gateway{"demo": gateway}, Programs: []flow.Program{p}, Reads: registry})
	if err != nil {
		t.Fatal(err)
	}
	run := checkpoint.Run{Store: store, TTL: time.Minute,
		Scope: checkpoint.Scope{Tenant: "cafe", RunID: "event-8", Thread: "chat-5", Actor: "customer", Subject: "customer", Boundary: "store-2", Release: 1}}
	turn := agent.Turn[string]{Question: "What is on the menu?", Input: "customer", InputRef: "request-8",
		Accept: func(context.Context, flow.Reply) error { t.Fatal("unexpected second submission"); return nil }}
	checks := 0
	recovery := agent.Recovery{
		Policy: resilience.Policy{MaxAttempts: 3, AttemptTimeout: time.Second, Budget: 5 * time.Second, Backoff: 10 * time.Millisecond, MaxBackoff: 100 * time.Millisecond},
		Lookup: func(_ context.Context, op agent.Operation) (agent.Receipt, error) {
			checks++
			if op.Key() != old.Key || op != old.Receipt.Operation {
				t.Fatal("receipt binding changed")
			}
			return old.Receipt, nil
		},
	}
	changed := run
	changed.Scope.Release++
	if err := a.ProcessWithRecovery(ctx, changed, turn, recovery); !errors.Is(err, checkpoint.ErrConflict) || checks != 0 {
		t.Fatal(err, checks)
	}
	if err := a.ProcessWithRecovery(ctx, run, turn, recovery); err != nil || checks != 1 {
		t.Fatal(err, checks)
	}
	if err := a.ProcessWithRecovery(ctx, run, turn, recovery); !errors.Is(err, checkpoint.ErrCompleted) || checks != 1 {
		t.Fatal(err, checks)
	}
}
