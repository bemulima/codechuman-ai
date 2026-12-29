package checkpoint

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestResumeAndStoreDeadline(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(100, 0)
	m := &Memory{clock: func() time.Time { return now }}
	r := Run{Store: m, Scope: scope(), TTL: time.Minute}
	resume := func(work func(*Cursor) error) error { return r.Resume(ctx, "definition", "input", work) }
	err := resume(func(*Cursor) error { t.Fatal("missing row invoked callback"); return nil })
	if !errors.Is(err, ErrNotFound) || len(m.rows) != 0 {
		t.Fatal(err, m.rows)
	}
	active := State{Step: "waiting"}
	expired := State{Step: "expired", Done: true}
	end := now.Add(time.Second)
	if err := r.Do(ctx, "definition", "input", func(c *Cursor) error {
		if err := c.SaveUntil(ctx, active, end, expired); err != nil {
			return err
		}
		if c.State() != active {
			t.Fatal(c.State())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	now = end
	if err := resume(func(c *Cursor) error {
		if c.State() != active {
			t.Fatal(c.State())
		}
		if err := c.SaveUntil(ctx, State{Step: "approved"}, end, expired); err != nil {
			return err
		}
		if c.State() != expired {
			t.Fatal(c.State())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := m.rows[binding(t).Key]
	err = resume(func(c *Cursor) error {
		if c.State() != expired {
			t.Fatal(c.State())
		}
		return c.Save(ctx, active)
	})
	if !errors.Is(err, ErrCompleted) || m.rows[binding(t).Key] != before {
		t.Fatal(err)
	}
	if _, err := m.Acquire(ctx, binding(t), time.Minute); !errors.Is(err, ErrCompleted) {
		t.Fatal(err)
	}
}

func TestTimedStoreRequiresValidStatesAndFence(t *testing.T) {
	ctx := context.Background()
	m := &Memory{}
	l, err := m.Acquire(ctx, binding(t), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now().UTC().Truncate(time.Millisecond).Add(time.Hour)
	next := State{Step: "approved"}
	fallback := State{Step: "waiting"}
	for _, invalid := range []time.Time{{}, time.UnixMilli(0), end.Add(time.Nanosecond), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if _, err := m.SaveUntil(ctx, l, next, invalid, fallback); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	if _, err := m.SaveUntil(ctx, l, State{}, end, fallback); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := m.SaveUntil(ctx, l, next, end, State{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	saved, err := m.SaveUntil(ctx, l, next, time.UnixMilli(1), fallback)
	if err != nil || saved.State != fallback {
		t.Fatal(saved, err)
	}
	if _, err := m.SaveUntil(ctx, l, next, end, fallback); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	if err := m.Release(ctx, saved); err != nil {
		t.Fatal(err)
	}
	// An ordinary third-party Store remains usable by Do, but cannot
	// silently downgrade a conditional transition.
	r := Run{Store: struct{ Store }{m}, Scope: scope(), TTL: time.Minute}
	if err := r.Resume(ctx, "definition", "input", func(*Cursor) error { return nil }); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	err = r.Do(ctx, "definition", "input", func(c *Cursor) error {
		_ = c.SaveUntil(ctx, next, end, fallback)
		return c.Save(ctx, next)
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}
