package conversation

import (
	"context"
	"math"
	"slices"
	"strconv"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
)

// Access is supplied before any checkpoint lookup. EventID is empty for
// Start and Resume. Authorize must authenticate the caller and check scope.
type Access struct {
	Scope   checkpoint.Scope
	Kind    Kind
	EventID string
}

type Authorize func(context.Context, Access) error

// Turn targets the exact prompt the user saw. ID identifies one immutable
// inbound event. Fields names the explicit facts in an answer or correction.
type Turn struct {
	ID     string
	Ticket Ticket
	Kind   Kind
	Fields []string
}

// Edit refers to the original event, the current private draft and the
// requested fields. Key is stable across retries of this edit.
type Edit struct {
	Access Access
	Before Snapshot
	Fields []string
	Key    string
}

// Session coordinates one task, independent of other work in the thread.
// Stage validates the event and prepares a fresh immutable candidate. It
// must be idempotent and must not publish the candidate or apply an effect.
// Only the saved checkpoint determines which candidate is current.
type Session struct {
	Run       checkpoint.Run
	Questions flow.Collection
	Authorize Authorize
	Stage     func(context.Context, Edit) (Draft, error)
}

func (s Session) with(ctx context.Context, kind Kind, event string, fn func(*checkpoint.Cursor, state, []string) (Snapshot, error)) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	names := s.Questions.Fields()
	if len(names) == 0 || s.Authorize == nil {
		return Snapshot{}, ErrInvalid
	}
	if _, ok := s.Run.Store.(checkpoint.TimedStore); !ok {
		return Snapshot{}, checkpoint.ErrInvalid
	}
	if err := s.Authorize(ctx, Access{Scope: s.Run.Scope, Kind: kind, EventID: event}); err != nil {
		return Snapshot{}, err
	}
	run := s.Run.Resume
	if kind == Start {
		run = s.Run.Do
	}
	var result Snapshot
	err := run(ctx, []any{"conversation.v1", s.Questions.Ref()}, names, func(c *checkpoint.Cursor) error {
		var st state
		var err error
		if c.State() != (checkpoint.State{}) {
			st, err = decode(c.State(), len(names))
			if err != nil {
				return err
			}
		} else if kind != Start {
			return checkpoint.ErrNotFound
		}
		result, err = fn(c, st, names)
		return err
	})
	if err != nil {
		return Snapshot{}, err
	}
	return result, nil
}

func (s Session) save(ctx context.Context, c *checkpoint.Cursor, st state, names []string) (Snapshot, error) {
	result, err := st.snapshot(ctx, c.Binding(), s.Questions, names)
	if err != nil {
		return Snapshot{}, err
	}
	if err := c.Save(ctx, st.encode()); err != nil {
		return Snapshot{}, err
	}
	return result, nil
}

// Start admits one draft. Replaying the same opening preserves its ticket.
// Use Resume to inspect a task that has already progressed.
func (s Session) Start(ctx context.Context, d Draft) (Snapshot, error) {
	initial := state{revision: 1}
	if err := initial.setDraft(s.Questions.Fields(), d); err != nil {
		return Snapshot{}, err
	}
	return s.with(ctx, Start, "", func(c *checkpoint.Cursor, current state, names []string) (Snapshot, error) {
		if current.revision != 0 {
			if current != initial {
				return Snapshot{}, ErrStale
			}
			return current.snapshot(ctx, c.Binding(), s.Questions, names)
		}
		return s.save(ctx, c, initial, names)
	})
}

// Resume reopens the existing task with the original scope and collection.
// No answer is inferred and no draft is loaded or changed by the SDK.
func (s Session) Resume(ctx context.Context) (Snapshot, error) {
	return s.with(ctx, Resume, "", func(c *checkpoint.Cursor, st state, names []string) (Snapshot, error) {
		return st.snapshot(ctx, c.Binding(), s.Questions, names)
	})
}

func (t Turn) validate(names []string) (uint16, error) {
	if !validID(t.ID) || t.Ticket.Revision < 1 || !digest.MatchString(t.Ticket.Digest) {
		return 0, ErrInvalid
	}
	switch t.Kind {
	case Answer, Correct:
		if len(t.Fields) == 0 {
			return 0, ErrInvalid
		}
		return mask(names, t.Fields)
	case Explain, Clarify, Repeat, Seal, Cancel:
		if len(t.Fields) != 0 {
			return 0, ErrInvalid
		}
		return 0, nil
	default:
		return 0, ErrInvalid
	}
}

// Respond accepts one authenticated turn. Only answers and corrections can
// stage a draft. An exact replay of the most recent event returns ErrDuplicate.
// Earlier prompts are stale. Never retarget a delayed event to a fresh ticket.
func (s Session) Respond(ctx context.Context, t Turn) (Snapshot, error) {
	fields, err := t.validate(s.Questions.Fields())
	if err != nil {
		return Snapshot{}, err
	}
	t.Fields = slices.Clone(t.Fields)
	slices.Sort(t.Fields)
	return s.with(ctx, t.Kind, t.ID, func(c *checkpoint.Cursor, st state, names []string) (Snapshot, error) {
		id := hash("event.v1", t.ID)
		key := hash("turn.v1", id, t.Ticket.Digest, strconv.FormatInt(t.Ticket.Revision, 10), string(t.Kind), strconv.Itoa(int(fields)))
		if id == st.lastID {
			if key == st.lastTurn {
				return Snapshot{}, ErrDuplicate
			}
			return Snapshot{}, checkpoint.ErrConflict
		}
		if c.State().Done {
			return Snapshot{}, checkpoint.ErrCompleted
		}
		before, err := st.snapshot(ctx, c.Binding(), s.Questions, names)
		if err != nil {
			return Snapshot{}, err
		}
		if before.Ticket != t.Ticket {
			return Snapshot{}, ErrStale
		}
		if st.revision == math.MaxInt64 {
			return Snapshot{}, checkpoint.ErrConflict
		}
		switch t.Kind {
		case Answer, Correct:
			if err := s.edit(ctx, &st, before, names, t, fields, key); err != nil {
				return Snapshot{}, err
			}
		case Clarify, Explain:
			if st.missing == 0 {
				return Snapshot{}, ErrTransition
			}
			switch {
			case t.Kind == Explain:
				st.prompt = ExplainField
			case st.prompt == Rephrase || st.prompt == OfferHelp:
				st.prompt = OfferHelp
			default:
				st.prompt = Rephrase
			}
		case Repeat:
		// Reissue the previous guidance, including an explanation or offer of help.
		case Seal:
			if st.prompt != Review {
				return Snapshot{}, ErrTransition
			}
			st.prompt = Sealed
		case Cancel:
			st.prompt = Cancelled
		}
		st.revision++
		st.lastID, st.lastTurn = id, key
		return s.save(ctx, c, st, names)
	})
}

// edit accepts several verified facts in any order. Keep pending questions
// outside this edit. Corrections can reopen dependent fields.
func (s Session) edit(ctx context.Context, st *state, before Snapshot, names []string, t Turn, fields uint16, key string) error {
	if s.Stage == nil {
		return ErrInvalid
	}
	if (t.Kind == Answer && fields&st.missing != fields) || (t.Kind == Correct && fields&st.missing != 0) {
		return ErrTransition
	}
	a := Access{Scope: s.Run.Scope, Kind: t.Kind, EventID: t.ID}
	draft, err := s.Stage(ctx, Edit{Access: a, Before: before, Fields: t.Fields, Key: key})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.Authorize(ctx, a); err != nil {
		return err
	}
	pending := st.missing &^ fields
	if err := st.setDraft(names, draft); err != nil {
		return err
	}
	if st.missing&fields != 0 || st.missing&pending != pending {
		return ErrInvalid
	}
	return nil
}
