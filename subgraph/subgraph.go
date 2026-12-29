// Package subgraph binds typed child calls to a parent execution.
// The host owns authentication, persistence, approval and side-effect receipts.
package subgraph

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

const MaxDepth = 4

var (
	ErrInvalid  = errors.New("invalid subgraph call")
	ErrConflict = errors.New("subgraph binding conflict")
	name        = regexp.MustCompile("^[a-z][a-z0-9_.-]{0,63}$")
)

// Parent comes from the authenticated application. Scope is an opaque,
// versioned application boundary, such as a project and its revision.
type Parent struct {
	ID, Code, Tenant, Actor, Subject, Scope string
	Release                                 int64
}

// Pin can be stored in a trusted host checkpoint. Path lists ancestor names
// from root to immediate parent. No source data or input values are stored.
type Pin struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Step        string `json:"step"`
	Code        string `json:"code"`
	Version     int    `json:"version"`
	Release     int64  `json:"release"`
	ScopeDigest string `json:"scope_digest"`
	InputDigest string `json:"input_digest"`
}

// Contract is selected by application code. Bump Version when changing the
// input schema or the handler's semantics. Inputs must have stable JSON encodings.
type Contract[I, O any] struct {
	Code    string
	Version int
	Run     func(context.Context, Invocation, I) (O, error)
}

// Invocation identifies the active child and supplies the parent for nested calls.
type Invocation struct {
	Pin    Pin
	parent Parent
}

func (i Invocation) AsParent() Parent {
	p := i.parent
	p.ID, p.Code = i.Pin.ID, i.Pin.Code
	return p
}

type frameKey struct{}

func digest(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func validParent(p Parent) bool {
	if p.ID == "" || p.Tenant == "" || p.Actor == "" || p.Subject == "" || !name.MatchString(p.Code) || p.Release < 0 {
		return false
	}
	for _, v := range []string{p.ID, p.Tenant, p.Actor, p.Subject, p.Scope} {
		if len(v) > 512 || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
			return false
		}
	}
	return true
}

func bind[I, O any](ctx context.Context, p Parent, step string, c Contract[I, O], input I, expected *Pin) (Invocation, error) {
	if err := ctx.Err(); err != nil {
		return Invocation{}, err
	}
	if !validParent(p) || !name.MatchString(step) || !name.MatchString(c.Code) || c.Version < 1 || c.Run == nil {
		return Invocation{}, ErrInvalid
	}
	path := p.Code
	if current, ok := ctx.Value(frameKey{}).(Invocation); ok {
		if p != current.AsParent() {
			return Invocation{}, ErrConflict
		}
		path = current.Pin.Path + "/" + p.Code
	} else if expected != nil {
		// A restarted caller has no in-memory stack. Only a host-owned pin can
		// supply the ancestry. The authenticated parent and inputs are still required.
		path = expected.Path
	}
	if len(path) > MaxDepth*65 {
		return Invocation{}, ErrConflict
	}
	parents := strings.Split(path, "/")
	if len(parents) > MaxDepth || parents[len(parents)-1] != p.Code {
		return Invocation{}, ErrConflict
	}
	seen := map[string]bool{c.Code: true}
	for _, n := range parents {
		if !name.MatchString(n) || seen[n] {
			return Invocation{}, ErrConflict
		}
		seen[n] = true
	}
	inputDigest, err := digest(input)
	if err != nil {
		return Invocation{}, err
	}
	// A logical step keeps its ID across retries. Changed versions, input or
	// scope must conflict with the stored pin rather than mint another ID.
	id, _ := digest([]string{"child.v1", p.Tenant, p.Actor, p.Subject, p.ID, p.Code, step})
	scope, _ := digest([]string{"scope.v1", id, path, p.Scope})
	pin := Pin{ID: id, Path: path, Step: step, Code: c.Code, Version: c.Version, Release: p.Release, ScopeDigest: scope, InputDigest: inputDigest}
	if expected != nil && *expected != pin {
		return Invocation{}, ErrConflict
	}
	return Invocation{Pin: pin, parent: p}, nil
}

// Prepare records the expected identity without dispatching the child.
func Prepare[I, O any](ctx context.Context, p Parent, step string, c Contract[I, O], input I) (Pin, error) {
	inv, err := bind(ctx, p, step, c, input, nil)
	return inv.Pin, err
}

// Call invokes a child synchronously. Pass the supplied context to descendants.
func Call[I, O any](ctx context.Context, p Parent, step string, c Contract[I, O], input I) (O, error) {
	return invoke(ctx, p, step, c, input, nil)
}

// Resume verifies a trusted checkpoint before calling the current handler.
// It does not consume the pin. The host must authorize the action again and
// serialize concurrent resumes before performing any external write.
func Resume[I, O any](ctx context.Context, p Parent, step string, c Contract[I, O], input I, pin Pin) (O, error) {
	return invoke(ctx, p, step, c, input, &pin)
}

func invoke[I, O any](ctx context.Context, p Parent, step string, c Contract[I, O], input I, pin *Pin) (O, error) {
	var zero O
	inv, err := bind(ctx, p, step, c, input, pin)
	if err != nil {
		return zero, err
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	result, err := c.Run(context.WithValue(ctx, frameKey{}, inv), inv, input)
	if err != nil {
		return zero, err
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	return result, nil
}
