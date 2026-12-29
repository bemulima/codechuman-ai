package capability_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
)

type request struct {
	user         string
	profileError error
}
type source = capability.Source[request]
type operation = capability.Read[request]

func program(t *testing.T, name string) flow.Program {
	t.Helper()
	p, err := flow.Compile([]byte(fmt.Sprintf(`{"code":"query","version":1,"intent":%q,"entry":"load","steps":[
 {"kind":"read","id":"load","action":%q,"next":{"ok":"reply"}},
 {"kind":"respond","id":"reply","next":{"ok":"end"}},
 {"kind":"end","id":"end"}]}`, name, name)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var denied = errors.New("access denied")

func access(_ context.Context, r request) error {
	if r.user == "" {
		return denied
	}
	return nil
}
func profileCheck(_ context.Context, r request) error { return r.profileError }
func reply(_ context.Context, r request, a capability.Availability) (flow.Reply, error) {
	if a.Has("profile") {
		return flow.Reply{Body: r.user, Reason: "personal"}, nil
	}
	return flow.Reply{Body: "public", Reason: "generic"}, nil
}

func TestRegistration(t *testing.T) {
	op := operation{Name: "items.read", Authorize: access, Execute: reply}
	valid := source{Name: "profile", Check: profileCheck}
	for _, ops := range [][]operation{
		{op, op},
		{{Name: "items..list", Authorize: access, Execute: reply}},
		{{Name: "items.list", Execute: reply}},
		{{Name: "items.list", Authorize: access}},
		{{Name: "items.list", Authorize: access, Execute: reply, Required: []source{valid}, Optional: []source{valid}}},
		{{Name: "items.list", Authorize: access, Execute: reply, Optional: []source{{Name: "missing"}}}},
	} {
		if _, err := capability.New(ops...); !errors.Is(err, capability.ErrRegistration) {
			t.Fatalf("got %v", err)
		}
	}
}

func TestIsolation(t *testing.T) {
	var calls []string
	var catalogErr error
	profile := source{Name: "profile", Check: func(ctx context.Context, r request) error {
		calls = append(calls, "profile")
		return profileCheck(ctx, r)
	}}
	catalog := source{Name: "catalog", Check: func(context.Context, request) error { calls = append(calls, "catalog"); return catalogErr }}
	execute := func(ctx context.Context, r request, a capability.Availability) (flow.Reply, error) {
		calls = append(calls, "handler")
		if a.Has("unknown") {
			t.Fatal("unexpected source")
		}
		return reply(ctx, r, a)
	}
	public := operation{Name: "course.search", Authorize: access, Required: []source{catalog}, Execute: execute}
	r, err := capability.New(public,
		operation{Name: "progress.read", Authorize: access, Required: []source{profile}, Execute: execute},
		operation{Name: "course.recommend", Authorize: access, Required: []source{catalog}, Optional: []source{profile}, Execute: execute})
	if err != nil {
		t.Fatal(err)
	}
	public.Required[0] = profile // A caller cannot change a registered operation.
	outage := fmt.Errorf("offline: %w", capability.ErrUnavailable)
	for _, tc := range []struct {
		name, user       string
		profile, catalog error
		want             error
		body             string
		calls            []string
	}{
		{"progress.read", "alex", outage, nil, capability.ErrUnavailable, "", []string{"profile"}},
		{"course.search", "alex", outage, nil, nil, "public", []string{"catalog", "handler"}},
		{"course.search", "", nil, nil, denied, "", nil},
		{"course.unknown", "alex", nil, nil, capability.ErrUnknown, "", nil},
		{"course.recommend", "alex", nil, outage, capability.ErrUnavailable, "", []string{"catalog"}},
		{"course.recommend", "alex", outage, nil, nil, "public", []string{"catalog", "profile", "handler"}},
		{"course.recommend", "alex", denied, nil, denied, "", []string{"catalog", "profile"}},
		{"course.recommend", "alex", errors.Join(outage, denied), nil, denied, "", []string{"catalog", "profile"}},
		{"course.recommend", "alex", context.Canceled, nil, context.Canceled, "", []string{"catalog", "profile"}},
		{"course.recommend", "alex", nil, nil, nil, "alex", []string{"catalog", "profile", "handler"}},
	} {
		calls = nil
		catalogErr = tc.catalog
		got, err := r.Run(context.Background(), program(t, tc.name), request{tc.user, tc.profile}, nil)
		if !errors.Is(err, tc.want) || got.Body != tc.body || !slices.Equal(calls, tc.calls) {
			t.Errorf("%s: got %+v %v %v", tc.name, got, err, calls)
		}
	}
}

func TestConcurrentRequests(t *testing.T) {
	p := program(t, "menu.read")
	r, err := capability.New(operation{Name: p.Intent(), Authorize: access, Optional: []source{{Name: "profile", Check: profileCheck}}, Execute: reply})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := request{user: fmt.Sprint(i)}
			want := q.user
			if i%2 == 0 {
				q.profileError = capability.ErrUnavailable
				want = "public"
			}
			got, err := r.Run(context.Background(), p, q, nil)
			if err != nil || got.Body != want {
				t.Errorf("%d: got %v, %v", i, got, err)
			}
		}()
	}
	wg.Wait()
}

func TestCancelDuringOptionalCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := program(t, "menu.read")
	r, err := capability.New(operation{Name: p.Intent(), Authorize: access, Optional: []source{{
		Name: "profile", Check: func(context.Context, request) error { cancel(); return capability.ErrUnavailable },
	}}, Execute: func(context.Context, request, capability.Availability) (flow.Reply, error) {
		t.Fatal("canceled handler ran")
		return flow.Reply{}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Run(ctx, p, request{user: "test"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
