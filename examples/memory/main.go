// A learner explicitly shares a preference between two chats about Go.
// This example stores no conversation text and needs no gateway or index.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/bemulima/codechuman-ai/memory"
)

type actorKey struct{}
type preference struct{ Format string }

var denied = errors.New("access denied")

// The application owns the original messages and authenticated decisions.
// These small maps stand in for the owner's current records.
type owner struct {
	sources   map[memory.Source]preference
	decisions map[string]memory.Ticket
}

func authorize(ctx context.Context, a memory.Access) error {
	p := a.Slot.Scope
	if ctx.Value(actorKey{}) != p.Subject || p.Subject != "learner" || p.Tenant != "academy" || p.Agent != "guide" ||
		p.Purpose != "examples" || a.Slot.Key != "command.format.v1" ||
		(p.Thread != "chat-a" && p.Thread != "chat-b") || (p.Boundary != "go" && p.Boundary != "python") {
		return denied
	}
	return nil
}

func (o *owner) verify(_ context.Context, v memory.Evidence) error {
	if _, ok := o.sources[v.Source]; !ok {
		return denied
	}
	if v.Access.Operation != memory.Propose {
		if approved, ok := o.decisions[v.ConsentRef]; !ok || approved != v.Ticket {
			return denied
		}
	}
	return nil
}

func (o *owner) validate(_ context.Context, evidence memory.Evidence, v preference) error {
	if recorded, ok := o.sources[evidence.Source]; !ok || recorded != v {
		return denied
	}
	if v.Format != "terminal" && v.Format != "editor" {
		return memory.ErrInvalid
	}
	return nil
}

func run() error {
	ctx := context.WithValue(context.Background(), actorKey{}, "learner")
	source := memory.Source{Ref: "message/42", Revision: 1}
	app := owner{sources: map[memory.Source]preference{source: {"terminal"}}, decisions: map[string]memory.Ticket{}}
	engine := memory.Engine[preference]{Store: &memory.InMemory{}, Authorize: authorize, Verify: app.verify, Validate: app.validate}

	// This explicit request covers both chats within the same subject area.
	// Omit Reach to keep a preference local to the originating chat.
	slot := memory.Slot{Scope: memory.Scope{Tenant: "academy", Agent: "guide", Subject: "learner", Thread: "chat-a", Boundary: "go", Purpose: "examples"},
		Key: "command.format.v1", Reach: memory.AcrossThreads}
	candidate := memory.Candidate[preference]{Slot: slot, Source: source, Value: app.sources[source], ExpiresAt: time.Now().Add(24 * time.Hour)}
	ticket, err := engine.Propose(ctx, candidate)
	if err != nil {
		return err
	}
	if _, err := engine.Recall(ctx, slot); !errors.Is(err, memory.ErrNotFound) {
		return fmt.Errorf("unexpected draft visibility: %v", err)
	}
	fmt.Println("Before consent: no saved preference")

	// Simulate the user's separate decision on the displayed value, source,
	// destination scope and expiry. Never issue this decision from model output.
	app.decisions["decision/1"] = ticket
	ref, err := engine.Confirm(ctx, candidate, memory.Consent{Ticket: ticket, Ref: "decision/1"})
	if err != nil {
		return err
	}

	second := slot
	second.Scope.Thread = "chat-b"
	fact, err := engine.Recall(ctx, second)
	if err != nil {
		return err
	}
	fmt.Printf("Other Go chat: %s (source %s, revision %d)\n", fact.Value.Format, fact.Source.Ref, fact.Ref.Revision)
	another := second
	another.Scope.Boundary = "python"
	if _, err := engine.Recall(ctx, another); !errors.Is(err, memory.ErrNotFound) {
		return fmt.Errorf("unexpected transfer: %v", err)
	}
	fmt.Println("Python chat: no saved preference")

	// An old index may still point at the first revision after withdrawal.
	hit := ref
	delete(app.decisions, "decision/1")
	revoked, err := engine.Revoke(ctx, slot, ref)
	if err != nil {
		return err
	}
	if _, err := engine.Resolve(ctx, second, hit); !errors.Is(err, memory.ErrNotFound) {
		return fmt.Errorf("stale hit: %v", err)
	}
	fmt.Println("After withdrawal: stale search hit ignored")
	if _, err := engine.Forget(ctx, slot, revoked); err != nil {
		return err
	}
	head, err := engine.Inspect(ctx, slot)
	if err != nil {
		return err
	}
	fmt.Printf("Memory: %s (revision %d)\n", head.Status, head.Ref.Revision)
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
