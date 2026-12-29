package agent

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
)

// Turn carries one authenticated read. InputRef must identify all relevant
// typed input and its revision. Accept must durably stage the reply in host
// storage using the tenant and run ID as an idempotency key before returning nil.
type Turn[Q any] struct {
	Question string
	Input    Q
	InputRef string
	Accept   func(context.Context, flow.Reply) error
	Trace    func(flow.Transition)
}

// Process resumes an admitted turn. The model's only result in this protocol
// is a validated intent. An unfinished read may run again, always through
// capability authorization. A pending generation or acceptance never retries
// blindly. The host must authenticate every attempt before calling Process.
func (a *Agent[Q]) Process(ctx context.Context, run checkpoint.Run, turn Turn[Q]) error {
	return a.process(ctx, run, turn, nil)
}

func (a *Agent[Q]) process(ctx context.Context, run checkpoint.Run, turn Turn[Q], recovery *Recovery) error {
	if a == nil || a.gateway == nil {
		return ErrConfig
	}
	req := model.Request{System: a.instructions, Input: turn.Question}
	if !req.Valid() {
		return model.ErrInvalid
	}
	if turn.Accept == nil || turn.InputRef == "" || len(turn.InputRef) > 512 || !utf8.ValidString(turn.InputRef) ||
		strings.TrimSpace(turn.InputRef) != turn.InputRef {
		return checkpoint.ErrInvalid
	}
	refs := make(map[string]flow.Ref, len(a.programs))
	for intent, p := range a.programs {
		refs[intent] = p.Ref()
	}
	// Bind every route in the release before asking the gateway. The host
	// must advance its release when changing policies or gateway behavior.
	def := []any{"agent.process.v1", a.name, a.version, a.gatewayName, a.instructions, refs}
	input := []string{turn.Question, turn.InputRef}
	return run.Do(ctx, def, input, func(c *checkpoint.Cursor) error {
		if recovery != nil {
			return a.recoverTurn(ctx, c, turn, req, *recovery)
		}
		state := c.State()
		switch state.Step {
		case "":
			if err := c.Save(ctx, checkpoint.State{Step: "selecting"}); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return errors.Join(checkpoint.ErrUncertain, err)
			}
			intent, err := a.selectRead(ctx, req)
			if err == ErrNoRoute {
				if err := c.Save(ctx, checkpoint.State{Step: "unrouted", Done: true}); err != nil {
					return errors.Join(checkpoint.ErrUncertain, err)
				}
				return ErrNoRoute
			}
			if err != nil {
				return errors.Join(checkpoint.ErrUncertain, err)
			}
			if err := c.Save(ctx, checkpoint.State{Step: "read", Ref: intent}); err != nil {
				return errors.Join(checkpoint.ErrUncertain, err)
			}
		case "read":
			if _, ok := a.programs[state.Ref]; !ok {
				return checkpoint.ErrConflict
			}
		case "selecting", "accepting":
			return checkpoint.ErrUncertain
		default:
			return checkpoint.ErrConflict
		}
		reply, err := a.Run(ctx, c.State().Ref, turn.Input, turn.Trace)
		if err != nil {
			return err
		}
		// Commit the dispatch marker before transferring a reply. A worker
		// that lost its lease during the read cannot call Accept.
		if err := c.Save(ctx, checkpoint.State{Step: "accepting", Ref: c.State().Ref}); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(checkpoint.ErrUncertain, err)
		}
		if err := turn.Accept(ctx, reply); err != nil {
			return errors.Join(checkpoint.ErrUncertain, err)
		}
		if err := c.Save(ctx, checkpoint.State{Step: "accepted", Done: true}); err != nil {
			return errors.Join(checkpoint.ErrUncertain, err)
		}
		return nil
	})
}
