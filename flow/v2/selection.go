package flowv2

import (
	"context"
	"fmt"

	"github.com/bemulima/codechuman-ai/budget"
	"github.com/bemulima/codechuman-ai/flow"
)

// Event contains only the host's confirmed primary intent or button key.
// Mixed suppresses standalone rules. Never retry a secondary intent.
type Event struct {
	Kind, Key string
	Mixed     bool
}

// Pin is metadata for trusted storage, not a credential. The host must
// bind it to the original authenticated caller, request and event.
type Pin struct {
	Release Release
	Flow    Ref
	Event   Event
}

// Selection retains its engine across publications. It does not record
// side effects or guarantee exactly-once delivery.
type Selection struct {
	pin    Pin
	engine *Engine
}

func (s Selection) Pin() Pin { return s.pin }

func (s Selection) Execute(ctx context.Context, generation budget.Attempt) (Result, error) {
	if s.engine == nil {
		return Result{}, ErrNoRoute
	}
	return s.engine.Execute(ctx, generation)
}

// Select is local and deterministic. Disabled and archived matches block
// fallback to less specific rules. Drafts are invisible to dispatch.
func (s Snapshot) Select(event Event) (Selection, error) {
	if (event.Kind != "intent" && event.Kind != "button") || !flow.ValidIntent(event.Key) {
		return Selection{}, invalid("event", "invalid kind or key")
	}
	r, ok := s.match(event)
	if !ok {
		return Selection{}, ErrNoRoute
	}
	if r.State != Published {
		return Selection{}, ErrDisabled
	}
	return Selection{Pin{s.Release(), r.Ref, event}, s.data.engines[r.Ref.Code]}, nil
}

func (s Snapshot) match(event Event) (Route, bool) {
	if s.data != nil {
		for _, r := range s.data.routes {
			if r.State != Draft && r.Kind == event.Kind && r.Key == event.Key && (!r.Standalone || !event.Mixed) {
				return r, true
			}
		}
	}
	return Route{}, false
}

// History supplies a previously validated snapshot or rebuilds it from
// the exact archived manifest, documents and application bindings.
type History interface {
	Load(context.Context, Release) (Snapshot, error)
}

// Resolve never substitutes another release, even for an identical flow.
func (c *Catalog) Resolve(ctx context.Context, pin Pin, history History) (Selection, error) {
	if err := ctx.Err(); err != nil {
		return Selection{}, err
	}
	if pin.Release.Number < 1 || pin.Release.Digest == "" {
		return Selection{}, ErrHistory
	}
	s := c.Current()
	if s.Release() != pin.Release {
		if history == nil {
			return Selection{}, ErrHistory
		}
		var err error
		s, err = history.Load(ctx, pin.Release)
		if ctx.Err() != nil {
			return Selection{}, ctx.Err()
		}
		if err != nil {
			return Selection{}, fmt.Errorf("%w: %w", ErrHistory, err)
		}
		if s.Release() != pin.Release {
			return Selection{}, ErrHistory
		}
	}
	match, err := s.Select(pin.Event)
	if err != nil || match.pin != pin {
		return Selection{}, ErrHistory
	}
	return match, nil
}
