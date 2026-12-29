// An unavailable profile blocks personal progress. The next request in the
// same session reads a public catalogue without touching the profile.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/agent/manifest"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
)

//go:embed agent.yaml
var config []byte

//go:embed progress.json
var progress []byte

//go:embed search.json
var search []byte

type session struct{ user string }

func authorize(_ context.Context, s session) error {
	// In production, obtain the principal from the host's authenticated session.
	if s.user == "" {
		return errors.New("sign in required")
	}
	return nil
}

// demo is a deterministic substitute for a gateway. Only these test questions
// are recognized. No network, credentials or provider account is required.
func demo(_ context.Context, request model.Request) (string, error) {
	switch request.Input {
	case "Show my progress":
		return "progress.read", nil
	case "Find Go courses":
		return "course.search", nil
	default:
		return "?", nil
	}
}

func build(profile capability.Source[session], gateways map[string]model.Gateway) (*agent.Agent[session], error) {
	registry, err := capability.New(
		capability.Read[session]{Name: "progress.read", Authorize: authorize, Required: []capability.Source[session]{profile},
			Execute: func(context.Context, session, capability.Availability) (flow.Reply, error) {
				return flow.Reply{Body: "Lesson 2 of 6", Reason: "progress"}, nil
			}},
		capability.Read[session]{Name: "course.search", Authorize: authorize,
			Execute: func(context.Context, session, capability.Availability) (flow.Reply, error) {
				return flow.Reply{Body: "Go basics, Go concurrency", Reason: "catalogue"}, nil
			}},
	)
	if err != nil {
		return nil, err
	}
	cfg, err := manifest.Parse(config)
	if err != nil {
		return nil, err
	}
	var programs []flow.Program
	for _, raw := range [][]byte{progress, search} {
		p, err := flow.Compile(raw)
		if err != nil {
			return nil, err
		}
		programs = append(programs, p)
	}
	return agent.New(cfg, agent.Components[session]{
		Gateways: gateways,
		Programs: programs,
		Reads:    registry,
	})
}

func main() {
	checks := 0
	profile := capability.Source[session]{Name: "profile", Check: func(context.Context, session) error {
		checks++
		return capability.ErrUnavailable
	}}
	assistant, err := build(profile, map[string]model.Gateway{"demo": model.Func(demo)})
	if err != nil {
		log.Fatal(err)
	}
	caller := session{user: "demo"}
	for _, question := range []string{"Show my progress", "Find Go courses"} {
		before := checks
		result, err := assistant.Ask(context.Background(), question, caller, nil)
		switch {
		case errors.Is(err, capability.ErrUnavailable):
			fmt.Printf("%s: temporarily unavailable", question)
		case err != nil:
			log.Fatal(err)
		default:
			fmt.Printf("%s: %s", question, result.Body)
		}
		fmt.Printf(" (profile checks: %d)\n", checks-before)
	}
}
