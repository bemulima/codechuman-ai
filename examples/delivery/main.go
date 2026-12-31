// Delivery demonstrates a private parcel lookup and independent public hours.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/agent/manifest"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

//go:embed agent.yaml
var config []byte

//go:embed status.json
var status []byte

//go:embed hours.json
var hours []byte

// The host supplies the authenticated principal and selected parcel separately.
type request struct{ principal, parcel string }

var denied = errors.New("parcel access denied")

func routes(lookup, opening string) model.Gateway {
	return model.Func(func(_ context.Context, r model.Request) (string, error) {
		switch r.Input {
		case lookup:
			return "shipment.status", nil
		case opening:
			return "pickup.hours", nil
		}
		return "?", nil
	})
}

func build(gateway string, profile, pickup func(context.Context, request) error) (*agent.Agent[request], error) {
	cfg, err := manifest.Parse(config)
	if err != nil {
		return nil, err
	}
	if gateway != "" {
		cfg.Gateway = gateway
	}
	var programs []flow.Program
	for _, raw := range [][]byte{status, hours} {
		p, e := flow.Compile(raw)
		if e != nil {
			return nil, e
		}
		programs = append(programs, p)
	}
	protect := func(name string, check func(context.Context, request) error) (capability.Source[request], error) {
		guard, e := resilience.NewWaitingDependency(2, 1, time.Minute, 50*time.Millisecond)
		if e != nil {
			return capability.Source[request]{}, e
		}
		return capability.Protect(capability.Source[request]{Name: name, Check: check}, guard, resilience.Policy{MaxAttempts: 1, AttemptTimeout: time.Second, Budget: time.Second})
	}
	private, err := protect("profile", profile)
	if err != nil {
		return nil, err
	}
	public, err := protect("locations", pickup)
	if err != nil {
		return nil, err
	}
	reads, err := capability.New(
		capability.Read[request]{Name: "shipment.status", Authorize: func(_ context.Context, q request) error {
			// One synthetic record. In production check the owner's live authorization.
			if q.principal != "alice" || q.parcel != "parcel-42" {
				return denied
			}
			return nil
		}, Required: []capability.Source[request]{private}, Execute: func(context.Context, request, capability.Availability) (flow.Reply, error) {
			return flow.Reply{Body: "Ready for pickup", Reason: "ready"}, nil
		}},
		capability.Read[request]{Name: "pickup.hours", Authorize: func(context.Context, request) error { return nil }, Required: []capability.Source[request]{public}, Execute: func(context.Context, request, capability.Availability) (flow.Reply, error) {
			return flow.Reply{Body: "09:00-18:00", Reason: "hours"}, nil
		}},
	)
	if err != nil {
		return nil, err
	}
	return agent.New(cfg, agent.Components[request]{Programs: programs, Reads: reads, Gateways: map[string]model.Gateway{
		"english": routes("Where is my parcel?", "Opening hours?"),
		"spanish": routes("¿Dónde está mi paquete?", "¿Horario?"),
	}})
}

func online(context.Context, request) error { return nil }
func main() {
	ctx := context.Background()
	a, err := build("", func(context.Context, request) error { return capability.ErrUnavailable }, online)
	if err != nil {
		log.Fatal(err)
	}
	_, err = a.Ask(ctx, "Where is my parcel?", request{"alice", "parcel-42"}, nil)
	if !errors.Is(err, capability.ErrUnavailable) {
		log.Fatal("expected unavailable profile")
	}
	fmt.Println("Profile offline")
	r, err := a.Ask(ctx, "Opening hours?", request{}, nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(r.Body)
	b, err := build("spanish", online, online)
	if err != nil {
		log.Fatal(err)
	}
	r, err = b.Ask(ctx, "¿Dónde está mi paquete?", request{"alice", "parcel-42"}, nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(r.Body)
}
