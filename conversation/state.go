// Package conversation coordinates turns around a private application draft.
// Hosts classify messages, validate evidence and render localized prompts.
// A conversation turn never confirms or executes a business operation.
package conversation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
)

var (
	ErrInvalid    = errors.New("invalid conversation input")
	ErrStale      = errors.New("conversation prompt changed")
	ErrDuplicate  = errors.New("conversation turn already accepted")
	ErrTransition = errors.New("invalid conversation transition")
)

// Kind is chosen by trusted host code. A free-text answer never implies
// agreement to a write. Only Answer through Seal are accepted by Respond.
type Kind string

const (
	Start    Kind = "start"
	Resume   Kind = "resume"
	Question Kind = "question"
	Answer   Kind = "answer"
	Correct  Kind = "correct"
	Clarify  Kind = "clarify"
	Explain  Kind = "explain"
	Repeat   Kind = "repeat"
	Cancel   Kind = "cancel"
	Seal     Kind = "seal"
)

// Prompt describes what the application should present. Review is editable.
// Sealed freezes the draft for a separate, explicitly authorized workflow.
type Prompt string

const (
	AskField     Prompt = "ask"
	Rephrase     Prompt = "rephrase"
	ExplainField Prompt = "explain"
	OfferHelp    Prompt = "help"
	Review       Prompt = "review"
	Sealed       Prompt = "sealed"
	Cancelled    Prompt = "cancelled"
)

// Draft contains a private, immutable version handle and the fields that
// the host still needs. Never put answers or message text in Ref.
type Draft struct {
	Ref     string
	Missing []string
}

// Ticket identifies a particular prompt in a scoped run. It is not a credential.
type Ticket struct {
	Revision int64
	Digest   string
}

// Snapshot is safe to use only after checking current access. Field is
// empty when no further question is due.
type Snapshot struct {
	Ticket Ticket
	Prompt Prompt
	Field  string
	Ref    string
}

type state struct {
	revision         int64
	prompt           Prompt
	ref              string
	missing          uint16
	lastID, lastTurn string
}

var (
	handle = regexp.MustCompile("^[A-Za-z0-9_./-]{1,96}$")
	digest = regexp.MustCompile("^[0-9a-f]{64}$")
)

func validID(s string) bool {
	return s != "" && len(s) <= 512 && utf8.ValidString(s) && strings.TrimSpace(s) == s
}

func hash(parts ...string) string {
	data, _ := json.Marshal(parts) // A slice of strings is always encodable.
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// The sorted field order is included in the checkpoint binding.
func mask(names, fields []string) (uint16, error) {
	if len(fields) > len(names) {
		return 0, ErrInvalid
	}
	var m uint16
	for _, field := range fields {
		i, ok := slices.BinarySearch(names, field)
		if !ok || m&(1<<i) != 0 {
			return 0, ErrInvalid
		}
		m |= 1 << i
	}
	return m, nil
}

func (s state) encode() checkpoint.State {
	return checkpoint.State{Step: "conv1." + string(s.prompt), Done: s.prompt == Sealed || s.prompt == Cancelled,
		Ref: fmt.Sprintf("%d:%s:%d:%s:%s", s.revision, s.ref, s.missing, s.lastID, s.lastTurn)}
}

func decode(st checkpoint.State, n int) (state, error) {
	f := strings.Split(st.Ref, ":")
	if len(f) != 5 || !st.Valid() {
		return state{}, checkpoint.ErrConflict
	}
	rev, e1 := strconv.ParseInt(f[0], 10, 64)
	m, e2 := strconv.ParseUint(f[2], 10, 16)
	s := state{revision: rev, ref: f[1], missing: uint16(m), lastID: f[3], lastTurn: f[4], prompt: Prompt(strings.TrimPrefix(st.Step, "conv1."))}
	if e1 != nil || e2 != nil || rev < 1 || m >= 1<<n || !handle.MatchString(s.ref) || s.encode() != st {
		return state{}, checkpoint.ErrConflict
	}
	if rev == 1 {
		if s.lastID != "" || s.lastTurn != "" || (s.prompt != AskField && s.prompt != Review) {
			return state{}, checkpoint.ErrConflict
		}
	} else if !digest.MatchString(s.lastID) || !digest.MatchString(s.lastTurn) {
		return state{}, checkpoint.ErrConflict
	}
	switch s.prompt {
	case AskField, Rephrase, ExplainField, OfferHelp:
		if m == 0 {
			return state{}, checkpoint.ErrConflict
		}
	case Review, Sealed:
		if m != 0 {
			return state{}, checkpoint.ErrConflict
		}
	case Cancelled:
	default:
		return state{}, checkpoint.ErrConflict
	}
	return s, nil
}

func (s state) snapshot(ctx context.Context, b checkpoint.Binding, c flow.Collection, names []string) (Snapshot, error) {
	var field string
	if s.missing != 0 && s.prompt != Cancelled {
		var missing []string
		for i, name := range names {
			if s.missing&(1<<i) != 0 {
				missing = append(missing, name)
			}
		}
		var err error
		field, err = c.Next(ctx, missing, nil)
		if err != nil {
			return Snapshot{}, err
		}
	}
	saved := s.encode()
	ticket := Ticket{Revision: s.revision, Digest: hash("prompt.v1", b.Key, b.Fingerprint, saved.Step, saved.Ref)}
	return Snapshot{Ticket: ticket, Prompt: s.prompt, Field: field, Ref: s.ref}, nil
}

func (s *state) setDraft(names []string, d Draft) error {
	if !handle.MatchString(d.Ref) || d.Ref == s.ref {
		return ErrInvalid
	}
	m, err := mask(names, d.Missing)
	if err != nil {
		return err
	}
	s.ref, s.missing, s.prompt = d.Ref, m, AskField
	if m == 0 {
		s.prompt = Review
	}
	return nil
}
