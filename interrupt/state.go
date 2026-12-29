// Package interrupt keeps a versioned decision on a checkpoint. The host
// stores the actual proposal and owns authorization and external effects.
package interrupt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
)

var (
	ErrInvalid    = errors.New("invalid interrupt")
	ErrStale      = errors.New("proposal changed")
	ErrDecision   = errors.New("decision not allowed")
	ErrExpired    = errors.New("proposal expired")
	ErrTransition = errors.New("invalid interrupt transition")
)

type Status string

const (
	Waiting           Status = "waiting"
	Approved          Status = "approved"
	RevisionRequested Status = "revision_requested"
	Cancelled         Status = "cancelled"
	Expired           Status = "expired"
	Dispatching       Status = "dispatching"
	Applied           Status = "applied"
)

// Decision values may be combined in Allowed. Decide requires exactly one.
type Decision uint8

const (
	Approve Decision = 1 << iota
	RequestRevision
	Cancel
	all = Approve | RequestRevision | Cancel
)

// Proposal is a complete, deterministic JSON projection of the action.
// Include every owner revision and consent-relevant field. Do not mutate it.
type Proposal[T any] struct {
	Revision  int64
	Payload   T
	ExpiresAt time.Time
	Allowed   Decision
}

// Ticket identifies a particular proposal in one execution. It does not
// authorize the caller. Echo both fields on every decision or replacement.
type Ticket struct {
	Revision int64
	Digest   string
}

// Snapshot contains control metadata. Resolve the matching private proposal
// in the host only after authorization.
type Snapshot struct {
	Ticket     Ticket
	Status     Status
	ExpiresAt  time.Time
	Allowed    Decision
	ReceiptRef string
}

func (s Snapshot) terminal() bool {
	return s.Status == Applied || s.Status == Cancelled || s.Status == Expired
}

func (s Snapshot) pending() bool {
	return s.Status == Waiting || s.Status == RevisionRequested || s.Status == Approved
}

func (s Snapshot) encode() checkpoint.State {
	return checkpoint.State{Step: "int1." + string(s.Status), Done: s.terminal(),
		Ref: fmt.Sprintf("%d:%s:%d:%d:%s", s.Ticket.Revision, s.Ticket.Digest, s.ExpiresAt.UnixMilli(), s.Allowed, s.ReceiptRef)}
}

var (
	digestPattern = regexp.MustCompile("^[0-9a-f]{64}$")
	refPattern    = regexp.MustCompile("^[A-Za-z0-9_./-]{1,96}$")
)

func decode(state checkpoint.State) (Snapshot, error) {
	fields := strings.Split(state.Ref, ":")
	if len(fields) != 5 {
		return Snapshot{}, checkpoint.ErrConflict
	}
	version, e1 := strconv.ParseInt(fields[0], 10, 64)
	deadline, e2 := strconv.ParseInt(fields[2], 10, 64)
	choices, e3 := strconv.ParseUint(fields[3], 10, 8)
	s := Snapshot{Ticket: Ticket{version, fields[1]}, Status: Status(strings.TrimPrefix(state.Step, "int1.")),
		ExpiresAt: time.UnixMilli(deadline).UTC(), Allowed: Decision(choices), ReceiptRef: fields[4]}
	if e1 != nil || e2 != nil || e3 != nil || !s.valid() || s.encode() != state || !state.Valid() {
		return Snapshot{}, checkpoint.ErrConflict
	}
	return s, nil
}

func (s Snapshot) valid() bool {
	if s.Ticket.Revision < 1 || !digestPattern.MatchString(s.Ticket.Digest) || !checkpoint.ValidDeadline(s.ExpiresAt) ||
		s.Allowed == 0 || s.Allowed&^all != 0 || (s.Status != Applied && s.ReceiptRef != "") {
		return false
	}
	switch s.Status {
	case Waiting, Expired:
		return true
	case Approved, Dispatching:
		return s.Allowed&Approve != 0
	case Applied:
		return s.Allowed&Approve != 0 && refPattern.MatchString(s.ReceiptRef)
	case RevisionRequested:
		return s.Allowed&RequestRevision != 0
	case Cancelled:
		return s.Allowed&Cancel != 0
	default:
		return false
	}
}

type projection struct {
	rev     int64
	end     time.Time
	choices Decision
	payload json.RawMessage
}

func (p Proposal[T]) project() (projection, error) {
	end := p.ExpiresAt.UTC().Truncate(time.Millisecond)
	if p.Revision < 1 || !checkpoint.ValidDeadline(end) || p.Allowed == 0 || p.Allowed&^all != 0 {
		return projection{}, ErrInvalid
	}
	payload, err := json.Marshal(p.Payload)
	if err != nil || string(payload) == "null" {
		return projection{}, ErrInvalid
	}
	return projection{p.Revision, end, p.Allowed, payload}, nil
}

func (p projection) bind(b checkpoint.Binding) (Snapshot, error) {
	data, err := json.Marshal([]any{"proposal.v1", b, p.rev, p.end.UnixMilli(), p.choices, p.payload})
	if err != nil {
		return Snapshot{}, ErrInvalid
	}
	h := sha256.Sum256(data)
	return Snapshot{Ticket: Ticket{p.rev, hex.EncodeToString(h[:])}, Status: Waiting, ExpiresAt: p.end, Allowed: p.choices}, nil
}

func (p Proposal[T]) snapshot(b checkpoint.Binding) (Snapshot, error) {
	projection, err := p.project()
	if err != nil {
		return Snapshot{}, err
	}
	return projection.bind(b)
}
