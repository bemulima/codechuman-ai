// Package flowv2 compiles declarative read plans and evaluates typed branches.
// Plans perform no I/O. Applications own authorization and all operations.
package flowv2

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/bemulima/codechuman-ai/flow"
)

var ErrInvalid = errors.New("invalid flow v2")
var name = regexp.MustCompile("^[a-z][a-z0-9_-]{0,63}$")

func invalid(path, reason string) error { return fmt.Errorf("%w: %s: %s", ErrInvalid, path, reason) }

// Ref identifies a compiled document, independently of application bindings.
type Ref struct {
	Code    string
	Version int64
	Digest  string
}

type step struct {
	path, kind, action, alias, next, template string
	rules                                     []rule
	inputs                                    map[string]string
	unavailable, prompt                       string
}

func (s step) targets() []string {
	if s.kind == "response" {
		return nil
	}
	out := []string{s.next}
	if s.unavailable != "" {
		out = append(out, s.unavailable)
	}
	for _, r := range s.rules {
		out = append(out, r.target)
	}
	return out
}

// Plan can be shared across requests. Its contents are immutable.
type Plan struct {
	ref                         Ref
	triggerKind, trigger, entry string
	steps                       map[string]step
	order                       []string
}

func (p Plan) Ref() Ref                    { return p.ref }
func (p Plan) Trigger() (kind, key string) { return p.triggerKind, p.trigger }

// Compile checks the whole graph. Bind separately checks application fields.
func Compile(raw []byte) (Plan, error) {
	d, err := document(raw)
	if err != nil {
		return Plan{}, err
	}
	if !exact(d, "format", "code", "version", "trigger", "entry", "max_steps", "steps") || d["format"] != "flow.v2" {
		return Plan{}, invalid("document", "expected flow.v2 and exact root fields")
	}
	version, _ := d["version"].(int64)
	max, _ := d["max_steps"].(int64)
	steps, _ := d["steps"].(object)
	code, entry := str(d["code"]), str(d["entry"])
	if !name.MatchString(code) || !name.MatchString(entry) || version < 1 || version > 2147483647 {
		return Plan{}, invalid("header", "invalid code, entry or version")
	}
	if max < 1 || max > 64 || len(steps) < 1 || len(steps) > 64 {
		return Plan{}, invalid("steps", "limit outside 1..64")
	}
	tr, _ := d["trigger"].(object)
	if !exact(tr, "intent") && !exact(tr, "button") {
		return Plan{}, invalid("trigger", "expected intent or button")
	}
	p := Plan{entry: entry, steps: make(map[string]step)}
	for k, v := range tr {
		if !flow.ValidIntent(str(v)) {
			return Plan{}, invalid("trigger", "invalid key")
		}
		p.triggerKind, p.trigger = k, str(v)
	}
	ids := make([]string, 0, len(steps))
	for id := range steps {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	aliases := map[string]bool{}
	for i, id := range ids {
		path := fmt.Sprintf("steps[%d]", i)
		if !name.MatchString(id) {
			return Plan{}, invalid(path, "invalid step id")
		}
		o, _ := steps[id].(object)
		s, e := parseStep(o, path)
		if e != nil {
			return Plan{}, e
		}
		if s.kind == "read" {
			if aliases[s.alias] {
				return Plan{}, invalid(path, "duplicate variable")
			}
			aliases[s.alias] = true
		}
		p.steps[id] = s
	}
	if err := p.validate(int(max)); err != nil {
		return Plan{}, err
	}
	canonical, err := json.Marshal(d)
	if err != nil {
		return Plan{}, invalid("document", "canonical encoding")
	}
	p.ref = Ref{code, version, fmt.Sprintf("%x", sha256.Sum256(canonical))}
	return p, nil
}

func parseStep(o object, path string) (step, error) {
	s := step{kind: str(o["kind"]), path: path}
	if s.kind == "read" || s.kind == "response" {
		if raw, ok := o["inputs"]; ok {
			m, ok := raw.(object)
			if !ok || len(m) == 0 || len(m) > 32 {
				return step{}, invalid(path, "invalid inputs")
			}
			s.inputs = make(map[string]string, len(m))
			for key, v := range m {
				a, f, _ := strings.Cut(str(v), ".")
				if !name.MatchString(key) || !name.MatchString(a) || !name.MatchString(f) {
					return step{}, invalid(path, "invalid input reference")
				}
				s.inputs[key] = str(v)
			}
		}
	}
	switch s.kind {
	case "read":
		s.action, s.alias, s.next = str(o["action"]), str(o["save_as"]), str(o["next"])
		keys := []string{"kind", "action", "save_as", "next"}
		if s.inputs != nil {
			keys = append(keys, "inputs")
		}
		if v, ok := o["on_unavailable"]; ok {
			s.unavailable = str(v)
			if !name.MatchString(s.unavailable) || s.unavailable == s.next {
				return step{}, invalid(path, "invalid outage target")
			}
			keys = append(keys, "on_unavailable")
		}
		if !exact(o, keys...) || !flow.ValidIntent(s.action) || !name.MatchString(s.alias) || !name.MatchString(s.next) {
			return step{}, invalid(path, "invalid read")
		}
	case "response":
		s.template = str(o["template"])
		keys := []string{"kind", "template"}
		if s.inputs != nil {
			keys = append(keys, "inputs")
		}
		if v, ok := o["prompt"]; ok {
			s.prompt = str(v)
			if !flow.ValidIntent(s.prompt) {
				return step{}, invalid(path, "invalid prompt")
			}
			keys = append(keys, "prompt")
		}
		if !exact(o, keys...) || !flow.ValidIntent(s.template) {
			return step{}, invalid(path, "invalid response")
		}
	case "condition":
		s.next = str(o["else"])
		branches, _ := o["branches"].([]any)
		if !exact(o, "kind", "branches", "else") || !name.MatchString(s.next) || len(branches) == 0 || len(branches) > 16 {
			return step{}, invalid(path, "invalid branches or else")
		}
		for i, b := range branches {
			at := fmt.Sprintf("%s.branches[%d]", path, i)
			m, _ := b.(object)
			if !exact(m, "if", "then") || !name.MatchString(str(m["then"])) {
				return step{}, invalid(at, "expected if and then")
			}
			x, err := parseExpr(m["if"], at+".if", 0)
			if err != nil {
				return step{}, err
			}
			s.rules = append(s.rules, rule{x, str(m["then"])})
		}
	default:
		return step{}, invalid(path, "unsupported kind")
	}
	return s, nil
}

// Postorder lets us compute the longest path once, even for diamond graphs.
func (p *Plan) validate(limit int) error {
	length := map[string]int{}
	var visit func(string, string) error
	visit = func(id, from string) error {
		s, ok := p.steps[id]
		if !ok {
			return invalid(from, "missing target")
		}
		if n, seen := length[id]; seen {
			if n == 0 {
				return invalid(from, "cycle")
			}
			return nil
		}
		length[id] = 0
		longest := 0
		for _, dest := range s.targets() {
			if err := visit(dest, s.path); err != nil {
				return err
			}
			longest = max(longest, length[dest])
		}
		length[id] = longest + 1
		p.order = append(p.order, id)
		return nil
	}
	if err := visit(p.entry, "entry"); err != nil {
		return err
	}
	if len(length) != len(p.steps) {
		return invalid("steps", "unreachable step")
	}
	if length[p.entry] > limit {
		return invalid("max_steps", "path too long")
	}
	return nil
}
