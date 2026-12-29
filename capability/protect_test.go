package capability_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/resilience"
)

func TestProtectedSourceIsolation(t *testing.T) {
	p := resilience.Policy{MaxAttempts: 2, AttemptTimeout: 10 * time.Millisecond, Budget: time.Second, Backoff: time.Millisecond, MaxBackoff: time.Millisecond}
	dep, err := resilience.NewDependency(1, 2, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	profile, err := capability.Protect(source{Name: "profile", Check: func(ctx context.Context, r request) error {
		calls++
		if r.profileError != nil {
			return r.profileError
		}
		<-ctx.Done()
		return ctx.Err()
	}}, dep, p)
	if err != nil {
		t.Fatal(err)
	}
	r, err := capability.New(
		operation{Name: "user.progress", Authorize: access, Required: []source{profile}, Execute: reply},
		operation{Name: "course.recommend", Authorize: access, Optional: []source{profile}, Execute: reply},
		operation{Name: "course.search", Authorize: access, Execute: reply},
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, e := range []error{denied, errors.Join(denied, capability.ErrUnavailable), errors.Join(denied, context.DeadlineExceeded)} {
		got, err := r.Run(ctx, program(t, "course.recommend"), request{"alex", e}, nil)
		if !errors.Is(err, denied) || got.Body != "" {
			t.Fatal(got, err)
		}
	}
	if calls != 3 {
		t.Fatal("retried a denial", calls)
	}
	if _, err := r.Run(ctx, program(t, "user.progress"), request{user: "alex"}, nil); !errors.Is(err, capability.ErrUnavailable) {
		t.Fatal(err)
	}
	if calls != 5 {
		t.Fatal("wrong timeout attempts", calls)
	}
	if _, err := r.Run(ctx, program(t, "user.progress"), request{user: "alex"}, nil); !errors.Is(err, resilience.ErrOpen) {
		t.Fatal(err)
	}
	for _, name := range []string{"course.search", "course.recommend"} {
		got, err := r.Run(ctx, program(t, name), request{user: "alex"}, nil)
		if err != nil || got.Body != "public" || calls != 5 {
			t.Fatal(name, got, err, calls)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := profile.Check(ctx, request{}); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := capability.Protect(source{}, nil, p); err != capability.ErrRegistration {
		t.Fatal(err)
	}
}
