package flowv2

import (
	"context"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/bemulima/codechuman-ai/budget"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

// Input pins each permitted argument to its source operation and field.
// Renaming a variable in a document cannot change this authority.
type Input struct {
	Action, Field string
	Type          Type
}
type Inputs map[string]Input

// Read is a trusted, concurrency-safe, read-only adapter. Use the context
// for authenticated identity. Never accept identity from a document.
type Read struct {
	// Optional permits an explicit on_unavailable edge for this operation.
	Optional  bool
	Inputs    Inputs
	Output    Fields
	Authorize func(context.Context, Values) error
	Execute   func(context.Context, Values) (Values, error)
}

// Config is scoped to one application and locale. Timeouts are cooperative.
// The call cap applies to reads. Generation has a separate per-turn budget.
type Config struct {
	Reads                   map[string]Read
	Assets                  Assets
	Gateway                 model.Gateway
	Timeout, AttemptTimeout time.Duration
	MaxReads                int
}

// Engine is an immutable plan with application bindings.
type Engine struct {
	bound     Bound
	reads     map[string]Read
	responses map[string]response
	limit     int
	timeout   time.Duration
	policy    resilience.Policy
	gateway   model.Gateway
	version   int64
	locale    string
}

// Prepare validates every reachable step, including fallbacks, without I/O.
func (p Plan) Prepare(c Config) (*Engine, error) {
	policy := resilience.Policy{MaxAttempts: 1, Budget: c.Timeout, AttemptTimeout: c.AttemptTimeout}
	if !policy.Valid() || c.MaxReads < 0 || c.MaxReads > 64 || c.Assets.Version < 1 || c.Assets.Locale == "" {
		return nil, invalid("config", "invalid limits or assets")
	}
	e := &Engine{
		reads: map[string]Read{}, responses: map[string]response{},
		limit: c.MaxReads, timeout: c.Timeout, policy: policy,
		gateway: c.Gateway, version: c.Assets.Version, locale: c.Assets.Locale,
	}
	schemas := map[string]Fields{}
	sources := map[string]string{}
	for _, id := range p.order {
		s := p.steps[id]
		if s.kind != "read" {
			continue
		}
		op, ok := c.Reads[s.action]
		if !ok || op.Authorize == nil || op.Execute == nil || (s.unavailable != "" && !op.Optional) {
			return nil, invalid(s.path, "missing authorized read")
		}
		schemas[s.action] = op.Output
		sources[s.alias] = s.action
		e.reads[s.action] = Read{Authorize: op.Authorize, Execute: op.Execute}
	}
	bound, err := p.bind(schemas, func(id string, s step, available map[string]Fields) error {
		var fields Inputs
		switch s.kind {
		case "read":
			fields = c.Reads[s.action].Inputs
		case "response":
			t, ok := c.Assets.Templates[s.template]
			if !ok {
				return invalid(s.path, "unknown template")
			}
			fields = t.Inputs
			r, err := prepareResponse(s, t, c.Assets)
			if err != nil {
				return err
			}
			e.responses[id] = r
		}
		if len(fields) != len(s.inputs) {
			return invalid(s.path, "wrong input set")
		}
		for k, ref := range s.inputs {
			a, f, _ := strings.Cut(ref, ".")
			typ, ok := available[a][f]
			if !ok || fields[k] != (Input{sources[a], f, typ}) {
				return invalid(s.path, "input source or type mismatch")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	e.bound = bound
	return e, nil
}

// ErrMissing means a required argument was absent from a successful read.
var ErrMissing = errors.New("missing flow input")

// Result contains a single plain-text reply. Only deliver on nil error.
// Transitions and counters, never Body, are suitable for operational traces.
type Result struct {
	Body              string
	AssetVersion      int64
	Locale            string
	Reads, ModelCalls int
	Transitions       []Transition
	Outcome           string
}

func (r *Run) project(s step) Values {
	v := Values{}
	for key, ref := range s.inputs {
		a, f, _ := strings.Cut(ref, ".")
		if x, ok := r.vars[a][f]; ok {
			v[key] = x
		}
	}
	return v
}

// Execute starts a fresh turn. Pass a zero budget.Attempt to disable generation.
// The host authenticates the event, selects the plan and owns final delivery.
func (e *Engine) Execute(ctx context.Context, generation budget.Attempt) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	run := e.bound.Start()
	out := Result{AssetVersion: e.version, Locale: e.locale}
	for {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		s := run.bound.plan.steps[run.id]
		var tr Transition
		var err error
		switch s.kind {
		case "read":
			tr, err = e.read(ctx, run, s, &out)
		case "condition":
			tr, err = run.Decide()
		case "response":
			body, err := e.respond(ctx, e.responses[run.id], run.project(s), generation, &out)
			if err != nil {
				return out, err
			}
			if err = ctx.Err(); err != nil {
				return out, err
			}
			out.Body = body
			return out, nil
		default:
			return out, invalid("run", "unbound step")
		}
		if err != nil {
			return out, err
		}
		out.Transitions = append(out.Transitions, tr)
	}
}

func (e *Engine) read(ctx context.Context, r *Run, s step, out *Result) (Transition, error) {
	if out.Reads >= e.limit {
		return Transition{}, budget.ErrLimit
	}
	args := r.project(s)
	if len(args) != len(s.inputs) {
		return Transition{}, ErrMissing
	}
	op := e.reads[s.action]
	var values Values
	called := false
	err := e.policy.Attempt(ctx, func(call context.Context) error {
		if err := op.Authorize(call, maps.Clone(args)); err != nil {
			return err
		}
		if err := call.Err(); err != nil {
			return err
		}
		called = true
		out.Reads++
		var err error
		values, err = op.Execute(call, args)
		return err
	})
	if ctx.Err() != nil {
		return Transition{}, ctx.Err()
	}
	if err != nil {
		if called && s.unavailable != "" && resilience.SingleCause(err, capability.ErrUnavailable) {
			return r.move(s.unavailable, 0), nil
		}
		return Transition{}, err
	}
	return r.Supply(values)
}
