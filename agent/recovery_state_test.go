package agent

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/resilience"
)

func TestRecoveryStateFormat(t *testing.T) {
	p := resilience.Policy{MaxAttempts: 16, AttemptTimeout: time.Second, Budget: time.Minute, Backoff: time.Millisecond, MaxBackoff: time.Second}
	s := progress{stage: "accepting", model: 16, read: 16, accept: 16, lookups: 16, retry: true, intent: strings.Repeat("x", 128), replyDigest: strings.Repeat("a", 64)}
	st := s.encode(p)
	if !st.Valid() || len(st.Ref) > 256 {
		t.Fatal(st)
	}
	got, err := loadProgress(st, p)
	if err != nil || got != s {
		t.Fatal(got, err)
	}
	for _, change := range []func(*progress){
		func(x *progress) { x.model = 0 }, func(x *progress) { x.accept = 17 },
		func(x *progress) { x.read = 0 }, func(x *progress) { x.lookups = -1 },
		func(x *progress) { x.stage = "unknown" }, func(x *progress) { x.stage = "selecting" },
		func(x *progress) { x.intent = "not valid" }, func(x *progress) { x.replyDigest = "wrong" },
		func(x *progress) { x.replyDigest = "" },
	} {
		bad := s
		change(&bad)
		if _, err := loadProgress(bad.encode(p), p); !errors.Is(err, checkpoint.ErrConflict) {
			t.Fatal(bad, err)
		}
	}
	for _, bad := range []checkpoint.State{{Step: "ft1.read", Ref: "broken"}, {Step: "selecting", Ref: "not-empty"}, {Step: "read", Ref: "BAD"}, {Step: "", Ref: "orphan"}} {
		if _, err := loadProgress(bad, p); !errors.Is(err, checkpoint.ErrConflict) {
			t.Fatal(bad, err)
		}
	}
}
