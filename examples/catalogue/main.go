// An unavailable profile blocks personal progress. The next request in the
// same session reads a public catalogue without touching the profile.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"

	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
)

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

func main() {
	checks := 0
	profile := capability.Source[session]{Name: "profile", Check: func(context.Context, session) error {
		checks++
		return capability.ErrUnavailable
	}}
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
		log.Fatal(err)
	}
	caller := session{user: "demo"}
	for _, raw := range [][]byte{progress, search} {
		program, err := flow.Compile(raw)
		if err != nil {
			log.Fatal(err)
		}
		before := checks
		result, err := registry.Run(context.Background(), program, caller, nil)
		switch {
		case errors.Is(err, capability.ErrUnavailable):
			fmt.Printf("%s: temporarily unavailable", program.Intent())
		case err != nil:
			log.Fatal(err)
		default:
			fmt.Printf("%s: %s", program.Intent(), result.Body)
		}
		fmt.Printf(" (profile checks: %d)\n", checks-before)
	}
}
