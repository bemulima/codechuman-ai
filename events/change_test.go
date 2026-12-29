package events_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bemulima/codechuman-ai/events"
	"github.com/bemulima/codechuman-ai/memory"
)

var change = events.Change{Ref: memory.Ref{ID: strings.Repeat("a", 64), Revision: 2}, Status: memory.Revoked}

func TestCanonicalChange(t *testing.T) {
	ctx := context.Background()
	want := `{"version":1,"slot":"` + change.Ref.ID + `","revision":2,"status":"revoked"}`
	raw, err := change.Encode()
	if err != nil || string(raw) != want || change.ID() != "memory.v1/"+change.Ref.ID+"/2" {
		t.Fatal(string(raw), err)
	}
	failure := errors.New("retry")
	calls := 0
	handle := func(_ context.Context, c events.Change) error {
		calls++
		if c != change {
			t.Fatal(c)
		}
		return failure
	}
	if err := events.Consume(ctx, raw, handle); err != failure {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"", want + " ", want + want, strings.Repeat("a", 257),
		strings.Replace(want, "revoked", "expired", 1),
		strings.Replace(want, `"version":1`, `"version":2`, 1),
		strings.Replace(want, `"revision":2`, `"revision":1`, 1),
		strings.Replace(want, change.Ref.ID, "invalid", 1),
		strings.Replace(want, "{", `{"version":1,`, 1),
		strings.Replace(want, "{", `{"value":"secret",`, 1),
	} {
		if err := events.Consume(ctx, []byte(bad), handle); err != events.ErrInvalid {
			t.Fatal(bad, err)
		}
	}
	if err := events.Consume(ctx, raw, nil); err != events.ErrInvalid {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := events.Consume(ctx, raw, handle); err != context.Canceled || calls != 1 {
		t.Fatal(err, calls)
	}
	for _, status := range []memory.Status{memory.Confirmed, memory.Revoked, memory.Forgotten} {
		c := change
		c.Status = status
		raw, err := c.Encode()
		if err != nil {
			t.Fatal(err)
		}
		got, err := events.Decode(raw)
		if got != c || err != nil {
			t.Fatal(got, err)
		}
	}
}

func TestJetStream(t *testing.T) {
	ctx := context.Background()
	var ack string
	var failure error
	var calls int
	j := events.JetStream{Subject: "sdk.changes", Stream: "MEMORY", Request: func(_ context.Context, subject, id string, raw []byte) ([]byte, error) {
		calls++
		c, err := events.Decode(raw)
		if err != nil || subject != "sdk.changes" || c != change || id != change.ID() {
			t.Fatal(subject, id, c, err)
		}
		return []byte(ack), failure
	}}
	ack = `{"stream":"MEMORY","seq":1}`
	if err := j.Publish(ctx, change); err != nil {
		t.Fatal(err)
	}
	ack = `{"stream":"MEMORY","seq":1,"duplicate":true}`
	if err := j.Publish(ctx, change); err != nil {
		t.Fatal(err)
	}
	for _, ack = range []string{"", strings.Repeat("x", 4097), `{"stream":"OTHER","seq":1}`, `{"stream":"MEMORY","seq":0}`, `{"stream":"MEMORY","seq":1,"error":{"code":404}}`} {
		if err := j.Publish(ctx, change); err != events.ErrUncertain {
			t.Fatal(err)
		}
	}
	failure = context.DeadlineExceeded
	if err := j.Publish(ctx, change); !errors.Is(err, failure) || !errors.Is(err, events.ErrUncertain) {
		t.Fatal(err)
	}
	count := calls
	if err := j.Publish(ctx, events.Change{}); err != events.ErrInvalid {
		t.Fatal(err)
	}
	for _, subject := range []string{"", "a.*", "a.>", "bad subject", "a..b"} {
		bad := j
		bad.Subject = subject
		if err := bad.Publish(ctx, change); err != events.ErrInvalid {
			t.Fatal(subject, err)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := j.Publish(ctx, change); err != context.Canceled || calls != count {
		t.Fatal(err, calls)
	}
}
