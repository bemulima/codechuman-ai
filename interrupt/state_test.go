package interrupt

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
)

func TestCheckpointFormat(t *testing.T) {
	s := Snapshot{Ticket: Ticket{math.MaxInt64, strings.Repeat("a", 64)}, Status: Applied,
		ExpiresAt: time.Date(9999, 12, 31, 23, 59, 59, 999000000, time.UTC), Allowed: all, ReceiptRef: strings.Repeat("x", 96)}
	state := s.encode()
	got, err := decode(state)
	if !state.Valid() || err != nil || got != s {
		t.Fatal(state, got, err)
	}
	for _, change := range []func(*checkpoint.State){
		func(st *checkpoint.State) { st.Done = false },
		func(st *checkpoint.State) { st.Step = "int1.unknown" },
		func(st *checkpoint.State) { st.Step = "int1.cancelled" },
		func(st *checkpoint.State) { st.Step = "applied" },
		func(st *checkpoint.State) { st.Ref = "invalid" },
		func(st *checkpoint.State) { st.Ref = "0" + st.Ref },
		func(st *checkpoint.State) { st.Ref = strings.Replace(st.Ref, ":7:", ":4:", 1) },
		func(st *checkpoint.State) { st.Ref = strings.Replace(st.Ref, ":7:", ":8:", 1) },
		func(st *checkpoint.State) { st.Ref += "x" },
	} {
		bad := state
		change(&bad)
		if _, err := decode(bad); !errors.Is(err, checkpoint.ErrConflict) {
			t.Fatal(bad, err)
		}
	}
}

func TestInvalidProposal(t *testing.T) {
	p := Proposal[any]{Revision: 1, Payload: "draft", Allowed: Approve, ExpiresAt: time.Now().Add(time.Hour)}
	for _, change := range []func(*Proposal[any]){
		func(p *Proposal[any]) { p.Revision = 0 },
		func(p *Proposal[any]) { p.Allowed = 0 },
		func(p *Proposal[any]) { p.Allowed = 8 },
		func(p *Proposal[any]) { p.ExpiresAt = time.Time{} },
		func(p *Proposal[any]) { p.Payload = nil },
		func(p *Proposal[any]) { p.Payload = math.NaN() },
	} {
		bad := p
		change(&bad)
		if _, err := bad.project(); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
}
