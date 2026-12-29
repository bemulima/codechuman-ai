package flow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// MaxFields bounds the cost of checking every subset of missing fields.
const MaxFields = 10

// Collection chooses the next unanswered field from a host-supplied set.
// Field values, policy decisions and writes stay in the application.
type Collection struct {
	program Program
	bits    map[string]uint16
}

func (c Collection) Ref() Ref       { return c.program.Ref() }
func (c Collection) Intent() string { return c.program.Intent() }

// Fields returns a fresh, sorted list of the declared field names. The order
// is stable across registrations. Next chooses the question order.
func (c Collection) Fields() []string { return slices.Sorted(maps.Keys(c.bits)) }

// CompileCollection accepts only guard, collect and end steps. For every
// combination of missing fields it verifies the flow asks for a missing field
// or ends if and only if all required data is present.
func CompileCollection(raw []byte, fields ...string) (Collection, error) {
	if len(fields) == 0 || len(fields) > MaxFields {
		return Collection{}, fmt.Errorf("%w: field count", ErrInvalid)
	}
	bits := make(map[string]uint16, len(fields))
	for i, name := range fields {
		if !idPattern.MatchString(name) || bits[name] != 0 {
			return Collection{}, fmt.Errorf("%w: invalid or repeated field", ErrInvalid)
		}
		bits[name] = 1 << i
	}
	valid := func(s step, _ string) bool {
		switch s.Kind {
		case "guard":
			return bits[s.Action] != 0 && len(s.Next) == 2 && s.Next["true"] != "" && s.Next["false"] != ""
		case "collect":
			return bits[s.Action] != 0 && len(s.Next) == 0
		case "end":
			return s.Action == "" && len(s.Next) == 0
		}
		return false
	}
	p, err := compile(raw, valid, func(prev, kind string) bool { return prev == "guard" || prev == "" && kind == "guard" })
	if err != nil {
		return Collection{}, err
	}
	c := Collection{program: p, bits: bits}
	for mask := range 1 << len(bits) {
		if _, err := c.next(context.Background(), uint16(mask), nil); err != nil {
			return Collection{}, fmt.Errorf("%w: a combination of missing fields has no valid outcome", ErrInvalid)
		}
	}
	return c, nil
}

// Next returns the next field, or "" when the supplied set is empty.
// The host derives missing fields from verified state for each invocation.
func (c Collection) Next(ctx context.Context, missing []string, trace func(Transition)) (string, error) {
	var mask uint16
	for _, field := range missing {
		bit := c.bits[field]
		if bit == 0 || mask&bit != 0 {
			return "", fmt.Errorf("%w: unknown or repeated missing field", ErrInvalid)
		}
		mask |= bit
	}
	return c.next(ctx, mask, trace)
}

func (c Collection) next(ctx context.Context, mask uint16, trace func(Transition)) (string, error) {
	id := c.program.entry
	for range len(c.program.steps) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		s := c.program.steps[id]
		absent := mask&c.bits[s.Action] != 0
		outcome := s.Kind
		switch s.Kind {
		case "guard":
			outcome = strconv.FormatBool(absent)
		case "collect":
			if !absent {
				return "", ErrInvalid
			}
		case "end":
			if mask != 0 {
				return "", ErrInvalid
			}
		default:
			return "", ErrInvalid
		}
		if trace != nil {
			trace(Transition{c.Ref(), s.ID, s.Kind, outcome})
		}
		if s.Kind != "guard" {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return s.Action, nil
		}
		id = s.Next[outcome]
	}
	return "", ErrInvalid
}
