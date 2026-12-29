// A simulated provider and outbox both commit successfully, then lose
// their acknowledgements. Recover by checking the two owner receipts.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

const menu = `{
  "code":"menu","version":1,"intent":"menu.read","entry":"load",
  "steps":[
    {"id":"load","kind":"read","action":"menu.read","next":{"ok":"show"}},
    {"id":"show","kind":"respond","next":{"ok":"end"}},
    {"id":"end","kind":"end"}
  ]
}`

// A single-threaded stand-in for two owners. Production owners must persist
// receipts atomically with the effect and deduplicate by the original key.
type owners struct {
	receipts                      map[string]agent.Receipt
	modelCalls, accepted, lookups int
}

func (o *owners) commit(ctx context.Context, intent string) error {
	op, ok := agent.CurrentOperation(ctx)
	if !ok {
		return errors.New("missing operation")
	}
	if _, found := o.receipts[op.Key()]; found {
		return errors.New("duplicate dispatch")
	}
	o.receipts[op.Key()] = agent.Receipt{Operation: op, Outcome: agent.Applied, Intent: intent}
	return context.DeadlineExceeded // the owner committed but the reply was lost
}

func (o *owners) lookup(_ context.Context, op agent.Operation) (agent.Receipt, error) {
	o.lookups++
	fmt.Println("Checking receipt for", op.Stage)
	// A missing entry yields the zero-value Unknown outcome.
	return o.receipts[op.Key()], nil
}

func main() {
	p, err := flow.Compile([]byte(menu))
	if err != nil {
		log.Fatal(err)
	}
	reads, err := capability.New(capability.Read[string]{
		Name: "menu.read",
		Authorize: func(_ context.Context, actor string) error {
			if actor != "customer" {
				return errors.New("access denied")
			}
			return nil
		},
		Execute: func(context.Context, string, capability.Availability) (flow.Reply, error) {
			return flow.Reply{Body: "Espresso and tea", Reason: "menu"}, nil
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	o := &owners{receipts: make(map[string]agent.Receipt)}
	gateway := model.Func(func(ctx context.Context, _ model.Request) (string, error) {
		o.modelCalls++
		return "", o.commit(ctx, "menu.read")
	})
	a, err := agent.New(agent.Config{Name: "cafe", Version: 1, Gateway: "demo", Flows: []agent.FlowRef{{Code: "menu", Version: 1}}},
		agent.Components[string]{Gateways: map[string]model.Gateway{"demo": gateway}, Programs: []flow.Program{p}, Reads: reads})
	if err != nil {
		log.Fatal(err)
	}
	run := checkpoint.Run{Store: &checkpoint.Memory{}, TTL: time.Minute,
		Scope: checkpoint.Scope{Tenant: "cafe", RunID: "event-8", Thread: "chat-5", Actor: "customer", Subject: "customer", Boundary: "store-2", Release: 1}}
	turn := agent.Turn[string]{
		Question: "What is on the menu?", Input: "customer", InputRef: "request-8",
		Accept: func(ctx context.Context, reply flow.Reply) error {
			o.accepted++
			fmt.Println("Outbox received", reply.Body)
			return o.commit(ctx, "")
		},
	}
	r := agent.Recovery{
		Policy: resilience.Policy{MaxAttempts: 3, AttemptTimeout: time.Second, Budget: 5 * time.Second,
			Backoff: 10 * time.Millisecond, MaxBackoff: 100 * time.Millisecond},
		Lookup: o.lookup,
	}
	if err := a.ProcessWithRecovery(context.Background(), run, turn, r); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Model calls %d, outbox calls %d, receipt checks %d\n", o.modelCalls, o.accepted, o.lookups)
}
