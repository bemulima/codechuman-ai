package interrupt_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/interrupt"
)

func approve(t *testing.T, ctx context.Context, g interrupt.Gate[order], p interrupt.Proposal[order]) interrupt.Snapshot {
	t.Helper()
	s, err := g.Open(ctx, p)
	check(t, err, nil)
	s, err = g.Decide(ctx, s.Ticket, interrupt.Approve)
	check(t, err, nil)
	if s.Status != interrupt.Approved {
		t.Fatal(s)
	}
	return s
}

func TestValidateBeforeCommit(t *testing.T) {
	ctx, g, p := fixture()
	s := approve(t, ctx, g, p)
	_, err := g.Execute(ctx, p, interrupt.Owner[order]{})
	check(t, err, interrupt.ErrInvalid)
	for _, alter := range []func(*interrupt.Proposal[order]){
		func(q *interrupt.Proposal[order]) { q.Revision++ },
		func(q *interrupt.Proposal[order]) { q.Payload.Count++ },
		func(q *interrupt.Proposal[order]) { q.ExpiresAt = q.ExpiresAt.Add(time.Second) },
		func(q *interrupt.Proposal[order]) { q.Allowed = interrupt.Approve },
	} {
		q := p
		alter(&q)
		_, err = g.Execute(ctx, q, interrupt.Owner[order]{})
		check(t, err, interrupt.ErrStale)
	}
	invalidated := errors.New("source revision has changed")
	owner := interrupt.Owner[order]{
		Validate: func(context.Context, interrupt.Operation, order) error { return invalidated },
		Commit: func(context.Context, interrupt.Operation, order) (interrupt.Receipt, error) {
			t.Fatal("commit")
			return interrupt.Receipt{}, nil
		},
		Lookup: func(context.Context, interrupt.Operation) (interrupt.Receipt, error) {
			t.Fatal("lookup")
			return interrupt.Receipt{}, nil
		},
	}
	_, err = g.Execute(ctx, p, owner)
	check(t, err, invalidated)
	revoked := false
	h := g
	h.Authorize = func(ctx context.Context, a interrupt.Access) error {
		if revoked {
			return denied
		}
		return g.Authorize(ctx, a)
	}
	owner.Validate = func(context.Context, interrupt.Operation, order) error { revoked = true; return nil }
	_, err = h.Execute(ctx, p, owner)
	check(t, err, denied)
	still, err := g.Inspect(ctx)
	check(t, err, nil)
	if still != s {
		t.Fatal(still)
	}
}

func TestRejectPayloadMutation(t *testing.T) {
	ctx, base, p := fixture()
	g := interrupt.Gate[*order]{Run: base.Run, Action: base.Action, Authorize: base.Authorize}
	ptr := interrupt.Proposal[*order]{Revision: p.Revision, Payload: &p.Payload, Allowed: p.Allowed, ExpiresAt: p.ExpiresAt}
	s, err := g.Open(ctx, ptr)
	check(t, err, nil)
	_, err = g.Decide(ctx, s.Ticket, interrupt.Approve)
	check(t, err, nil)
	_, err = g.Execute(ctx, ptr, interrupt.Owner[*order]{
		Validate: func(_ context.Context, _ interrupt.Operation, o *order) error { o.Count++; return nil },
		Commit: func(context.Context, interrupt.Operation, *order) (interrupt.Receipt, error) {
			t.Fatal("commit")
			return interrupt.Receipt{}, nil
		},
		Lookup: func(context.Context, interrupt.Operation) (interrupt.Receipt, error) {
			t.Fatal("lookup")
			return interrupt.Receipt{}, nil
		},
	})
	check(t, err, interrupt.ErrStale)
}

// Move only the proposal deadline past the store's clock. Lease TTL stays real.
type timed struct {
	*checkpoint.Memory
	expired bool
	lost    bool
}

func (s *timed) SaveUntil(ctx context.Context, l checkpoint.Lease, next checkpoint.State, end time.Time, fallback checkpoint.State) (checkpoint.Lease, error) {
	if s.expired {
		end = time.UnixMilli(1)
	}
	saved, err := s.Memory.SaveUntil(ctx, l, next, end, fallback)
	if s.lost && err == nil {
		return checkpoint.Lease{}, context.DeadlineExceeded
	}
	return saved, err
}

func TestExpiry(t *testing.T) {
	for _, stage := range []string{"open", "inspect", "decide", "revise", "approved", "validating"} {
		t.Run(stage, func(t *testing.T) {
			ctx, g, p := fixture()
			store := &timed{Memory: &checkpoint.Memory{}}
			g.Run.Store = store
			if stage == "open" {
				p.ExpiresAt = time.UnixMilli(1)
			}
			s, err := g.Open(ctx, p)
			if stage != "open" {
				check(t, err, nil)
			}
			switch stage {
			case "inspect":
				store.expired = true
			case "decide":
				store.expired = true
				_, err = g.Decide(ctx, s.Ticket, interrupt.Approve)
			case "revise":
				_, err = g.Decide(ctx, s.Ticket, interrupt.RequestRevision)
				check(t, err, nil)
				p.Revision++
				p.ExpiresAt = p.ExpiresAt.Add(time.Hour)
				store.expired = true
				_, err = g.Revise(ctx, s.Ticket, p)
			case "approved", "validating":
				_, err = g.Decide(ctx, s.Ticket, interrupt.Approve)
				check(t, err, nil)
				store.expired = stage == "approved"
				_, err = g.Execute(ctx, p, interrupt.Owner[order]{
					Validate: func(context.Context, interrupt.Operation, order) error {
						if store.expired {
							t.Fatal("validated expired proposal")
						}
						store.expired = true
						return nil
					},
					Commit: func(context.Context, interrupt.Operation, order) (interrupt.Receipt, error) {
						t.Fatal("commit")
						return interrupt.Receipt{}, nil
					},
					Lookup: func(context.Context, interrupt.Operation) (interrupt.Receipt, error) {
						t.Fatal("lookup")
						return interrupt.Receipt{}, nil
					},
				})
			}
			if stage != "inspect" {
				check(t, err, interrupt.ErrExpired)
			}
			final, err := g.Inspect(ctx)
			check(t, err, nil)
			if final.Status != interrupt.Expired || final.Ticket.Revision != 1 {
				t.Fatal(final)
			}
			_, err = g.Decide(ctx, final.Ticket, interrupt.Approve)
			check(t, err, interrupt.ErrExpired)
		})
	}
}

func TestUncertainReceiptIsNeverRedispatched(t *testing.T) {
	ctx, g, p := fixture()
	store := &timed{Memory: &checkpoint.Memory{}}
	g.Run.Store = store
	s := approve(t, ctx, g, p)
	var committed, returned interrupt.Receipt
	var calls, checks, lookups int
	owner := interrupt.Owner[order]{
		Validate: func(context.Context, interrupt.Operation, order) error { checks++; return nil },
		Commit: func(_ context.Context, op interrupt.Operation, in order) (interrupt.Receipt, error) {
			calls++
			if in != p.Payload || op.Ticket != s.Ticket || op.Action != g.Action || op.ExpiresAt != s.ExpiresAt {
				t.Fatal(op)
			}
			committed = interrupt.Receipt{Operation: op, Ref: "orders/42"}
			return committed, context.DeadlineExceeded
		},
		Lookup: func(_ context.Context, op interrupt.Operation) (interrupt.Receipt, error) {
			lookups++
			if committed.Operation.Key() != op.Key() {
				t.Fatal(op)
			}
			return returned, nil
		},
	}
	_, err := g.Execute(ctx, p, owner)
	check(t, err, checkpoint.ErrUncertain)
	check(t, err, context.DeadlineExceeded)
	store.expired = true
	got, err := g.Inspect(ctx)
	check(t, err, nil)
	if got.Status != interrupt.Dispatching {
		t.Fatal(got)
	}
	_, err = g.Execute(context.Background(), p, owner)
	check(t, err, denied)
	_, err = g.Execute(ctx, p, interrupt.Owner[order]{})
	check(t, err, checkpoint.ErrUncertain)
	_, err = g.Execute(ctx, p, owner)
	check(t, err, checkpoint.ErrUncertain)
	for _, alter := range []func(*interrupt.Receipt){
		func(r *interrupt.Receipt) { r.Operation.Ticket.Revision++ },
		func(r *interrupt.Receipt) { r.Operation.Binding.Fingerprint = "foreign" },
		func(r *interrupt.Receipt) { r.Ref = "unsafe:user text" },
	} {
		returned = committed
		alter(&returned)
		_, err = g.Execute(ctx, p, owner)
		check(t, err, checkpoint.ErrUncertain)
		check(t, err, checkpoint.ErrConflict)
	}
	returned = committed
	got, err = g.Execute(ctx, p, owner)
	check(t, err, nil)
	if got.Status != interrupt.Applied || got.ReceiptRef != committed.Ref {
		t.Fatal(got)
	}
	_, err = g.Execute(ctx, p, owner)
	check(t, err, checkpoint.ErrCompleted)
	if calls != 1 || checks != 1 || lookups != 5 {
		t.Fatal(calls, checks, lookups)
	}
}

func TestAmbiguousMarkerWrite(t *testing.T) {
	ctx, g, p := fixture()
	store := &timed{Memory: &checkpoint.Memory{}}
	g.Run.Store = store
	approve(t, ctx, g, p)
	owner := interrupt.Owner[order]{
		Validate: func(context.Context, interrupt.Operation, order) error { store.lost = true; return nil },
		Commit: func(context.Context, interrupt.Operation, order) (interrupt.Receipt, error) {
			t.Fatal("commit")
			return interrupt.Receipt{}, nil
		},
		Lookup: func(context.Context, interrupt.Operation) (interrupt.Receipt, error) { return interrupt.Receipt{}, nil },
	}
	_, err := g.Execute(ctx, p, owner)
	check(t, err, checkpoint.ErrUncertain)
	check(t, err, context.DeadlineExceeded)
	// A lost save response leaves the old lease unusable until TTL. The SQL
	// restart test exercises reclamation with a second process.
	_, err = g.Inspect(ctx)
	check(t, err, checkpoint.ErrBusy)
}
