// Package flow compiles and runs bounded JSON read and collection workflows.
// A program contains no clients, credentials or per-request state.
package flow

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"unicode/utf8"
)

const (
	MaxSteps = 32
	MaxBytes = 16 << 10
)

var (
	ErrInvalid       = errors.New("invalid flow")
	idPattern        = regexp.MustCompile("^[a-z][a-z0-9_-]{0,63}$")
	operationPattern = regexp.MustCompile("^[a-z][a-z0-9_-]*([.][a-z][a-z0-9_-]*)*$")
)

// Ref identifies one immutable definition. Digest covers the normalized JSON.
type Ref struct {
	Code    string
	Version int
	Digest  string
}

type definition struct {
	Code    string `json:"code"`
	Version int    `json:"version"`
	Intent  string `json:"intent"`
	Entry   string `json:"entry"`
	Steps   []step `json:"steps"`
}

type step struct {
	ID     string            `json:"id"`
	Kind   string            `json:"kind"`
	Action string            `json:"action,omitempty"`
	Next   map[string]string `json:"next,omitempty"`
}

// Program is safe to reuse across concurrent calls.
type Program struct {
	ref           Ref
	intent, entry string
	steps         map[string]step
}

func (p Program) Ref() Ref       { return p.ref }
func (p Program) Intent() string { return p.intent }

// ValidIntent reports whether a registered operation name can appear in a flow.
func ValidIntent(name string) bool { return len(name) <= 128 && operationPattern.MatchString(name) }

// Compile validates all paths before any application code runs. Applications
// must separately authorize the selected intent for the current caller.
func Compile(raw []byte) (Program, error) {
	return compile(raw, step.valid, readEdge)
}

func compile(raw []byte, valid func(step, string) bool, edge func(string, string) bool) (Program, error) {
	if len(raw) == 0 || len(raw) > MaxBytes || !utf8.Valid(raw) {
		return Program{}, fmt.Errorf("%w: size or encoding", ErrInvalid)
	}
	var d definition
	if !exactKeys(raw) || json.Unmarshal(raw, &d) != nil {
		return Program{}, fmt.Errorf("%w: malformed JSON or ambiguous field", ErrInvalid)
	}
	if !idPattern.MatchString(d.Code) || !ValidIntent(d.Intent) || d.Version < 1 || d.Version > 2147483647 || len(d.Steps) == 0 || len(d.Steps) > MaxSteps {
		return Program{}, fmt.Errorf("%w: header or step count", ErrInvalid)
	}
	p := Program{intent: d.Intent, entry: d.Entry, steps: make(map[string]step, len(d.Steps))}
	for _, s := range d.Steps {
		if _, exists := p.steps[s.ID]; exists || !idPattern.MatchString(s.ID) || !valid(s, d.Intent) {
			return Program{}, fmt.Errorf("%w: invalid or repeated step %q", ErrInvalid, s.ID)
		}
		p.steps[s.ID] = s
	}
	if err := p.validatePaths(edge); err != nil {
		return Program{}, err
	}
	canonical, err := json.Marshal(d)
	if err != nil {
		return Program{}, err
	}
	sum := sha256.Sum256(canonical)
	p.ref = Ref{Code: d.Code, Version: d.Version, Digest: hex.EncodeToString(sum[:])}
	return p, nil
}

func (s step) valid(intent string) bool {
	switch s.Kind {
	case "read":
		return s.Action == intent && len(s.Next) == 1 && s.Next["ok"] != ""
	case "guard":
		return s.Action == "reply.present" && len(s.Next) == 2 && s.Next["true"] != "" && s.Next["false"] != ""
	case "respond":
		return s.Action == "" && len(s.Next) == 1 && s.Next["ok"] != ""
	case "end", "fail", "cancel":
		return s.Action == "" && len(s.Next) == 0
	}
	return false
}

func readEdge(previous, kind string) bool {
	switch kind {
	case "read":
		return previous == ""
	case "guard", "respond", "fail", "cancel":
		return previous == "read" || previous == "guard"
	case "end":
		return previous == "respond"
	}
	return false
}

// Check every join from each incoming phase. Only the current DFS stack
// participates in cycle detection, so shared terminals are permitted.
func (p Program) validatePaths(edge func(string, string) bool) error {
	type point struct{ id, previous string }
	onPath := map[string]bool{}
	seen := map[point]bool{}
	ended := false
	var check func(point) error
	check = func(at point) error {
		s, ok := p.steps[at.id]
		if !ok || onPath[at.id] {
			return fmt.Errorf("%w: missing step or cycle at %q", ErrInvalid, at.id)
		}
		if seen[at] {
			return nil
		}
		if s.Kind == "end" {
			ended = true
		}
		if !edge(at.previous, s.Kind) {
			return fmt.Errorf("%w: illegal transition to %q", ErrInvalid, at.id)
		}
		onPath[at.id] = true
		for _, next := range s.Next {
			if err := check(point{next, s.Kind}); err != nil {
				return err
			}
		}
		onPath[at.id] = false
		seen[at] = true
		return nil
	}
	if err := check(point{p.entry, ""}); err != nil {
		return err
	}
	if !ended || len(onPath) != len(p.steps) {
		return fmt.Errorf("%w: no successful exit or unreachable step", ErrInvalid)
	}
	return nil
}

// encoding/json accepts repeated keys, case-insensitive field names and null
// scalars. A public configuration must have exactly one interpretation.
func exactKeys(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	var value func(string) bool
	value = func(field string) bool {
		t, err := d.Token()
		if err != nil || t == nil {
			return false
		}
		switch field {
		case "steps":
			if t != json.Delim('[') {
				return false
			}
			for d.More() {
				if !value("step") {
					return false
				}
			}
			end, e := d.Token()
			return e == nil && end == json.Delim(']')
		case "root", "step", "next":
			if t != json.Delim('{') {
				return false
			}
			seen := map[string]bool{}
			for d.More() {
				token, e := d.Token()
				key, ok := token.(string)
				if e != nil || !ok || seen[key] {
					return false
				}
				seen[key] = true
				switch field {
				case "root":
					if key != "code" && key != "version" && key != "intent" && key != "entry" && key != "steps" {
						return false
					}
				case "step":
					if key != "id" && key != "kind" && key != "action" && key != "next" {
						return false
					}
				case "next":
					if key != "ok" && key != "true" && key != "false" {
						return false
					}
				}
				if !value(key) {
					return false
				}
			}
			end, e := d.Token()
			return e == nil && end == json.Delim('}')
		default:
			_, nested := t.(json.Delim)
			return !nested
		}
	}
	if !value("root") {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}
