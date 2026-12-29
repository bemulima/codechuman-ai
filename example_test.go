package codechuman_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
)

// The model selects a read. Only the application knows the customer and
// shipment IDs. The carrier record supplies both ownership and status.
func Example() {
	type request struct{ Customer, Shipment string }
	parcels := map[string]struct{ owner, status string }{
		"parcel-7": {"buyer-1", "Out for delivery"},
	}
	reads, err := capability.New(capability.Read[request]{
		Name: "shipment.status",
		Authorize: func(_ context.Context, q request) error {
			p, ok := parcels[q.Shipment]
			if !ok || q.Customer == "" || p.owner != q.Customer {
				return errors.New("access denied")
			}
			return nil
		},
		Execute: func(_ context.Context, q request, _ capability.Availability) (flow.Reply, error) {
			return flow.Reply{Body: parcels[q.Shipment].status, Reason: "tracking"}, nil
		},
	})
	if err != nil {
		panic(err)
	}
	program, err := flow.Compile([]byte(`{
 "code":"track","version":1,"intent":"shipment.status","entry":"load",
 "steps":[
   {"id":"load","kind":"read","action":"shipment.status","next":{"ok":"show"}},
   {"id":"show","kind":"respond","next":{"ok":"end"}},
   {"id":"end","kind":"end"}
 ]
 }`))
	if err != nil {
		panic(err)
	}

	gateway := model.Func(func(_ context.Context, r model.Request) (string, error) {
		if r.Input == "Where is my parcel?" {
			return "shipment.status", nil
		}
		return "?", nil
	})
	assistant, err := agent.New(agent.Config{
		Name: "delivery", Version: 1, Gateway: "demo",
		Flows: []agent.FlowRef{{Code: "track", Version: 1}},
	}, agent.Components[request]{
		Reads: reads, Programs: []flow.Program{program},
		Gateways: map[string]model.Gateway{"demo": gateway},
	})
	if err != nil {
		panic(err)
	}

	// Production hosts authenticate the caller and approve the question first.
	q := request{Customer: "buyer-1", Shipment: "parcel-7"}
	reply, err := assistant.Ask(context.Background(), "Where is my parcel?", q, nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(reply.Body)
	// Output: Out for delivery
}
