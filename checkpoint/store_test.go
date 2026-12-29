package checkpoint

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func scope() Scope {
	return Scope{Tenant: "t", RunID: "event-1", Thread: "thread", Actor: "actor", Subject: "subject", Boundary: "goal", Release: 4}
}

func binding(t *testing.T) Binding {
	t.Helper()
	b, err := Bind(scope(), "definition", "input")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBindingAndLimits(t *testing.T) {
	base := binding(t)
	if !base.Valid() || base != binding(t) {
		t.Fatal(base)
	}
	for _, change := range []func(*Scope){
		func(s *Scope) { s.Actor = "other" }, func(s *Scope) { s.Subject = "other" },
		func(s *Scope) { s.Boundary = "other" }, func(s *Scope) { s.Thread = "other" },
		func(s *Scope) { s.Release++ },
	} {
		s := scope()
		change(&s)
		got, err := Bind(s, "definition", "input")
		if err != nil || got.Key != base.Key || got.Fingerprint == base.Fingerprint {
			t.Fatal(err, got)
		}
	}
	s := scope()
	s.Tenant = "other"
	got, err := Bind(s, "definition", "input")
	if err != nil || got.Key == base.Key {
		t.Fatal(err)
	}
	s = scope()
	s.RunID = "other"
	got, err = Bind(s, "definition", "input")
	if err != nil || got.Key == base.Key {
		t.Fatal(err)
	}
	s = scope()
	s.Actor = " "
	if _, err := Bind(s, "definition", "input"); err != ErrInvalid {
		t.Fatal(err)
	}
	if _, err := Bind(Scope{}, "definition", "input"); err != ErrInvalid {
		t.Fatal(err)
	}
	if _, err := Bind(scope(), "definition", make(chan int)); err != ErrInvalid {
		t.Fatal(err)
	}
	if !ValidTTL(time.Millisecond) || !ValidTTL(24*time.Hour) || ValidTTL(time.Nanosecond) || ValidTTL(25*time.Hour) {
		t.Fatal("TTL limits")
	}
	if !(State{Step: "deliver", Ref: strings.Repeat("x", 256)}).Valid() {
		t.Fatal("max ref")
	}
	for _, bad := range []State{{}, {Step: "Invalid!"}, {Step: "send", Ref: "raw text"}, {Step: "read", Ref: strings.Repeat("a", 257)}} {
		if bad.Valid() {
			t.Fatal(bad)
		}
	}
}

func TestMemoryFencingAndRecovery(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	m := &Memory{clock: func() time.Time { return now }}
	b := binding(t)
	if _, err := m.Acquire(ctx, b, 0); err != ErrInvalid {
		t.Fatal(err)
	}
	lease, err := m.Acquire(ctx, b, time.Minute)
	if err != nil || !lease.Valid() {
		t.Fatal(err)
	}
	if _, err := m.Acquire(ctx, b, time.Minute); err != ErrBusy {
		t.Fatal(err)
	}
	for _, change := range [][2]string{{"new", "input"}, {"definition", "new"}} {
		drift, _ := Bind(scope(), change[0], change[1])
		if _, err := m.Acquire(ctx, drift, time.Minute); err != ErrConflict {
			t.Fatal(err)
		}
	}
	state := State{Step: "read", Ref: "result-7"}
	next, err := m.Save(ctx, lease, state)
	if err != nil || next.Revision <= lease.Revision {
		t.Fatal(err)
	}
	if err := m.Release(ctx, lease); err != ErrLost {
		t.Fatal(err)
	}
	if _, err := m.Save(ctx, lease, state); err != ErrLost {
		t.Fatal(err)
	}
	if _, err := m.Save(ctx, next, State{}); err != ErrInvalid {
		t.Fatal(err)
	}
	if _, err := m.Save(ctx, Lease{}, state); err != ErrInvalid {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if _, err := m.Save(ctx, next, state); err != ErrLost {
		t.Fatal(err)
	}
	current, err := m.Acquire(ctx, b, time.Minute)
	if err != nil || current.State != state || current.Revision <= next.Revision {
		t.Fatal(current, err)
	}
	if err := m.Release(ctx, next); err != ErrLost {
		t.Fatal(err)
	}
	if err := m.Release(ctx, current); err != nil {
		t.Fatal(err)
	}
	if err := m.Release(ctx, current); err != ErrLost {
		t.Fatal(err)
	}
	last, err := m.Acquire(ctx, b, time.Minute)
	if err != nil || last.State != state {
		t.Fatal(err)
	}
	if _, err := m.Save(ctx, last, State{Step: "complete", Done: true}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if _, err := m.Acquire(ctx, b, time.Minute); err != ErrCompleted {
		t.Fatal(err)
	}
}

func TestRunCancellationAndFailedSave(t *testing.T) {
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	run := Run{Store: &Memory{}, Scope: scope(), TTL: time.Minute}
	if err := run.Do(ctx, "def", "input", nil); err != ErrInvalid {
		t.Fatal(err)
	}
	never := func(c *Cursor) error { t.Fatal("unexpected work"); return nil }
	if err := run.Do(canceled, "def", "input", never); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := run.Store.Acquire(canceled, binding(t), run.TTL); err != context.Canceled {
		t.Fatal(err)
	}
	if err := run.Do(ctx, "def", "input", func(c *Cursor) error {
		if err := c.Save(ctx, State{Step: "read"}); err != nil {
			return err
		}
		if err := c.Save(canceled, State{Step: "done", Done: true}); err != context.Canceled {
			t.Fatal(err)
		}
		if err := c.Save(ctx, State{Step: "wrong"}); err != context.Canceled {
			t.Fatal(err)
		}
		return nil // An ignored save failure must not look like a successful run.
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := run.Do(ctx, "def", "input", func(c *Cursor) error {
		if c.State().Step != "read" {
			t.Fatal(c.State())
		}
		if err := c.Save(ctx, State{Step: "done", Done: true}); err != nil {
			return err
		}
		if err := c.Save(ctx, State{Step: "wrong"}); err != ErrCompleted {
			t.Fatal(err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := run.Do(ctx, "def", "input", never); err != ErrCompleted {
		t.Fatal(err)
	}
}
