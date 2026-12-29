// Package memory stores explicitly confirmed, scoped facts independently
// of conversations, process checkpoints and optional search indexes.
package memory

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
	ErrInvalid  = errors.New("invalid memory request")
	ErrConflict = errors.New("memory revision changed")
	ErrNotFound = errors.New("no available memory")
	ErrExpired  = errors.New("memory deadline passed")
	ErrConsent  = errors.New("memory consent does not match the candidate")
)

const MaxValueBytes = 4096

// Scope is reconstructed by trusted application code. All identifiers are
// required and exact. Boundary can identify a project, topic or account.
// The authenticated caller comes from ctx and may differ from Subject.
type Scope struct {
	Tenant, Agent, Subject, Boundary, Purpose, Thread string
	Temporary                                         bool
}

type Reach uint8

const (
	ThreadOnly Reach = iota
	AcrossThreads
)

// Slot names a single current fact. There is no implicit fallback from a
// thread to a wider scope. Version the key when changing the value schema.
type Slot struct {
	Scope Scope
	Key   string
	Reach Reach
}

// Source is an opaque reference to authoritative evidence, never message text.
type Source struct {
	Ref      string
	Revision int64
}

// Candidate is a host-held suggestion. Expected is zero for a new slot.
// Store the original candidate privately while waiting for a decision.
type Candidate[T any] struct {
	Slot      Slot
	Expected  int64
	Source    Source
	Value     T
	ExpiresAt time.Time
}

// Ref is suitable for an untrusted search hit. It grants no access.
type Ref struct {
	ID       string
	Revision int64
}

// Ticket covers the intended new revision, scope, source, value and expiry.
type Ticket struct {
	Ref    Ref
	Digest string
}

// Consent refers to an explicit decision recorded by the host for this ticket.
type Consent struct {
	Ticket Ticket
	Ref    string
}

type Operation string

const (
	Propose Operation = "propose"
	Confirm Operation = "confirm"
	Recall  Operation = "recall"
	Inspect Operation = "inspect"
	Revoke  Operation = "revoke"
	Forget  Operation = "forget"
)

type Access struct {
	Slot      Slot
	Operation Operation
}

// Evidence is supplied for verification against current owner records.
// ConsentRef is empty only when proposing. Check that the source is still
// available at the same revision and the decision covers this exact ticket.
type Evidence struct {
	Access     Access
	Source     Source
	Ticket     Ticket
	ConsentRef string
	ExpiresAt  time.Time
}

type Fact[T any] struct {
	Ref       Ref
	Source    Source
	Value     T
	ExpiresAt time.Time
}

type Status string

const (
	Confirmed Status = "confirmed"
	Revoked   Status = "revoked"
	Forgotten Status = "forgotten"
	Expired   Status = "expired"
)

// Head is the value-free state used for management and optimistic updates.
type Head struct {
	Ref    Ref
	Status Status
}

// Engine uses application callbacks for identity, evidence and value policy.
// Authorize checks the caller before any storage access. Verify checks the
// source and grant. Validate checks the typed fact against the evidence.
// Callbacks must be safe for concurrent calls and must not mutate values.
// Revocation and deletion only need Store and Authorize, even if the original
// source or consent service is unavailable.
type Engine[T any] struct {
	Store     Store
	Authorize func(context.Context, Access) error
	Verify    func(context.Context, Evidence) error
	Validate  func(context.Context, Evidence, T) error
}

var (
	keyPattern = regexp.MustCompile("^[a-z][a-z0-9_.-]{0,95}$")
	handle     = regexp.MustCompile("^[a-zA-Z0-9_./:-]{1,128}$")
	digest     = regexp.MustCompile("^[0-9a-f]{64}$")
)

func hash(parts ...string) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s Slot) valid() bool {
	if s.Scope.Temporary || s.Reach > AcrossThreads || !keyPattern.MatchString(s.Key) {
		return false
	}
	for _, v := range []string{s.Scope.Tenant, s.Scope.Agent, s.Scope.Subject, s.Scope.Boundary, s.Scope.Purpose, s.Scope.Thread} {
		if v == "" || len(v) > 256 || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
			return false
		}
	}
	return true
}

func (s Slot) id() string {
	p := s.Scope
	thread := p.Thread
	if s.Reach == AcrossThreads {
		thread = ""
	}
	return hash("memory.v1", p.Tenant, p.Agent, p.Subject, p.Boundary, p.Purpose, thread, s.Key)
}

func (s Slot) origin() string { return hash("origin.v1", s.Scope.Thread) }

func (s Source) valid() bool { return handle.MatchString(s.Ref) && s.Revision > 0 }

// ValidSlotID reports whether an adapter received a well-formed slot digest.
func ValidSlotID(id string) bool { return digest.MatchString(id) }

func (r Ref) Valid() bool { return ValidSlotID(r.ID) && r.Revision > 0 }
