package flow

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

var ErrStopped = errors.New("flow stopped without a reply")

// Reply includes display text and a machine-readable reason supplied by the host.
type Reply struct{ Body, Reason string }

func (r Reply) present() bool {
	return strings.TrimSpace(r.Body) != "" && strings.TrimSpace(r.Reason) != ""
}

// Transition excludes input, response text and raw errors.
type Transition struct {
	Ref                 Ref
	Step, Kind, Outcome string
}

// Reader is a trusted application callback. Resolve only permitted operations.
type Reader func(context.Context, string) (Reply, error)

// RunRead executes at most one read. A failed or canceled run returns no content.
// Trace is optional and called synchronously on the caller's goroutine.
func (p Program) RunRead(ctx context.Context, read Reader, trace func(Transition)) (Reply, error) {
	if read == nil || len(p.steps) == 0 {
		return Reply{}, ErrInvalid
	}
	var reply Reply
	id := p.entry
	for range len(p.steps) {
		if err := ctx.Err(); err != nil {
			return Reply{}, err
		}
		s := p.steps[id]
		outcome := "ok"
		var err error
		switch s.Kind {
		case "read":
			reply, err = read(ctx, s.Action)
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				outcome = "error"
			}
		case "guard":
			outcome = strconv.FormatBool(reply.present())
		case "respond":
			if !reply.present() {
				err = ErrInvalid
				outcome = "error"
			}
		case "end", "fail", "cancel":
			outcome = s.Kind
			if s.Kind != "end" {
				err = ErrStopped
			}
		}
		if trace != nil {
			trace(Transition{p.ref, s.ID, s.Kind, outcome})
		}
		if err != nil {
			return Reply{}, err
		}
		if s.Kind == "end" {
			if err := ctx.Err(); err != nil {
				return Reply{}, err
			}
			return reply, nil
		}
		id = s.Next[outcome]
	}
	return Reply{}, ErrInvalid
}
