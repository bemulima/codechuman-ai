// A model selects an order lookup. The first read fails. Rebuild the agent
// and resume the same execution without calling the model again.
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
)

const definition = `{
  "code":"track_order","version":1,"intent":"order.status","entry":"lookup",
  "steps":[
    {"id":"lookup","kind":"read","action":"order.status","next":{"ok":"show"}},
    {"id":"show","kind":"respond","next":{"ok":"finish"}},
    {"id":"finish","kind":"end"}
  ]
}`

type order struct{ caller, owner, id string }

type shop struct {
	online                        bool
	generations, checks, accepted int
}

func (s *shop) build() (*agent.Agent[order], error) {
	p, err := flow.Compile([]byte(definition))
	if err != nil {
		return nil, err
	}
	registry, err := capability.New(capability.Read[order]{
		Name: "order.status",
		Authorize: func(_ context.Context, q order) error {
			s.checks++
			if q.caller == "" || q.caller != q.owner {
				return errors.New("access denied")
			}
			return nil
		},
		Execute: func(_ context.Context, q order, _ capability.Availability) (flow.Reply, error) {
			if !s.online {
				return flow.Reply{}, capability.ErrUnavailable
			}
			return flow.Reply{Body: "Order " + q.id + " is ready", Reason: "ready"}, nil
		},
	})
	if err != nil {
		return nil, err
	}
	gateway := model.Func(func(context.Context, model.Request) (string, error) {
		s.generations++
		return "order.status", nil
	})
	return agent.New(agent.Config{
		Name: "shop", Version: 1, Gateway: "demo", Flows: []agent.FlowRef{{Code: "track_order", Version: 1}},
	}, agent.Components[order]{
		Gateways: map[string]model.Gateway{"demo": gateway},
		Programs: []flow.Program{p},
		Reads:    registry,
	})
}

func main() {
	ctx := context.Background()
	s := &shop{}
	run := checkpoint.Run{
		Store: &checkpoint.Memory{}, TTL: time.Minute,
		Scope: checkpoint.Scope{Tenant: "shop", RunID: "event-42", Thread: "chat-7",
			Actor: "customer-1", Subject: "customer-1", Boundary: "order-12", Release: 1},
	}
	turn := agent.Turn[order]{
		Question: "Where is my order?",
		Input:    order{caller: "customer-1", owner: "customer-1", id: "12"},
		InputRef: "order-12.request-1",
		Accept: func(_ context.Context, reply flow.Reply) error {
			// In production, atomically stage a private reply under the tenant
			// and run ID. This local example only prints it.
			s.accepted++
			fmt.Println(reply.Body)
			return nil
		},
	}
	first, err := s.build()
	if err != nil {
		log.Fatal(err)
	}
	if err := first.Process(ctx, run, turn); !errors.Is(err, capability.ErrUnavailable) {
		log.Fatalf("expected a temporary read failure, got %v", err)
	}
	fmt.Println("Order service offline. Selection saved.")
	s.online = true
	resumed, err := s.build()
	if err != nil {
		log.Fatal(err)
	}
	if err := resumed.Process(ctx, run, turn); err != nil {
		log.Fatal(err)
	}
	if err := resumed.Process(ctx, run, turn); !errors.Is(err, checkpoint.ErrCompleted) {
		log.Fatalf("expected an ignored duplicate, got %v", err)
	}
	fmt.Printf("Model calls %d, authorization checks %d, accepted replies %d\n", s.generations, s.checks, s.accepted)
}
