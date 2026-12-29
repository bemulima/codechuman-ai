package interrupt_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/interrupt"
	"github.com/bemulima/codechuman-ai/subgraph"
)

type order struct {
	Item  string
	Count int
}

var denied = errors.New("access denied")

type identity struct{}

func fixture() (context.Context, interrupt.Gate[order], interrupt.Proposal[order]) {
	ctx := context.WithValue(context.Background(), identity{}, "user")
	scope := checkpoint.Scope{Tenant: "t", RunID: "draft-1", Thread: "chat", Actor: "user", Subject: "account", Boundary: "shop", Release: 4}
	g := interrupt.Gate[order]{Run: checkpoint.Run{Store: &checkpoint.Memory{}, Scope: scope, TTL: time.Minute}, Action: "order.create",
		Authorize: func(ctx context.Context, a interrupt.Access) error {
			if a.Scope.Actor != ctx.Value(identity{}) {
				return denied
			}
			return nil
		}}
	p := interrupt.Proposal[order]{Revision: 1, Payload: order{"tea", 1}, ExpiresAt: time.Now().Add(time.Hour), Allowed: interrupt.Approve | interrupt.RequestRevision | interrupt.Cancel}
	return ctx, g, p
}

func check(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestRevisionAndDecisions(t *testing.T) {
	ctx, g, p := fixture()
	s, err := g.Open(ctx, p)
	check(t, err, nil)
	if s.Status != interrupt.Waiting || !s.ExpiresAt.Equal(p.ExpiresAt.Truncate(time.Millisecond)) {
		t.Fatal(s)
	}
	same, err := g.Open(ctx, p)
	check(t, err, nil)
	if same != s {
		t.Fatal(same)
	}
	_, err = g.Execute(ctx, p, interrupt.Owner[order]{})
	check(t, err, interrupt.ErrTransition)
	for _, bad := range []interrupt.Decision{0, 8, interrupt.Approve | interrupt.Cancel} {
		_, err = g.Decide(ctx, s.Ticket, bad)
		check(t, err, interrupt.ErrDecision)
	}
	_, err = g.Revise(ctx, s.Ticket, p)
	check(t, err, interrupt.ErrTransition)
	fake := s.Ticket
	fake.Digest = strings.Repeat("a", 64)
	_, err = g.Decide(ctx, fake, interrupt.Approve)
	check(t, err, interrupt.ErrStale)
	requested, err := g.Decide(ctx, s.Ticket, interrupt.RequestRevision)
	check(t, err, nil)
	if requested.Status != interrupt.RevisionRequested {
		t.Fatal(requested)
	}
	_, err = g.Decide(ctx, s.Ticket, interrupt.Approve)
	check(t, err, interrupt.ErrTransition)
	_, err = g.Revise(ctx, s.Ticket, p)
	check(t, err, interrupt.ErrStale)
	p2 := p
	p2.Revision++
	p2.Payload.Count++
	p2.Allowed = interrupt.Approve | interrupt.Cancel
	p2.ExpiresAt = time.UnixMilli(1)
	_, err = g.Revise(ctx, s.Ticket, p2)
	check(t, err, interrupt.ErrInvalid)
	still, err := g.Inspect(ctx)
	check(t, err, nil)
	if still != requested {
		t.Fatal(still)
	}
	p2.ExpiresAt = p.ExpiresAt.Add(-time.Minute)
	replacement, err := g.Revise(ctx, s.Ticket, p2)
	check(t, err, nil)
	if replacement.Status != interrupt.Waiting || replacement.Ticket.Revision != 2 || replacement.Ticket.Digest == s.Ticket.Digest {
		t.Fatal(replacement)
	}
	_, err = g.Open(ctx, p)
	check(t, err, interrupt.ErrStale)
	_, err = g.Decide(ctx, s.Ticket, interrupt.Approve)
	check(t, err, interrupt.ErrStale)
	_, err = g.Decide(ctx, replacement.Ticket, interrupt.RequestRevision)
	check(t, err, interrupt.ErrDecision)
	cancelled, err := g.Decide(ctx, replacement.Ticket, interrupt.Cancel)
	check(t, err, nil)
	if cancelled.Status != interrupt.Cancelled {
		t.Fatal(cancelled)
	}
	_, err = g.Execute(ctx, p2, interrupt.Owner[order]{})
	check(t, err, checkpoint.ErrCompleted)
	_, err = g.Decide(ctx, replacement.Ticket, interrupt.Approve)
	check(t, err, checkpoint.ErrCompleted)
	_, err = g.Open(ctx, p2)
	check(t, err, checkpoint.ErrCompleted)
	terminal, err := g.Inspect(ctx)
	check(t, err, nil)
	if terminal != cancelled {
		t.Fatal(terminal)
	}
}

func TestAuthorizationAndBinding(t *testing.T) {
	ctx, g, p := fixture()
	untrusted := context.Background()
	_, err := g.Inspect(untrusted)
	check(t, err, denied)
	_, err = g.Inspect(ctx)
	check(t, err, checkpoint.ErrNotFound)
	_, err = g.Open(untrusted, p)
	check(t, err, denied)
	s, err := g.Open(ctx, p)
	check(t, err, nil)
	for _, change := range []func(*interrupt.Gate[order]){
		func(h *interrupt.Gate[order]) { h.Run.Scope.Release++ },
		func(h *interrupt.Gate[order]) { h.Run.Scope.Actor = "another" },
		func(h *interrupt.Gate[order]) { h.Run.Scope.Subject = "another" },
		func(h *interrupt.Gate[order]) { h.Run.Scope.Thread = "another" },
		func(h *interrupt.Gate[order]) { h.Run.Scope.Boundary = "another" },
		func(h *interrupt.Gate[order]) { h.Action = "other.action" },
	} {
		h := g
		change(&h)
		got, err := h.Decide(context.WithValue(ctx, identity{}, h.Run.Scope.Actor), s.Ticket, interrupt.Approve)
		check(t, err, checkpoint.ErrConflict)
		if got != (interrupt.Snapshot{}) {
			t.Fatal(got)
		}
	}
	other := g
	other.Run.Scope.Tenant = "elsewhere"
	_, err = other.Decide(ctx, s.Ticket, interrupt.Approve)
	check(t, err, checkpoint.ErrNotFound)
	alt, err := other.Open(ctx, p)
	check(t, err, nil)
	if alt.Ticket == s.Ticket {
		t.Fatal("cross-tenant ticket")
	}
	_, err = g.Decide(ctx, alt.Ticket, interrupt.Approve)
	check(t, err, interrupt.ErrStale)
	_, err = g.Decide(untrusted, s.Ticket, interrupt.Cancel)
	check(t, err, denied)
	_, err = g.Revise(untrusted, s.Ticket, p)
	check(t, err, denied)
	_, err = g.Execute(untrusted, p, interrupt.Owner[order]{})
	check(t, err, denied)
	h := g
	h.Authorize = func(_ context.Context, a interrupt.Access) error {
		if a.Purpose == interrupt.Decide && a.Decision == interrupt.Approve && a.Action == g.Action && a.Scope == g.Run.Scope {
			return denied
		}
		return nil
	}
	_, err = h.Decide(ctx, s.Ticket, interrupt.Approve)
	check(t, err, denied)
	_, err = h.Decide(ctx, s.Ticket, interrupt.Cancel)
	check(t, err, nil)
	got, err := g.Inspect(untrusted)
	check(t, err, denied)
	if got != (interrupt.Snapshot{}) {
		t.Fatal(got)
	}
}

func TestChildResume(t *testing.T) {
	ctx, g, p := fixture()
	scope := g.Run.Scope
	parent := subgraph.Parent{ID: scope.RunID, Code: "order", Tenant: scope.Tenant, Actor: scope.Actor, Subject: scope.Subject, Scope: scope.Boundary, Release: scope.Release}
	child := subgraph.Contract[order, interrupt.Snapshot]{Code: "review", Version: 1, Run: func(ctx context.Context, inv subgraph.Invocation, in order) (interrupt.Snapshot, error) {
		h := g
		h.Run.Scope.RunID = inv.Pin.ID
		h.Child = &inv.Pin
		return h.Inspect(ctx)
	}}
	pin, err := subgraph.Prepare(ctx, parent, "approve", child, p.Payload)
	check(t, err, nil)
	g.Child = &pin
	_, err = g.Open(ctx, p)
	check(t, err, checkpoint.ErrConflict)
	g.Run.Scope.RunID = pin.ID
	s, err := g.Open(ctx, p)
	check(t, err, nil)
	changed := pin
	changed.Version++
	g.Child = &changed
	_, err = g.Decide(ctx, s.Ticket, interrupt.Approve)
	check(t, err, checkpoint.ErrConflict)
	got, err := subgraph.Resume(ctx, parent, "approve", child, p.Payload, pin)
	check(t, err, nil)
	if got != s {
		t.Fatal(got)
	}
	_, err = subgraph.Resume(context.Background(), parent, "approve", child, p.Payload, pin)
	check(t, err, denied)
	parent.ID = "another"
	_, err = subgraph.Resume(ctx, parent, "approve", child, p.Payload, pin)
	check(t, err, subgraph.ErrConflict)
}

func race(t *testing.T, fn func() error, loser error) {
	t.Helper()
	const workers = 16
	start := make(chan struct{})
	ch := make(chan error, workers)
	for range workers {
		go func() { <-start; ch <- fn() }()
	}
	close(start)
	wins := 0
	for range workers {
		err := <-ch
		if err == nil {
			wins++
		} else if !errors.Is(err, checkpoint.ErrBusy) && !errors.Is(err, loser) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("winners %d", wins)
	}
}

func TestOneDecisionAndEffect(t *testing.T) {
	ctx, g, p := fixture()
	s, err := g.Open(ctx, p)
	check(t, err, nil)
	race(t, func() error { _, err := g.Decide(ctx, s.Ticket, interrupt.Approve); return err }, interrupt.ErrTransition)
	got, err := g.Open(ctx, p)
	check(t, err, nil)
	if got.Status != interrupt.Approved {
		t.Fatal(got)
	}
	var count atomic.Int32
	owner := interrupt.Owner[order]{
		Validate: func(context.Context, interrupt.Operation, order) error { return nil },
		Commit: func(_ context.Context, op interrupt.Operation, _ order) (interrupt.Receipt, error) {
			count.Add(1)
			return interrupt.Receipt{Operation: op, Ref: "ok/1"}, nil
		},
		Lookup: func(context.Context, interrupt.Operation) (interrupt.Receipt, error) {
			return interrupt.Receipt{}, errors.New("unexpected lookup")
		},
	}
	race(t, func() error { _, err := g.Execute(ctx, p, owner); return err }, checkpoint.ErrCompleted)
	final, err := g.Inspect(ctx)
	check(t, err, nil)
	if final.Status != interrupt.Applied || final.ReceiptRef != "ok/1" || count.Load() != 1 {
		t.Fatal(final, count.Load())
	}
}

func TestGateRefusesUnsafeConfiguration(t *testing.T) {
	ctx, g, p := fixture()
	h := g
	h.Authorize = nil
	_, err := h.Open(ctx, p)
	check(t, err, interrupt.ErrInvalid)
	h = g
	h.Action = "untrusted action"
	_, err = h.Open(ctx, p)
	check(t, err, interrupt.ErrInvalid)
	h = g
	h.Run.Store = struct{ checkpoint.Store }{g.Run.Store}
	_, err = h.Open(ctx, p)
	check(t, err, checkpoint.ErrInvalid)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = g.Open(canceled, p)
	check(t, err, context.Canceled)
	invalid := p
	invalid.Allowed = 0
	_, err = g.Open(ctx, invalid)
	check(t, err, interrupt.ErrInvalid)
	// A failed admission must not reserve the ID under an unrelated binding.
	g.Run.Scope.Release++
	_, err = g.Open(ctx, p)
	check(t, err, nil)
}
