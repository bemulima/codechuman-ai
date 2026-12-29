// Package capability binds read flows to application-owned operations.
// Only the selected operation can inspect its declared sources.
package capability

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/bemulima/codechuman-ai/flow"
)

var (
	ErrRegistration = errors.New("invalid capability registration")
	ErrUnknown      = errors.New("unregistered capability")
	ErrUnavailable  = errors.New("source unavailable")
)

// Source checks availability for one request. Prefer a local signal or a
// request-scoped read over a separate health-check call. Return ErrUnavailable
// only for an outage. Access and validation errors must remain distinct.
type Source[Q any] struct {
	Name  string
	Check func(context.Context, Q) error
}

// Availability is scoped to one call. Unknown sources are unavailable.
type Availability struct{ ready map[string]bool }

func (a Availability) Has(name string) bool { return a.ready[name] }

// Read describes a single read-only operation. Authorize must verify the
// caller's access to the request before any source checks. The host owns the
// final data checks, deadlines and fallback presentation.
type Read[Q any] struct {
	Name               string
	Authorize          func(context.Context, Q) error
	Required, Optional []Source[Q]
	Execute            func(context.Context, Q, Availability) (flow.Reply, error)
}

// Registry is immutable. Callbacks must be safe for concurrent calls.
type Registry[Q any] struct{ reads map[string]Read[Q] }

// Has checks registration only. It never consults a source or grants access.
func (r *Registry[Q]) Has(intent string) bool {
	if r == nil {
		return false
	}
	_, ok := r.reads[intent]
	return ok
}

// New takes a snapshot of the registrations. Duplicate names are rejected.
func New[Q any](reads ...Read[Q]) (*Registry[Q], error) {
	r := &Registry[Q]{reads: make(map[string]Read[Q], len(reads))}
	for _, op := range reads {
		if _, dup := r.reads[op.Name]; dup || !flow.ValidIntent(op.Name) || op.Authorize == nil || op.Execute == nil {
			return nil, fmt.Errorf("%w: %q", ErrRegistration, op.Name)
		}
		seen := map[string]bool{}
		for _, group := range [][]Source[Q]{op.Required, op.Optional} {
			for _, src := range group {
				if !flow.ValidIntent(src.Name) || seen[src.Name] || src.Check == nil {
					return nil, fmt.Errorf("%w: source %q on %q", ErrRegistration, src.Name, op.Name)
				}
				seen[src.Name] = true
			}
		}
		op.Required = slices.Clone(op.Required)
		op.Optional = slices.Clone(op.Optional)
		r.reads[op.Name] = op
	}
	return r, nil
}

// Run executes one validated flow. Only an explicit optional outage can
// degrade. A canceled request or a denial always aborts execution.
func (r *Registry[Q]) Run(ctx context.Context, p flow.Program, input Q, trace func(flow.Transition)) (flow.Reply, error) {
	return p.RunRead(ctx, func(ctx context.Context, name string) (flow.Reply, error) {
		op, known := r.reads[name]
		if !known {
			return flow.Reply{}, ErrUnknown
		}
		if err := op.Authorize(ctx, input); err != nil {
			return flow.Reply{}, err
		}
		available := Availability{ready: make(map[string]bool)}
		check := func(sources []Source[Q], optional bool) error {
			for _, src := range sources {
				if err := ctx.Err(); err != nil {
					return err
				}
				err := src.Check(ctx, input)
				if err == nil {
					available.ready[src.Name] = true
					continue
				}
				if optional && outageOnly(err) {
					continue
				}
				return fmt.Errorf("source %s: %w", src.Name, err)
			}
			return nil
		}
		if err := check(op.Required, false); err != nil {
			return flow.Reply{}, err
		}
		if err := check(op.Optional, true); err != nil {
			return flow.Reply{}, err
		}
		if err := ctx.Err(); err != nil {
			return flow.Reply{}, err
		}
		return op.Execute(ctx, input, available)
	}, trace)
}

// errors.Is on a joined error can hide a simultaneous denial. A fallback
// requires a single cause, optionally wrapped with context.
func outageOnly(err error) bool {
	for err != nil {
		if err == ErrUnavailable {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}
