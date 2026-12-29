// Package checkpoint provides one fenced cursor per authenticated execution.
// The host owns authentication, immutable releases and private result storage.
package checkpoint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalid   = errors.New("invalid checkpoint")
	ErrConflict  = errors.New("checkpoint binding changed")
	ErrBusy      = errors.New("checkpoint already leased")
	ErrLost      = errors.New("checkpoint lease expired or superseded")
	ErrCompleted = errors.New("execution already completed")
	ErrNotFound  = errors.New("execution not found")
	ErrUncertain = errors.New("operation outcome requires reconciliation")
)

// Scope is reconstructed by trusted host code for every attempt. RunID is
// unique within the tenant. Boundary identifies the goal or other ACL scope.
type Scope struct {
	Tenant, RunID, Thread, Actor, Subject, Boundary string
	Release                                         int64
}

// Binding contains only digests. The same tenant/run key cannot be reused
// with another scope, definition or input. Digests do not confer permission.
type Binding struct {
	Key         string
	Fingerprint string
}

// Bind uses deterministic JSON representations. Include every value affecting
// execution in these projections, including revisions of opaque host inputs.
func Bind(s Scope, definition, input any) (Binding, error) {
	if s.Release < 1 || definition == nil || input == nil {
		return Binding{}, ErrInvalid
	}
	for _, v := range []string{s.Tenant, s.RunID, s.Thread, s.Actor, s.Subject, s.Boundary} {
		if v == "" || len(v) > 512 || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
			return Binding{}, ErrInvalid
		}
	}
	key, _ := json.Marshal([]string{"run.v1", s.Tenant, s.RunID})
	data, err := json.Marshal([]any{"checkpoint.v1", s, definition, input})
	if err != nil {
		return Binding{}, ErrInvalid
	}
	return Binding{Key: digest(key), Fingerprint: digest(data)}, nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

var (
	hashPattern = regexp.MustCompile("^[0-9a-f]{64}$")
	stepPattern = regexp.MustCompile("^[a-z][a-z0-9_.-]{0,63}$")
	refPattern  = regexp.MustCompile("^[a-zA-Z0-9_./:-]{0,256}$")
)

func (b Binding) Valid() bool {
	return hashPattern.MatchString(b.Key) && hashPattern.MatchString(b.Fingerprint)
}

// State names the next step. Ref is a bounded opaque handle or a validated
// operation name. Never store raw model output, prompts or user data here.
// The zero value means a newly admitted execution and cannot be saved.
type State struct {
	Step string
	Ref  string
	Done bool
}

func (s State) Valid() bool {
	return stepPattern.MatchString(s.Step) && refPattern.MatchString(s.Ref)
}

// Lease is a trusted compare-and-swap token, never a client credential.
// Every successful acquisition and save advances Revision.
type Lease struct {
	Binding  Binding
	Revision int64
	State    State
}

func (l Lease) Valid() bool {
	return l.Binding.Valid() && l.Revision > 0 && !l.State.Done && (l.State == (State{}) || l.State.Valid())
}

// ValidTTL requires an integral millisecond duration for adapter parity.
func ValidTTL(ttl time.Duration) bool {
	return ttl >= time.Millisecond && ttl <= 24*time.Hour && ttl%time.Millisecond == 0
}

// Store methods must be atomic. Acquire rejects drift before exposing state,
// rejects active leases and returns ErrCompleted for a terminal execution.
// Save and Release must match the binding, revision and unexpired store-side
// lease. Save returns the new token without extending the deadline. A terminal
// save drops ownership and prevents further acquisition. Release keeps state.
type Store interface {
	Acquire(context.Context, Binding, time.Duration) (Lease, error)
	Save(context.Context, Lease, State) (Lease, error)
	Release(context.Context, Lease) error
}

// TimedStore adds conditional transitions for interactive workflows without
// changing the Store contract used by ordinary agents. AcquireExisting never
// inserts a missing run. A terminal row is returned as a read-only snapshot
// with State.Done set and no lease to release.
//
// SaveUntil checks the same fence as Save. Under that lock, use the store's
// clock to choose next strictly before the deadline or expired otherwise.
// Either outcome can be terminal or active. The returned state indicates
// which transition won.
type TimedStore interface {
	Store
	AcquireExisting(context.Context, Binding, time.Duration) (Lease, error)
	SaveUntil(ctx context.Context, l Lease, next State, until time.Time, expired State) (Lease, error)
}

// ValidDeadline requires a positive UTC instant with millisecond precision.
func ValidDeadline(t time.Time) bool {
	return t.UnixMilli() > 0 && t.UTC().Year() <= 9999 && t.Equal(time.UnixMilli(t.UnixMilli()))
}
