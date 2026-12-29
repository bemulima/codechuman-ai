package resilience

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestIsolatedDependenciesAndSingleProbe(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	profile, err := NewDependency(2, 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	profile.now = func() time.Time { return now }
	catalog, _ := NewDependency(1, 1, time.Minute)
	reject := func(context.Context) error { t.Fatal("unexpected dispatch"); return nil }
	ok := func(context.Context) error { return nil }
	failure := func(context.Context) error { return ErrUnavailable }
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- profile.Call(ctx, func(context.Context) error { close(started); <-release; return nil })
	}()
	<-started
	if err := profile.Call(ctx, failure); err != ErrUnavailable {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A success from an older generation cannot reopen the dependency.
	if err := profile.Call(ctx, reject); err != ErrOpen {
		t.Fatal(err)
	}
	if err := catalog.Call(ctx, ok); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	started, release = make(chan struct{}), make(chan struct{})
	go func() {
		done <- profile.Call(ctx, func(context.Context) error { close(started); <-release; return ErrUnavailable })
	}()
	<-started
	if err := profile.Call(ctx, reject); err != ErrOpen {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != ErrUnavailable {
		t.Fatal(err)
	}
	if err := profile.Call(ctx, reject); err != ErrOpen {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := profile.Call(ctx, ok); err != nil {
		t.Fatal(err)
	}
	if err := profile.Call(ctx, ok); err != nil {
		t.Fatal(err)
	}
}

func TestNoSlotLeakOrFailureOnDenial(t *testing.T) {
	ctx := context.Background()
	if _, err := NewDependency(0, 1, time.Minute); err != ErrInvalid {
		t.Fatal(err)
	}
	d, _ := NewDependency(1, 1, time.Minute)
	for _, e := range []error{context.Canceled, errors.New("denied"), errors.Join(ErrUnavailable, errors.New("denied"))} {
		if err := d.Call(ctx, func(context.Context) error { return e }); err != e {
			t.Fatal(err)
		}
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic swallowed")
			}
		}()
		_ = d.Call(ctx, func(context.Context) error { panic("test") })
	}()
	if err := d.Call(ctx, func(ctx context.Context) error {
		if err := d.Call(ctx, func(context.Context) error { t.Fatal("full"); return nil }); err != ErrSaturated {
			t.Fatal(err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
