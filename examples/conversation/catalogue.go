package main

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/conversation"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
)

//go:embed search.json
var search []byte

// The catalogue has its own access check and needs no learner profile.
func findCourses(ctx context.Context, thread checkpoint.Run) error {
	p, err := flow.Compile(search)
	if err != nil {
		return err
	}
	reads, err := capability.New(capability.Read[string]{
		Name: "course.search",
		Authorize: func(ctx context.Context, user string) error {
			if ctx.Value(actorKey{}) != user {
				return denied
			}
			return nil
		},
		Execute: func(context.Context, string, capability.Availability) (flow.Reply, error) {
			return flow.Reply{Body: "Go basics and Go concurrency", Reason: "catalogue"}, nil
		},
	})
	if err != nil {
		return err
	}
	gateway := model.Func(func(_ context.Context, r model.Request) (string, error) {
		if r.Input == "Which Go courses can I take?" {
			return "course.search", nil
		}
		return "?", nil
	})
	cfg := agent.Config{Name: "catalogue", Version: 1, Gateway: "demo", Flows: []agent.FlowRef{{Code: "courses", Version: 1}}}
	reader, err := agent.New(cfg, agent.Components[string]{Gateways: map[string]model.Gateway{"demo": gateway}, Programs: []flow.Program{p}, Reads: reads})
	if err != nil {
		return err
	}
	thread.Scope.Boundary = "public-catalogue"
	return conversation.Ask(ctx, thread, reader, conversation.Read[string]{
		ID: "m6", Authorize: authorize,
		Turn: agent.Turn[string]{Question: "Which Go courses can I take?", Input: thread.Scope.Actor, InputRef: "catalogue-v1",
			Accept: func(_ context.Context, reply flow.Reply) error {
				// A production host would stage the reply under the original message ID.
				fmt.Println("Catalogue:", reply.Body)
				return nil
			}},
	})
}
