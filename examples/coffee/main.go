// A coffee menu works without the optional loyalty service.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"

	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
)

//go:embed menu.json
var menu []byte

type visit struct{ loyaltyOnline bool }

func main() {
	p, err := flow.Compile(menu)
	if err != nil {
		log.Fatal(err)
	}
	registry, err := capability.New(capability.Read[visit]{
		Name:      "menu.read",
		Authorize: func(context.Context, visit) error { return nil }, // public menu
		Optional: []capability.Source[visit]{
			{Name: "loyalty", Check: func(_ context.Context, v visit) error {
				if !v.loyaltyOnline {
					return capability.ErrUnavailable
				}
				return nil
			}},
		},
		Execute: func(_ context.Context, _ visit, a capability.Availability) (flow.Reply, error) {
			if a.Has("loyalty") {
				return flow.Reply{Body: "Espresso, latte (rewards available)", Reason: "rewards_menu"}, nil
			}
			return flow.Reply{Body: "Espresso, latte", Reason: "standard_menu"}, nil
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, online := range []bool{false, true} {
		result, err := registry.Run(context.Background(), p, visit{online}, nil)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(result.Body)
	}
}
