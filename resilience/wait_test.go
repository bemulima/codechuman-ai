package resilience

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitingDependency(t *testing.T) {
	if _, err := NewWaitingDependency(1, 1, time.Second, -1); err != ErrInvalid {
		t.Fatal(err)
	}
	for _, mode := range []string{"release", "cancel", "timeout", "open", "deadline", "denial"} {
		t.Run(mode, func(t *testing.T) {
			wait := time.Second
			if mode == "timeout" {
				wait = 50 * time.Millisecond
			}
			d, err := NewWaitingDependency(1, 1, time.Minute, wait)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			hold := make(chan struct{})
			entered := make(chan struct{})
			go d.Call(ctx, func(c context.Context) error {
				close(entered)
				select {
				case <-hold:
				case <-c.Done():
					return c.Err()
				}
				if mode == "open" {
					return ErrUnavailable
				}
				return nil
			})
			<-entered
			caller, stop := context.WithCancel(ctx)
			defer stop()
			if mode == "deadline" {
				var end context.CancelFunc
				caller, end = context.WithTimeout(ctx, 80*time.Millisecond)
				defer end()
			}
			done := make(chan error, 1)
			calls := 0
			denied := errors.New("access denied")
			go func() {
				done <- d.Call(caller, func(c context.Context) error {
					calls++
					if mode == "denial" {
						return errors.Join(denied, context.DeadlineExceeded)
					}
					return nil
				})
			}()
			for {
				d.mu.Lock()
				waiting := d.changed != nil
				d.mu.Unlock()
				if waiting {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("no waiter")
				case <-time.After(time.Millisecond):
				}
			}
			var want error
			switch mode {
			case "cancel":
				stop()
				want = context.Canceled
			case "deadline":
				want = context.DeadlineExceeded
			case "timeout":
				want = ErrSaturated
			case "open":
				close(hold)
				want = ErrOpen
			case "denial":
				close(hold)
				want = denied
			default:
				close(hold)
			}
			got := <-done
			if !errors.Is(got, want) {
				t.Fatalf("got %v want %v", got, want)
			}
			expected := 0
			if mode == "release" || mode == "denial" {
				expected = 1
			}
			if calls != expected {
				t.Fatal(calls)
			}
			if want != nil && Retryable(got) && mode != "deadline" {
				t.Fatal("unexpected retry")
			}
		})
	}
}

// Admission must not restart the outer attempt clock, even after a slot opens.
func TestWaitingAttemptDeadline(t *testing.T) {
	d, err := NewWaitingDependency(1, 2, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	generation, err := d.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			d.mu.Lock()
			waiting := d.changed != nil
			d.mu.Unlock()
			if waiting {
				d.finish(generation, true, false)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	p := Policy{MaxAttempts: 1, AttemptTimeout: time.Second, Budget: time.Second}
	called := false
	err = p.Read(ctx, func(attempt context.Context) error {
		before, _ := attempt.Deadline()
		return d.Call(attempt, func(call context.Context) error {
			called = true
			if after, ok := call.Deadline(); !ok || !after.Equal(before) {
				t.Fatal("deadline reset")
			}
			return nil
		})
	})
	if err != nil || !called {
		t.Fatal(err)
	}
}

func TestWaitingBurst(t *testing.T) {
	d, err := NewWaitingDependency(3, 2, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := make(chan struct{})
	done := make(chan error, 100)
	var active atomic.Int32
	for range 100 {
		go func() {
			<-start
			done <- d.Call(ctx, func(context.Context) error {
				n := active.Add(1)
				defer active.Add(-1)
				if n > 3 {
					return errors.New("limit exceeded")
				}
				time.Sleep(time.Millisecond)
				return nil
			})
		}()
	}
	close(start)
	for range 100 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}
