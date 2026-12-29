// A shop indexes an approved label and keeps the customer's exact preference
// in structured memory. The example uses one authenticated user and one slot.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/bemulima/codechuman-ai/events"
	"github.com/bemulima/codechuman-ai/memory"
	"github.com/bemulima/codechuman-ai/search"
)

// A single-document test double for the offline example.
type index struct {
	doc     search.Document
	offline bool
}

func (i *index) Put(_ context.Context, d search.Document) error { i.doc = d; return nil }
func (i *index) Remove(_ context.Context, ref memory.Ref) error {
	if i.doc.Ref.ID == ref.ID && i.doc.Ref.Revision <= ref.Revision {
		i.doc = search.Document{}
	}
	return nil
}
func (i *index) Rank(_ context.Context, q search.Query, allowed []memory.Ref) ([]memory.Ref, error) {
	if i.offline {
		return nil, search.ErrUnavailable
	}
	if slices.Contains(allowed, i.doc.Ref) && time.Now().Before(i.doc.ExpiresAt) && strings.Contains(i.doc.Text, q.Text) {
		return []memory.Ref{i.doc.Ref}, nil
	}
	return nil, nil
}

type identity struct{}

var denied = errors.New("access denied")

func run() error {
	ctx := context.WithValue(context.Background(), identity{}, "customer")
	slot := memory.Slot{Scope: memory.Scope{Tenant: "shop", Agent: "barista", Subject: "customer", Boundary: "menu", Purpose: "order", Thread: "visit"}, Key: "drink.v1"}
	candidate := memory.Candidate[string]{Slot: slot, Source: memory.Source{Ref: "choice/1", Revision: 1}, Value: "small latte", ExpiresAt: time.Now().Add(time.Hour)}
	var decision memory.Ticket
	engine := memory.Engine[string]{
		Store: &memory.InMemory{},
		Authorize: func(ctx context.Context, a memory.Access) error {
			if ctx.Value(identity{}) != slot.Scope.Subject || a.Slot != slot {
				return denied
			}
			return nil
		},
		Verify: func(_ context.Context, e memory.Evidence) error {
			if e.Source != candidate.Source {
				return denied
			}
			if e.Access.Operation != memory.Propose && (e.ConsentRef != "yes/1" || e.Ticket != decision) {
				return denied
			}
			return nil
		},
		Validate: func(_ context.Context, _ memory.Evidence, v string) error {
			if v != candidate.Value {
				return denied
			}
			return nil
		},
	}
	ticket, err := engine.Propose(ctx, candidate)
	if err != nil {
		return err
	}
	// The customer agrees to remember the drink and index its category.
	decision = ticket
	ref, err := engine.Confirm(ctx, candidate, memory.Consent{Ticket: decision, Ref: "yes/1"})
	if err != nil {
		return err
	}

	idx := &index{}
	allow := func(ctx context.Context, s memory.Slot, r memory.Ref) (bool, error) {
		return ctx.Value(identity{}) == slot.Scope.Subject && s == slot && r == decision.Ref, nil
	}
	projector := search.Projector[string]{Engine: engine, Index: idx, Allow: allow,
		Slot: func(_ context.Context, id string) (memory.Slot, error) {
			if id != ref.ID {
				return memory.Slot{}, denied
			}
			return slot, nil
		},
		Project: func(_ context.Context, _ memory.Slot, f memory.Fact[string]) (search.Projection, error) {
			if f.Ref != ref || f.Value != "small latte" {
				return search.Projection{}, denied
			}
			return search.Projection{ID: 1, Text: "coffee"}, nil
		},
	}
	deliver := func(r memory.Ref, status memory.Status) error {
		data, err := (events.Change{Ref: r, Status: status}).Encode()
		if err != nil {
			return err
		}
		return events.Consume(ctx, data, projector.Publish)
	}
	if err := deliver(ref, memory.Confirmed); err != nil {
		return err
	}
	finder := search.Finder[string]{Engine: engine, Index: idx, Allow: allow,
		Authorize: func(ctx context.Context, s memory.Scope, q search.Query) error {
			if ctx.Value(identity{}) != s.Subject || s != slot.Scope || q.Text != "coffee" || len(q.Vector) > 0 {
				return denied
			}
			return nil
		},
	}
	find := func() ([]memory.Fact[string], error) {
		return finder.Find(ctx, search.Query{Text: "coffee", Limit: 1}, []memory.Slot{slot})
	}
	hits, err := find()
	if err != nil {
		return err
	}
	if len(hits) != 1 {
		return errors.New("missing search result")
	}
	fmt.Println("Coffee preference:", hits[0].Value)

	idx.offline = true
	if _, err := find(); !errors.Is(err, search.ErrUnavailable) {
		return errors.New("expected an offline index")
	}
	// The shop also permits direct access to this specific key.
	direct, err := engine.Recall(ctx, slot)
	if err != nil {
		return err
	}
	fmt.Println("Index offline, direct lookup:", direct.Value)

	revoked, err := engine.Revoke(ctx, slot, ref)
	if err != nil {
		return err
	}
	idx.offline = false
	// The old document still exists until the worker receives the change.
	hits, err = find()
	if err != nil {
		return err
	}
	fmt.Println("After withdrawal, results before index cleanup:", len(hits))
	if err := deliver(revoked, memory.Revoked); err != nil {
		return err
	}
	fmt.Println("Index cleared:", idx.doc.ID == 0)
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
