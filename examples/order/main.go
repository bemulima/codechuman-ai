// A host selects the next missing detail, then previews an order with two
// nested typed operations. This example does not place an order.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"

	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/subgraph"
)

//go:embed details.json
var details []byte

type order struct{ Size, Pickup string }

func main() {
	ctx := context.Background()
	questions, err := flow.CompileCollection(details, "size", "pickup")
	if err != nil {
		log.Fatal(err)
	}
	// Each set of missing fields would normally come from the host's current order.
	for _, missing := range [][]string{{"pickup", "size"}, {"pickup"}, nil} {
		field, err := questions.Next(ctx, missing, nil)
		if err != nil {
			log.Fatal(err)
		}
		if field != "" {
			fmt.Println("Ask for", field)
		}
	}
	root := subgraph.Parent{ID: "request-42", Code: "checkout", Tenant: "cafe", Actor: "assistant", Subject: "customer", Scope: "cart@3", Release: 1}
	format := subgraph.Contract[order, string]{Code: "format", Version: 1, Run: func(_ context.Context, _ subgraph.Invocation, o order) (string, error) {
		return fmt.Sprintf("%s coffee for %s", o.Size, o.Pickup), nil
	}}
	preview := subgraph.Contract[order, string]{Code: "preview", Version: 1, Run: func(ctx context.Context, call subgraph.Invocation, o order) (string, error) {
		return subgraph.Call(ctx, call.AsParent(), "line", format, o)
	}}
	input := order{"Large", "10:30"}
	pin, err := subgraph.Prepare(ctx, root, "summary", preview, input)
	if err != nil {
		log.Fatal(err)
	}
	// A production host stores the pin and reauthorizes before resuming.
	summary, err := subgraph.Resume(ctx, root, "summary", preview, input, pin)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(summary)
}
