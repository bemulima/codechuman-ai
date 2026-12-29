package interrupt

import (
	"context"
	"errors"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
)

// Operation binds a business effect to a specific approved version. The
// owner must enforce authorization, revision and expiry in its own transaction.
type Operation struct {
	Binding   checkpoint.Binding
	Action    string
	Ticket    Ticket
	ExpiresAt time.Time
}

// Key is stable across worker restarts. Store the complete operation and
// reject a different request under the same key.
func (op Operation) Key() string { return op.Binding.Key + "/approval" }

// Receipt must come from the authoritative owner's committed record.
type Receipt struct {
	Operation Operation
	Ref       string
}

// Owner implements an idempotent business operation. Validate is read-only.
// Commit atomically stores a receipt with its effect. Lookup must never send
// another command. The zero receipt means the outcome remains unknown.
type Owner[T any] struct {
	Validate func(context.Context, Operation, T) error
	Commit   func(context.Context, Operation, T) (Receipt, error)
	Lookup   func(context.Context, Operation) (Receipt, error)
}

// Execute consumes approval. After a lost acknowledgement or a crash with a
// dispatch marker, another call only consults Lookup, even after expiry.
func (g Gate[T]) Execute(ctx context.Context, p Proposal[T], owner Owner[T]) (Snapshot, error) {
	return g.with(ctx, Execute, 0, func(c *checkpoint.Cursor, s Snapshot) (Snapshot, error) {
		candidate, err := p.snapshot(c.Binding())
		if err != nil {
			return Snapshot{}, err
		}
		if candidate.Ticket != s.Ticket || !candidate.ExpiresAt.Equal(s.ExpiresAt) || candidate.Allowed != s.Allowed {
			return Snapshot{}, ErrStale
		}
		op := Operation{Binding: c.Binding(), Action: g.Action, Ticket: s.Ticket, ExpiresAt: s.ExpiresAt}
		var receipt Receipt
		if s.Status == Dispatching {
			if owner.Lookup == nil {
				return Snapshot{}, checkpoint.ErrUncertain
			}
			receipt, err = owner.Lookup(ctx, op)
		} else {
			if err := checkTicket(s, candidate.Ticket, Approved); err != nil {
				return Snapshot{}, err
			}
			if owner.Validate == nil || owner.Commit == nil || owner.Lookup == nil {
				return Snapshot{}, ErrInvalid
			}
			if _, err := transitionBefore(ctx, c, s, s); err != nil {
				return Snapshot{}, err
			}
			if err := owner.Validate(ctx, op, p.Payload); err != nil {
				return Snapshot{}, err
			}
			if err := g.check(ctx, Execute, 0); err != nil {
				return Snapshot{}, err
			}
			// A validator must not be able to replace a map or slice value
			// after the application has checked the approved projection.
			verified, verifyErr := p.snapshot(c.Binding())
			if verifyErr != nil || verified.Ticket != s.Ticket {
				return Snapshot{}, ErrStale
			}
			marker := s
			marker.Status = Dispatching
			if _, err := transitionBefore(ctx, c, s, marker); err != nil {
				if errors.Is(err, ErrExpired) {
					return Snapshot{}, err
				}
				return Snapshot{}, errors.Join(checkpoint.ErrUncertain, err)
			}
			if err := ctx.Err(); err != nil {
				return Snapshot{}, errors.Join(checkpoint.ErrUncertain, err)
			}
			receipt, err = owner.Commit(ctx, op, p.Payload)
		}
		if err != nil {
			return Snapshot{}, errors.Join(checkpoint.ErrUncertain, err)
		}
		if receipt == (Receipt{}) {
			return Snapshot{}, checkpoint.ErrUncertain
		}
		if receipt.Operation != op || !refPattern.MatchString(receipt.Ref) {
			return Snapshot{}, errors.Join(checkpoint.ErrUncertain, checkpoint.ErrConflict)
		}
		s.Status, s.ReceiptRef = Applied, receipt.Ref
		if err := c.Save(ctx, s.encode()); err != nil {
			return Snapshot{}, errors.Join(checkpoint.ErrUncertain, err)
		}
		return s, nil
	})
}
