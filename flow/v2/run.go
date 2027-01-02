package flowv2

import (
	"maps"
	"slices"
)

// Fields lists the allowed scalar fields of one read. Missing values are
// permitted in its successful result. Never submit failed reads as empty.
type Fields map[string]Type
type Values map[string]any

// Bound is safe to share. Bindings describe data, never grant access.
type Bound struct {
	plan    Plan
	schemas map[string]Fields
}

// Bind intersects definitely assigned variables at every join. No callbacks
// are invoked. The application supplies only approved read schemas.
func (p Plan) Bind(registry map[string]Fields) (Bound, error) {
	return p.bind(registry, func(_ string, s step, _ map[string]Fields) error {
		if s.inputs != nil || s.unavailable != "" || s.prompt != "" {
			return invalid(s.path, "requires executable bindings")
		}
		return nil
	})
}

func (p Plan) bind(registry map[string]Fields, check func(string, step, map[string]Fields) error) (Bound, error) {
	if len(p.order) == 0 {
		return Bound{}, invalid("plan", "empty")
	}
	b := Bound{p, map[string]Fields{}}
	incoming := map[string]map[string]Fields{p.entry: {}}
	for _, id := range slices.Backward(p.order) {
		s := p.steps[id]
		available := incoming[id]
		if err := check(id, s, available); err != nil {
			return Bound{}, err
		}
		if s.kind == "read" {
			fields, ok := registry[s.action]
			if !ok {
				return Bound{}, invalid(s.path, "unregistered read")
			}
			for k, t := range fields {
				if !name.MatchString(k) || (t != String && t != Int && t != Bool) {
					return Bound{}, invalid(s.path, "invalid field schema")
				}
			}
			b.schemas[id] = maps.Clone(fields)
			available[s.alias] = b.schemas[id]
		}
		for _, r := range s.rules {
			if e := r.test.check(available); e != nil {
				return Bound{}, e
			}
		}
		for _, dest := range s.targets() {
			sent := available
			if dest == s.unavailable {
				sent = maps.Clone(available)
				delete(sent, s.alias)
			}
			other, seen := incoming[dest]
			if !seen {
				incoming[dest] = maps.Clone(sent)
				continue
			}
			for k := range other {
				if _, ok := sent[k]; !ok {
					delete(other, k)
				}
			}
		}
	}
	return b, nil
}

// Run belongs to one turn. Never share a Run across callers.
type Run struct {
	bound Bound
	id    string
	vars  map[string]Values
}

func (b Bound) Start() *Run { return &Run{b, b.plan.entry, map[string]Values{}} }

// Step exposes only declared metadata. A response is terminal.
type Step struct{ ID, Kind, Action, Template string }

func (r *Run) Current() Step {
	s := r.bound.plan.steps[r.id]
	return Step{r.id, s.kind, s.action, s.template}
}

// Transition records branch position (one-based, zero for else or read).
type Transition struct {
	From, To string
	Branch   int
}

// Supply accepts one authorized successful read. The caller must stop on
// denial or error. Inputs are validated and copied before advancing.
func (r *Run) Supply(values Values) (Transition, error) {
	s := r.bound.plan.steps[r.id]
	if s.kind != "read" {
		return Transition{}, invalid("run", "expected read")
	}
	fields := r.bound.schemas[r.id]
	for k, v := range values {
		t, ok := fields[k]
		if !ok || typeOf(v) != t {
			return Transition{}, invalid(s.path, "invalid read result")
		}
	}
	r.vars[s.alias] = maps.Clone(values)
	return r.move(s.next, 0), nil
}

// Decide takes the first matching branch or the required else edge.
func (r *Run) Decide() (Transition, error) {
	s := r.bound.plan.steps[r.id]
	if s.kind != "condition" {
		return Transition{}, invalid("run", "expected condition")
	}
	for i, branch := range s.rules {
		if branch.test.eval(r.vars) == yes {
			return r.move(branch.target, i+1), nil
		}
	}
	return r.move(s.next, 0), nil
}

func (r *Run) move(next string, index int) Transition {
	t := Transition{r.id, next, index}
	r.id = next
	return t
}
