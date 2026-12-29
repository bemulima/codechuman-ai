package conversation

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
)

func TestStateValidation(t *testing.T) {
	original := state{revision: math.MaxInt64, prompt: AskField, ref: strings.Repeat("x", 96), missing: (1 << flow.MaxFields) - 1, lastID: hash("id"), lastTurn: hash("edit")}
	saved := original.encode()
	got, err := decode(saved, flow.MaxFields)
	if err != nil || got != original || !saved.Valid() {
		t.Fatal(got, err)
	}
	for _, change := range []func(*checkpoint.State){
		func(st *checkpoint.State) { st.Ref = "not-a-record" },
		func(st *checkpoint.State) { st.Ref = "0" + st.Ref },
		func(st *checkpoint.State) { st.Done = true },
		func(st *checkpoint.State) { st.Step = "conv1.unknown" },
		func(st *checkpoint.State) { st.Step = "conv1.review" },
		func(st *checkpoint.State) { st.Ref = strings.Replace(st.Ref, ":1023:", ":1024:", 1) },
		func(st *checkpoint.State) { st.Ref = strings.Replace(st.Ref, ":1023:", ":0:", 1) },
		func(st *checkpoint.State) { st.Ref = strings.Replace(st.Ref, original.lastID, "", 1) },
		func(st *checkpoint.State) { st.Ref = strings.TrimSuffix(st.Ref, original.lastTurn) },
	} {
		bad := saved
		change(&bad)
		if _, err := decode(bad, flow.MaxFields); !errors.Is(err, checkpoint.ErrConflict) {
			t.Fatal(bad, err)
		}
	}
}
