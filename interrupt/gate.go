package interrupt

import (
	"context"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/subgraph"
)

type Purpose string

const (
	Open    Purpose = "open"
	Inspect Purpose = "inspect"
	Decide  Purpose = "decide"
	Revise  Purpose = "revise"
	Execute Purpose = "execute"
)

// Access is passed to the mandatory host authorization callback before
// looking up the run. Only Decide carries a Decision.
type Access struct {
	Scope    checkpoint.Scope
	Action   string
	Purpose  Purpose
	Decision Decision
}

// Gate represents one logical approval. Use a distinct run ID per operation.
// An optional trusted child pin ties nested work to its original continuation.
type Gate[T any] struct {
	Run       checkpoint.Run
	Action    string
	Child     *subgraph.Pin
	Authorize func(context.Context, Access) error
}

func (g Gate[T]) check(ctx context.Context, purpose Purpose, d Decision) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g.Authorize == nil || !flow.ValidIntent(g.Action) {
		return ErrInvalid
	}
	if _, ok := g.Run.Store.(checkpoint.TimedStore); !ok {
		return checkpoint.ErrInvalid
	}
	if p := g.Child; p != nil && (p.ID != g.Run.Scope.RunID || !digestPattern.MatchString(p.ID) ||
		p.Release != g.Run.Scope.Release || p.Version < 1 || p.Path == "" || p.Step == "" || p.Code == "" ||
		!digestPattern.MatchString(p.ScopeDigest) || !digestPattern.MatchString(p.InputDigest)) {
		return checkpoint.ErrConflict
	}
	return g.Authorize(ctx, Access{Scope: g.Run.Scope, Action: g.Action, Purpose: purpose, Decision: d})
}

type transition func(*checkpoint.Cursor, Snapshot) (Snapshot, error)

func (g Gate[T]) with(ctx context.Context, purpose Purpose, d Decision, fn transition) (Snapshot, error) {
	if err := g.check(ctx, purpose, d); err != nil {
		return Snapshot{}, err
	}
	start := g.Run.Resume
	if purpose == Open {
		start = g.Run.Do
	}
	var result Snapshot
	err := start(ctx, []string{"interrupt.v1", g.Action}, struct{ Child *subgraph.Pin }{g.Child}, func(c *checkpoint.Cursor) error {
		var s Snapshot
		var err error
		if c.State() != (checkpoint.State{}) {
			s, err = decode(c.State())
			if err != nil {
				return err
			}
		} else if purpose != Open {
			return checkpoint.ErrNotFound
		}
		result, err = fn(c, s)
		return err
	})
	if err != nil {
		return Snapshot{}, err
	}
	return result, nil
}

// transitionBefore atomically expires the current proposal if its deadline
// has passed. In particular, waiting for a row lock cannot extend consent.
func transitionBefore(ctx context.Context, c *checkpoint.Cursor, current, next Snapshot) (Snapshot, error) {
	expired := current
	expired.Status = Expired
	if err := c.SaveUntil(ctx, next.encode(), current.ExpiresAt, expired.encode()); err != nil {
		return Snapshot{}, err
	}
	got, err := decode(c.State())
	if err != nil {
		return Snapshot{}, err
	}
	if got.Status == Expired {
		return got, ErrExpired
	}
	if got != next {
		return Snapshot{}, checkpoint.ErrConflict
	}
	return got, nil
}

// Open stores a waiting proposal. Replaying the same opening never resets a
// prior decision or changes its expiry.
func (g Gate[T]) Open(ctx context.Context, p Proposal[T]) (Snapshot, error) {
	projection, err := p.project()
	if err != nil {
		return Snapshot{}, err
	}
	return g.with(ctx, Open, 0, func(c *checkpoint.Cursor, s Snapshot) (Snapshot, error) {
		next, err := projection.bind(c.Binding())
		if err != nil {
			return Snapshot{}, err
		}
		if s.Status != "" {
			if s.Ticket != next.Ticket {
				return Snapshot{}, ErrStale
			}
			if !s.pending() {
				return s, nil
			}
			next = s
		}
		return transitionBefore(ctx, c, next, next)
	})
}

// Inspect rechecks access, observes a terminal result or lazily expires a
// pending proposal. It never advances an external operation.
func (g Gate[T]) Inspect(ctx context.Context) (Snapshot, error) {
	return g.with(ctx, Inspect, 0, func(c *checkpoint.Cursor, s Snapshot) (Snapshot, error) {
		if !s.pending() {
			return s, nil
		}
		got, err := transitionBefore(ctx, c, s, s)
		if err == ErrExpired {
			return got, nil
		}
		return got, err
	})
}

func checkTicket(s Snapshot, t Ticket, expected Status) error {
	if s.Ticket != t {
		return ErrStale
	}
	if s.Status == Expired {
		return ErrExpired
	}
	if s.terminal() {
		return checkpoint.ErrCompleted
	}
	if s.Status != expected {
		return ErrTransition
	}
	return nil
}

// Decide records one choice without invoking the owner. Every submitted
// revision needs its own explicit decision.
func (g Gate[T]) Decide(ctx context.Context, t Ticket, d Decision) (Snapshot, error) {
	return g.with(ctx, Decide, d, func(c *checkpoint.Cursor, s Snapshot) (Snapshot, error) {
		if err := checkTicket(s, t, Waiting); err != nil {
			return Snapshot{}, err
		}
		if s.Allowed&d == 0 {
			return Snapshot{}, ErrDecision
		}
		next := s
		switch d {
		case Approve:
			next.Status = Approved
		case Cancel:
			next.Status = Cancelled
		case RequestRevision:
			next.Status = RevisionRequested
		default:
			return Snapshot{}, ErrDecision
		}
		return transitionBefore(ctx, c, s, next)
	})
}

// Revise replaces a proposal only after a revision request. Previously
// issued tickets cannot authorize the replacement.
func (g Gate[T]) Revise(ctx context.Context, t Ticket, p Proposal[T]) (Snapshot, error) {
	return g.with(ctx, Revise, 0, func(c *checkpoint.Cursor, s Snapshot) (Snapshot, error) {
		if err := checkTicket(s, t, RevisionRequested); err != nil {
			return Snapshot{}, err
		}
		if p.Revision <= t.Revision {
			return Snapshot{}, ErrStale
		}
		next, err := p.snapshot(c.Binding())
		if err != nil {
			return Snapshot{}, err
		}
		if !next.ExpiresAt.Before(s.ExpiresAt) {
			return transitionBefore(ctx, c, s, next)
		}
		// An expired replacement must not invalidate a still-live request.
		if err := c.SaveUntil(ctx, next.encode(), next.ExpiresAt, s.encode()); err != nil {
			return Snapshot{}, err
		}
		if c.State() == next.encode() {
			return next, nil
		}
		if c.State() != s.encode() {
			return Snapshot{}, checkpoint.ErrConflict
		}
		if _, err := transitionBefore(ctx, c, s, s); err != nil {
			return Snapshot{}, err
		}
		return Snapshot{}, ErrInvalid
	})
}
