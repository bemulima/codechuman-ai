package agent_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
)

var denied = errors.New("access denied")

func program(t *testing.T, code, intent string) flow.Program {
	t.Helper()
	raw := `{"code":"` + code + `","version":1,"intent":"` + intent + `","entry":"a","steps":[
	{"id":"a","kind":"read","action":"` + intent + `","next":{"ok":"b"}},
	{"id":"b","kind":"respond","next":{"ok":"c"}},{"id":"c","kind":"end"}]}`
	p, err := flow.Compile([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func setup(t *testing.T, gateway model.Gateway, calls *atomic.Int32) (agent.Config, agent.Components[string]) {
	t.Helper()
	read := func(name string) capability.Read[string] {
		return capability.Read[string]{Name: name, Authorize: func(_ context.Context, input string) error {
			if input != "trusted-session" {
				return denied
			}
			return nil
		}, Execute: func(context.Context, string, capability.Availability) (flow.Reply, error) {
			calls.Add(1)
			return flow.Reply{Body: "from host", Reason: name}, nil
		}}
	}
	registry, err := capability.New(read("menu.read"), read("profile.read"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.Config{Name: "cafe", Version: 2, Gateway: "demo", Flows: []agent.FlowRef{{Code: "menu", Version: 1}}}
	return cfg, agent.Components[string]{
		Gateways: map[string]model.Gateway{"demo": gateway},
		Programs: []flow.Program{program(t, "menu", "menu.read"), program(t, "profile", "profile.read")},
		Reads:    registry,
	}
}

func TestAgentOnlyUsesConfiguredReadsAndHostInput(t *testing.T) {
	var calls atomic.Int32
	var selection string
	asked := 0
	cfg, components := setup(t, model.Func(func(_ context.Context, r model.Request) (string, error) {
		asked++
		if r.Input != "a question" || strings.Contains(r.System, "trusted-session") || strings.Contains(r.System, "profile.read") || !strings.Contains(r.System, "menu.read") {
			t.Fatal("gateway received unexpected context")
		}
		return selection, nil
	}), &calls)
	a, err := agent.New(cfg, components)
	if err != nil {
		t.Fatal(err)
	}
	// Mutating the caller's configuration must not change this agent.
	cfg.Flows[0].Code = "profile"
	delete(components.Gateways, "demo")
	components.Programs[0] = components.Programs[1]
	if a.Name() != "cafe" || a.Version() != 2 {
		t.Fatal(a.Name(), a.Version())
	}
	ctx := context.Background()
	for _, intent := range []string{"?", "", "profile.read", "MENU.READ", "menu.read\nprofile.read", `{"intent":"menu.read"}`, "menu.read" + strings.Repeat(" ", 300)} {
		selection = intent
		got, err := a.Ask(ctx, "a question", "trusted-session", nil)
		if got != (flow.Reply{}) || !errors.Is(err, agent.ErrNoRoute) {
			t.Fatal(got, err)
		}
	}
	if _, err := a.Run(ctx, "profile.read", "trusted-session", nil); err != agent.ErrNoRoute {
		t.Fatal(err)
	}
	selection = " menu.read\n"
	if _, err := a.Ask(ctx, "a question", "denied", nil); err != denied {
		t.Fatal(err)
	}
	if _, err := a.Run(ctx, "menu.read", "denied", nil); err != denied {
		t.Fatal(err)
	}
	if _, err := a.Ask(ctx, " ", "trusted-session", nil); err != model.ErrInvalid {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("unexpected read")
	}
	var transitions []flow.Transition
	got, err := a.Ask(ctx, "a question", "trusted-session", func(tr flow.Transition) { transitions = append(transitions, tr) })
	if err != nil || got.Body != "from host" || got.Reason != "menu.read" || asked != 9 || calls.Load() != 1 || len(transitions) != 3 || transitions[0].Ref.Code != "menu" {
		t.Fatal(got, err, asked, calls.Load(), transitions)
	}
}

func TestGatewayOutageAndDirectRoute(t *testing.T) {
	var calls atomic.Int32
	cfg, components := setup(t, model.Func(func(context.Context, model.Request) (string, error) {
		return "menu.read", model.ErrUnavailable
	}), &calls)
	a, err := agent.New(cfg, components)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := a.Ask(ctx, "hello", "trusted-session", nil); err != model.ErrUnavailable || calls.Load() != 0 {
		t.Fatal(err)
	}
	if got, err := a.Run(ctx, "menu.read", "trusted-session", nil); err != nil || got.Body != "from host" || calls.Load() != 1 {
		t.Fatal(got, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := a.Ask(ctx, "hello", "trusted-session", nil); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := a.Run(ctx, "menu.read", "trusted-session", nil); err != context.Canceled || calls.Load() != 1 {
		t.Fatal(err)
	}
}

func TestConfigRejectsMissingOrAmbiguousRegistrations(t *testing.T) {
	var zero agent.Agent[string]
	if _, err := zero.Ask(context.Background(), "hello", "", nil); err != agent.ErrConfig {
		t.Fatal(err)
	}
	if _, err := zero.Run(context.Background(), "menu.read", "", nil); err != agent.ErrConfig {
		t.Fatal(err)
	}
	var calls atomic.Int32
	cfg, c := setup(t, model.Func(func(context.Context, model.Request) (string, error) {
		t.Fatal("model invoked at startup")
		return "", nil
	}), &calls)
	reject := func(cfg agent.Config, c agent.Components[string]) {
		t.Helper()
		if _, err := agent.New(cfg, c); !errors.Is(err, agent.ErrConfig) {
			t.Fatal(err)
		}
	}
	bad := cfg
	bad.Version = 0
	reject(bad, c)
	bad = cfg
	bad.Gateway = "unregistered"
	reject(bad, c)
	bad = cfg
	for _, refs := range [][]agent.FlowRef{nil, {{Code: "missing", Version: 1}}, {{Code: "menu", Version: 2}}, {cfg.Flows[0], cfg.Flows[0]}} {
		bad.Flows = refs
		reject(bad, c)
	}
	broken := c
	broken.Reads = nil
	reject(cfg, broken)
	broken = c
	broken.Programs = []flow.Program{c.Programs[0], c.Programs[0]}
	reject(cfg, broken)
	broken.Programs = []flow.Program{program(t, "menu", "missing.read")}
	reject(cfg, broken)
	broken.Programs = []flow.Program{{}}
	reject(cfg, broken)
	c.Gateways["demo"] = model.Func(nil)
	reject(cfg, c)
	if calls.Load() != 0 {
		t.Fatal(calls.Load())
	}
}

func TestSingleAgentConcurrentRequests(t *testing.T) {
	var calls atomic.Int32
	cfg, components := setup(t, model.Func(func(context.Context, model.Request) (string, error) { return "menu.read", nil }), &calls)
	a, err := agent.New(cfg, components)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := a.Ask(context.Background(), "hello", "trusted-session", nil); err != nil || got.Reason != "menu.read" {
				t.Errorf("%+v %v", got, err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 32 {
		t.Fatal(calls.Load())
	}
}
