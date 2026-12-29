package agent

import (
	"context"
	"errors"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

// attempt saves the next counter and any dispatch marker before handing
// control to application code. A failed save prevents the call.
func (r Recovery) attempt(ctx context.Context, c *checkpoint.Cursor, s *progress, stage string, n *int, call func(context.Context) error) error {
	if err := r.Policy.Wait(ctx, *n); err != nil {
		return err
	}
	*n = *n + 1
	if err := c.Save(ctx, s.encode(r.Policy)); err != nil {
		return err
	}
	if r.Trace != nil {
		r.Trace(Attempt{Stage: stage, Number: *n})
	}
	return r.Policy.Attempt(ctx, call)
}

func (s progress) operation(c *checkpoint.Cursor) Operation {
	n := s.model
	if s.stage == "accepting" {
		n = s.accept
	}
	return Operation{Binding: c.Binding(), Stage: s.stage, Attempt: n, Intent: s.intent, ReplyDigest: s.replyDigest}
}

func (s progress) dispatch(ctx context.Context, c *checkpoint.Cursor) context.Context {
	return context.WithValue(ctx, operationKey{}, s.operation(c))
}

func terminal(ctx context.Context, c *checkpoint.Cursor, step string, cause error) error {
	if err := c.Save(ctx, checkpoint.State{Step: step, Done: true}); err != nil {
		return errors.Join(checkpoint.ErrUncertain, cause, err)
	}
	return cause
}

func (a *Agent[Q]) recoverTurn(ctx context.Context, c *checkpoint.Cursor, t Turn[Q], req model.Request, r Recovery) error {
	s, err := loadProgress(c.State(), r.Policy)
	if err != nil {
		return err
	}
	if s.intent != "" {
		if _, ok := a.programs[s.intent]; !ok {
			return checkpoint.ErrConflict
		}
	}
	var cause error
	for {
		switch s.stage {
		case "generate":
			s.stage, s.lookups, s.retry = "selecting", 0, false
			var intent string
			dispatched := false
			err := r.attempt(ctx, c, &s, "selecting", &s.model, func(call context.Context) error {
				dispatched = true
				var err error
				intent, err = a.selectRead(s.dispatch(call, c), req)
				return err
			})
			if !dispatched {
				return err
			}
			switch {
			case err == nil:
				s.stage, s.intent = "read", intent
				if err := c.Save(ctx, s.encode(r.Policy)); err != nil {
					return errors.Join(checkpoint.ErrUncertain, err)
				}
				continue
			case err == ErrNoRoute:
				return terminal(ctx, c, "unrouted", err)
			case resilience.SingleCause(err, model.ErrRejected, model.ErrInvalid, model.ErrResponse):
				return terminal(ctx, c, "failed", err)
			}
			cause = err
			s.retry = resilience.SingleCause(err, model.ErrUnavailable) || resilience.Retryable(err)

		case "read":
			var reply flow.Reply
			called := false
			err := r.attempt(ctx, c, &s, "read", &s.read, func(call context.Context) error {
				called = true
				var err error
				reply, err = a.Run(call, s.intent, t.Input, t.Trace)
				return err
			})
			if err != nil {
				if !called || ctx.Err() != nil || !resilience.Retryable(err) {
					return err
				}
				if s.read >= r.Policy.MaxAttempts {
					return errors.Join(resilience.ErrExhausted, err)
				}
				continue
			}
			digest := replyDigest(reply)
			if s.replyDigest != "" && s.replyDigest != digest {
				return checkpoint.ErrConflict
			}
			s.stage, s.replyDigest, s.lookups, s.retry = "accepting", digest, 0, false
			dispatched := false
			err = r.attempt(ctx, c, &s, "accepting", &s.accept, func(call context.Context) error {
				dispatched = true
				return t.Accept(s.dispatch(call, c), reply)
			})
			if !dispatched {
				return err
			}
			if err == nil {
				return terminal(ctx, c, "accepted", nil)
			}
			cause = err
			s.retry = resilience.Retryable(err)

		case "selecting", "accepting":
			receipt, err := r.lookup(ctx, c, &s)
			if err != nil {
				if err == checkpoint.ErrUncertain {
					return errors.Join(checkpoint.ErrUncertain, cause)
				}
				return errors.Join(checkpoint.ErrUncertain, cause, err)
			}
			if receipt.Outcome == NotApplied {
				if !s.retry {
					return terminal(ctx, c, "failed", errors.Join(cause, ErrNotApplied))
				}
				if s.operation(c).Attempt >= r.Policy.MaxAttempts {
					return terminal(ctx, c, "exhausted", errors.Join(cause, resilience.ErrExhausted))
				}
				if s.stage == "selecting" {
					s.stage = "generate"
					continue
				}
				// Re-authorize and compare a fresh read against the exact
				// payload of the original acceptance before sending it again.
			} else if s.stage == "accepting" {
				return terminal(ctx, c, "accepted", nil)
			} else {
				if _, ok := a.programs[receipt.Intent]; !ok {
					return errors.Join(checkpoint.ErrUncertain, checkpoint.ErrConflict)
				}
				s.intent = receipt.Intent
			}
			s.stage, s.lookups, s.retry = "read", 0, false
			if err := c.Save(ctx, s.encode(r.Policy)); err != nil {
				return errors.Join(checkpoint.ErrUncertain, err)
			}
			cause = nil
		default:
			return checkpoint.ErrConflict
		}
	}
}

func (r Recovery) lookup(ctx context.Context, c *checkpoint.Cursor, s *progress) (Receipt, error) {
	op := s.operation(c)
	for {
		var got Receipt
		called := false
		err := r.attempt(ctx, c, s, "receipt", &s.lookups, func(call context.Context) error {
			called = true
			var err error
			got, err = r.Lookup(call, op)
			return err
		})
		if err != nil {
			if called && ctx.Err() == nil && resilience.Retryable(err) && s.lookups < r.Policy.MaxAttempts {
				continue
			}
			return Receipt{}, err
		}
		if got.Outcome == Unknown {
			return Receipt{}, checkpoint.ErrUncertain
		}
		if got.Operation != op || (got.Outcome != Applied && got.Outcome != NotApplied) ||
			(got.Intent != "" && (op.Stage != "selecting" || got.Outcome != Applied)) {
			return Receipt{}, checkpoint.ErrConflict
		}
		return got, nil
	}
}
