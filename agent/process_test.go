package agent_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
)

func execution() checkpoint.Run {
	return checkpoint.Run{Store: &checkpoint.Memory{}, TTL: time.Minute,
		Scope: checkpoint.Scope{Tenant: "t", RunID: "event-1", Thread: "chat", Actor: "user", Subject: "account", Boundary: "table-12", Release: 4}}
}

func request(accepted *atomic.Int32) agent.Turn[string] {
	return agent.Turn[string]{Question: "private question", Input: "trusted-session", InputRef: "private-input-revision",
		Accept: func(_ context.Context, r flow.Reply) error {
			if r.Body != "from host" {
				return errors.New("unexpected body")
			}
			accepted.Add(1)
			return nil
		}}
}

func TestProcessRebuildAndScopeDrift(t *testing.T) {
	ctx := context.Background()
	var generated, reads, accepted atomic.Int32
	cfg, components := setup(t, model.Func(func(context.Context, model.Request) (string, error) {
		generated.Add(1)
		return "menu.read", nil
	}), &reads)
	a, err := agent.New(cfg, components)
	if err != nil {
		t.Fatal(err)
	}
	run := execution()
	turn := request(&accepted)
	turn.Input = "denied"
	// The approved projection is durable even if the host denies the read.
	if err := a.Process(ctx, run, turn); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	turn.Input = "trusted-session"
	conflict := func(a *agent.Agent[string], r checkpoint.Run, turn agent.Turn[string]) {
		t.Helper()
		if err := a.Process(ctx, r, turn); !errors.Is(err, checkpoint.ErrConflict) {
			t.Fatal(err)
		}
	}
	for _, mutate := range []func(*checkpoint.Scope){
		func(s *checkpoint.Scope) { s.Actor = "other" }, func(s *checkpoint.Scope) { s.Thread = "other" },
		func(s *checkpoint.Scope) { s.Subject = "other" }, func(s *checkpoint.Scope) { s.Boundary = "other" },
		func(s *checkpoint.Scope) { s.Release++ },
	} {
		r := run
		mutate(&r.Scope)
		conflict(a, r, turn)
	}
	changed := turn
	changed.InputRef = "v2"
	conflict(a, run, changed)
	changed = turn
	changed.Question = "another question"
	conflict(a, run, changed)
	checkConfig := func(change func(*agent.Config, *agent.Components[string])) {
		t.Helper()
		c := cfg
		b := components
		b.Programs = append([]flow.Program(nil), b.Programs...)
		change(&c, &b)
		other, err := agent.New(c, b)
		if err != nil {
			t.Fatal(err)
		}
		conflict(other, run, turn)
	}
	checkConfig(func(c *agent.Config, b *agent.Components[string]) { c.Version++ })
	checkConfig(func(c *agent.Config, b *agent.Components[string]) {
		c.Gateway = "new"
		b.Gateways["new"] = b.Gateways["demo"]
	})
	checkConfig(func(c *agent.Config, b *agent.Components[string]) {
		raw := `{"code":"menu","version":1,"intent":"menu.read","entry":"new","steps":[
		{"id":"new","kind":"read","action":"menu.read","next":{"ok":"reply"}},
		{"id":"reply","kind":"respond","next":{"ok":"end"}},{"id":"end","kind":"end"}]}`
		p, err := flow.Compile([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		b.Programs[0] = p
	})
	if generated.Load() != 1 || reads.Load() != 0 || accepted.Load() != 0 {
		t.Fatal("unexpected work after drift")
	}
	resumed, err := agent.New(cfg, components)
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.Process(ctx, run, turn); err != nil {
		t.Fatal(err)
	}
	if err := a.Process(ctx, run, turn); !errors.Is(err, checkpoint.ErrCompleted) {
		t.Fatal(err)
	}
	if generated.Load() != 1 || reads.Load() != 1 || accepted.Load() != 1 {
		t.Fatal("duplicate work")
	}
}

func TestProcessNeverRetriesUncertainDispatch(t *testing.T) {
	for _, stage := range []string{"model", "accept", "unrouted"} {
		t.Run(stage, func(t *testing.T) {
			var generated, reads, accepted atomic.Int32
			cfg, components := setup(t, model.Func(func(context.Context, model.Request) (string, error) {
				generated.Add(1)
				switch stage {
				case "model":
					return "menu.read", model.ErrUnavailable
				case "unrouted":
					return "profile.read", nil
				}
				return "menu.read", nil
			}), &reads)
			a, err := agent.New(cfg, components)
			if err != nil {
				t.Fatal(err)
			}
			run := execution()
			turn := request(&accepted)
			turn.Accept = func(context.Context, flow.Reply) error { accepted.Add(1); return errors.New("receipt lost") }
			first, second := checkpoint.ErrUncertain, checkpoint.ErrUncertain
			if stage == "unrouted" {
				first, second = agent.ErrNoRoute, checkpoint.ErrCompleted
			}
			for _, want := range []error{first, second} {
				if err := a.Process(context.Background(), run, turn); !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
			}
			var want int32
			if stage == "accept" {
				want = 1
			}
			if generated.Load() != 1 || reads.Load() != want || accepted.Load() != want {
				t.Fatal("unexpected repeated dispatch")
			}
		})
	}
}

func TestProcessExcludesConcurrentResume(t *testing.T) {
	ctx := context.Background()
	var generated, reads, accepted atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	cfg, components := setup(t, model.Func(func(context.Context, model.Request) (string, error) {
		generated.Add(1)
		close(started)
		<-release
		return "menu.read", nil
	}), &reads)
	a, err := agent.New(cfg, components)
	if err != nil {
		t.Fatal(err)
	}
	run := execution()
	turn := request(&accepted)
	done := make(chan error, 1)
	go func() { done <- a.Process(ctx, run, turn) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("model never started")
	}
	for range 12 {
		if err := a.Process(ctx, run, turn); !errors.Is(err, checkpoint.ErrBusy) {
			t.Error(err)
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if generated.Load() != 1 || reads.Load() != 1 || accepted.Load() != 1 {
		t.Fatal("duplicate dispatch")
	}
}

type failSave struct {
	checkpoint.Store
	step string
}

func (s failSave) Save(ctx context.Context, l checkpoint.Lease, next checkpoint.State) (checkpoint.Lease, error) {
	if next.Step == s.step {
		return checkpoint.Lease{}, checkpoint.ErrLost
	}
	return s.Store.Save(ctx, l, next)
}

func TestProcessLostBeforeAcceptance(t *testing.T) {
	ctx := context.Background()
	for _, stage := range []string{"selecting", "read", "accepting", "accepted"} {
		t.Run(stage, func(t *testing.T) {
			var generated, reads, accepted atomic.Int32
			cfg, components := setup(t, model.Func(func(context.Context, model.Request) (string, error) { generated.Add(1); return "menu.read", nil }), &reads)
			a, err := agent.New(cfg, components)
			if err != nil {
				t.Fatal(err)
			}
			run := execution()
			store := run.Store
			run.Store = failSave{store, stage}
			turn := request(&accepted)
			if err := a.Process(ctx, run, turn); !errors.Is(err, checkpoint.ErrLost) {
				t.Fatal(err)
			}
			if stage != "accepted" && accepted.Load() != 0 {
				t.Fatal("acceptance without a durable marker")
			}
			run.Store = store
			err = a.Process(ctx, run, turn)
			if stage == "read" || stage == "accepted" {
				if !errors.Is(err, checkpoint.ErrUncertain) {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if generated.Load() != 1 || accepted.Load() > 1 {
				t.Fatal("duplicate generation or acceptance")
			}
		})
	}
}

func TestProcessInvalidInput(t *testing.T) {
	var calls atomic.Int32
	cfg, c := setup(t, model.Func(func(context.Context, model.Request) (string, error) { calls.Add(1); return "", nil }), &calls)
	a, err := agent.New(cfg, c)
	if err != nil {
		t.Fatal(err)
	}
	run := execution()
	for _, ref := range []string{"", " ", strings.Repeat("x", 513)} {
		turn := request(&calls)
		turn.InputRef = ref
		if err := a.Process(context.Background(), run, turn); err != checkpoint.ErrInvalid {
			t.Fatal(err)
		}
	}
	if err := a.Process(context.Background(), run, agent.Turn[string]{}); err != model.ErrInvalid {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid input reached the gateway")
	}
}

type cancelAfterSave struct {
	checkpoint.Store
	step   string
	cancel context.CancelFunc
}

func (s cancelAfterSave) Save(ctx context.Context, l checkpoint.Lease, next checkpoint.State) (checkpoint.Lease, error) {
	saved, err := s.Store.Save(ctx, l, next)
	if next.Step == s.step {
		s.cancel()
	}
	return saved, err
}

func TestProcessStopsAtCancellationBoundary(t *testing.T) {
	for _, step := range []string{"selecting", "accepting"} {
		t.Run(step, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var generated, reads, accepted atomic.Int32
			cfg, components := setup(t, model.Func(func(context.Context, model.Request) (string, error) { generated.Add(1); return "menu.read", nil }), &reads)
			a, err := agent.New(cfg, components)
			if err != nil {
				t.Fatal(err)
			}
			run := execution()
			run.Store = cancelAfterSave{run.Store, step, cancel}
			turn := request(&accepted)
			err = a.Process(ctx, run, turn)
			if !errors.Is(err, context.Canceled) || !errors.Is(err, checkpoint.ErrUncertain) {
				t.Fatal(err)
			}
			if err := a.Process(context.Background(), run, turn); !errors.Is(err, checkpoint.ErrUncertain) {
				t.Fatal(err)
			}
			if accepted.Load() != 0 || step == "selecting" && generated.Load() != 0 {
				t.Fatal("dispatched after cancellation")
			}
		})
	}
}
