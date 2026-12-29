package resilience

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func policy() Policy {
	return Policy{MaxAttempts: 3, AttemptTimeout: time.Second, Budget: 2 * time.Second, Backoff: time.Millisecond, MaxBackoff: 4 * time.Millisecond}
}

func TestReadBudgetsAndClassification(t *testing.T) {
	p := policy()
	ctx := context.Background()
	denied := errors.New("denied")
	for _, tt := range []struct {
		err      error
		attempts int
	}{
		{nil, 1}, {ErrUnavailable, 3}, {fmt.Errorf("upstream: %w", ErrUnavailable), 3},
		{context.DeadlineExceeded, 3}, {context.Canceled, 1}, {denied, 1},
		{errors.Join(denied, ErrUnavailable), 1}, {errors.Join(context.DeadlineExceeded, denied), 1},
		{ErrOpen, 1}, {ErrSaturated, 1},
	} {
		n := 0
		err := p.Read(ctx, func(context.Context) error { n++; return tt.err })
		if n != tt.attempts || err != tt.err {
			t.Fatalf("got %d %v for %v", n, err, tt.err)
		}
	}
	n := 0
	err := p.Read(ctx, func(call context.Context) error {
		return p.Read(call, func(context.Context) error {
			n++
			if n <= p.MaxAttempts {
				return ErrUnavailable
			}
			return nil
		})
	})
	if n != p.MaxAttempts || err != ErrUnavailable {
		t.Fatal("nested retries multiplied", n, err)
	}
	if err := p.Wait(ctx, p.MaxAttempts); err != ErrExhausted {
		t.Fatal(err)
	}
	if err := p.Wait(ctx, -1); err != ErrInvalid {
		t.Fatal(err)
	}
	for i, want := range []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond} {
		for range 50 {
			if got := p.delay(i + 1); got < want/2 || got > want {
				t.Fatal(got, want)
			}
		}
	}
}

func TestAttemptTimeoutAndCancellation(t *testing.T) {
	ctx := context.Background()
	p := policy()
	p.AttemptTimeout = 5 * time.Millisecond
	n := 0
	err := p.Read(ctx, func(ctx context.Context) error {
		n++
		if n == 1 {
			<-ctx.Done()
			return nil
		}
		return nil
	})
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	p.Budget = 20 * time.Millisecond
	p.AttemptTimeout = p.Budget
	n = 0
	err = p.Read(ctx, func(ctx context.Context) error { n++; <-ctx.Done(); return ctx.Err() })
	if !errors.Is(err, context.DeadlineExceeded) || n != 1 {
		t.Fatal(n, err)
	}
	p = policy()
	p.Backoff, p.MaxBackoff = time.Second, time.Second
	parent, cancel := context.WithCancel(ctx)
	defer cancel()
	n = 0
	err = p.Read(parent, func(context.Context) error {
		n++
		time.AfterFunc(5*time.Millisecond, cancel)
		return ErrUnavailable
	})
	if err != context.Canceled || n != 1 {
		t.Fatal(n, err)
	}
	if err := p.Attempt(parent, func(context.Context) error { t.Fatal("canceled dispatch"); return nil }); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestInvalidPolicy(t *testing.T) {
	for _, change := range []func(*Policy){
		func(p *Policy) { p.MaxAttempts = 17 }, func(p *Policy) { p.MaxAttempts = 0 },
		func(p *Policy) { p.Backoff = 0 }, func(p *Policy) { p.Budget = 0 },
		func(p *Policy) { p.MaxBackoff = p.Backoff / 2 }, func(p *Policy) { p.AttemptTimeout = 0 },
		func(p *Policy) { p.Budget = 25 * time.Hour },
	} {
		p := policy()
		change(&p)
		if p.Valid() {
			t.Fatal(p)
		}
		if err := p.Read(context.Background(), func(context.Context) error { t.Fatal("invalid call"); return nil }); err != ErrInvalid {
			t.Fatal(err)
		}
	}
}
