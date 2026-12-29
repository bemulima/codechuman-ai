package conversation_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/conversation"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/interrupt"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

type counters struct{ model, profile, accepted int }

func (c *counters) reader(t *testing.T) *agent.Agent[string] {
	t.Helper()
	var reads []capability.Read[string]
	var programs []flow.Program
	cfg := agent.Config{Name: "test", Version: 1, Gateway: "stub"}
	for _, name := range []string{"course", "progress"} {
		intent := name + ".read"
		p, err := flow.Compile([]byte(fmt.Sprintf(`{"code":"%s","version":1,"intent":"%s","entry":"read","steps":[
 {"id":"read","kind":"read","action":"%s","next":{"ok":"reply"}},
 {"id":"reply","kind":"respond","next":{"ok":"end"}},{"id":"end","kind":"end"}]}`, name, intent, intent)))
		check(t, err, nil)
		programs = append(programs, p)
		cfg.Flows = append(cfg.Flows, agent.FlowRef{Code: name, Version: 1})
		r := capability.Read[string]{Name: intent, Authorize: func(ctx context.Context, input string) error {
			if input != ctx.Value(principal{}) {
				return denied
			}
			return nil
		}, Execute: func(context.Context, string, capability.Availability) (flow.Reply, error) {
			return flow.Reply{Body: "Go 101", Reason: "catalogue"}, nil
		}}
		if name == "progress" {
			r.Required = []capability.Source[string]{{Name: "profile", Check: func(context.Context, string) error {
				c.profile++
				return capability.ErrUnavailable
			}}}
		}
		reads = append(reads, r)
	}
	registry, err := capability.New(reads...)
	check(t, err, nil)
	gateway := model.Func(func(_ context.Context, r model.Request) (string, error) {
		c.model++
		if strings.Contains(r.System+r.Input, "private") || strings.Contains(r.System+r.Input, "account") {
			t.Fatal("unexpected context in gateway")
		}
		switch r.Input {
		case "courses?":
			return "course.read", nil
		case "progress?":
			return "progress.read", nil
		default:
			return "approve", nil
		}
	})
	reader, err := agent.New(cfg, agent.Components[string]{Gateways: map[string]model.Gateway{"stub": gateway}, Programs: programs, Reads: registry})
	check(t, err, nil)
	return reader
}

func (c *counters) question(id, text string) conversation.Read[string] {
	return conversation.Read[string]{ID: id, Authorize: authorize, Turn: agent.Turn[string]{
		Input: "user", InputRef: "private-input", Question: text, Accept: func(_ context.Context, r flow.Reply) error {
			if r.Body != "Go 101" {
				return denied
			}
			c.accepted++
			return nil
		},
	}}
}

func TestIndependentQuestionDuringApproval(t *testing.T) {
	ctx, s, _ := setup(t)
	reviews := 0
	gate := interrupt.Gate[string]{Run: s.Run, Action: "plan.create", Authorize: func(ctx context.Context, a interrupt.Access) error {
		reviews++
		return authorize(ctx, conversation.Access{Scope: a.Scope})
	}}
	pending, err := gate.Open(ctx, interrupt.Proposal[string]{Revision: 1, Payload: "private plan", ExpiresAt: time.Now().Add(time.Hour), Allowed: interrupt.Approve | interrupt.Cancel})
	check(t, err, nil)
	var c counters
	reader := c.reader(t)
	read := s.Run
	read.Scope.Boundary = "catalogue"
	check(t, conversation.Ask(ctx, read, reader, c.question("failed", "progress?")), capability.ErrUnavailable)
	q := c.question("next", "courses?")
	check(t, conversation.Ask(ctx, read, reader, q), nil)
	// Redelivery after switching tasks reuses the event key.
	read.Scope.RunID = "other-task"
	check(t, conversation.Ask(ctx, read, reader, q), checkpoint.ErrCompleted)
	check(t, conversation.Ask(ctx, read, reader, c.question("next", "progress?")), checkpoint.ErrConflict)
	check(t, conversation.Ask(ctx, read, reader, c.question("attempt", "yes")), agent.ErrNoRoute)
	if reviews != 1 || c != (counters{model: 3, profile: 1, accepted: 1}) {
		t.Fatal(reviews, c)
	}
	after, err := gate.Inspect(ctx)
	check(t, err, nil)
	if after != pending || after.Status != interrupt.Waiting {
		t.Fatal(after)
	}
	decided, err := gate.Decide(ctx, pending.Ticket, interrupt.Approve)
	check(t, err, nil)
	if decided.Status != interrupt.Approved {
		t.Fatal(decided)
	}
}

func TestQuestionWhileDraftIsLeased(t *testing.T) {
	ctx, s, d := setup(t)
	first, err := s.Start(ctx, d)
	check(t, err, nil)
	var c counters
	reader := c.reader(t)
	q := c.question("q", "courses?")
	q.Recovery = &agent.Recovery{Policy: resilience.Policy{MaxAttempts: 1, AttemptTimeout: time.Second, Budget: 2 * time.Second}, Lookup: func(context.Context, agent.Operation) (agent.Receipt, error) {
		t.Fatal("lookup")
		return agent.Receipt{}, nil
	}}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	staging, release := make(chan struct{}), make(chan struct{})
	s.Stage = func(ctx context.Context, _ conversation.Edit) (conversation.Draft, error) {
		close(staging)
		select {
		case <-ctx.Done():
			return conversation.Draft{}, ctx.Err()
		case <-release:
			return conversation.Draft{Ref: "v2", Missing: []string{"goal"}}, nil
		}
	}
	var result conversation.Snapshot
	done := make(chan error, 1)
	go func() {
		var stageErr error
		result, stageErr = s.Respond(ctx, conversation.Turn{ID: "answer", Kind: conversation.Answer, Ticket: first.Ticket, Fields: []string{"topic"}})
		done <- stageErr
	}()
	select {
	case <-staging:
	case err := <-done:
		t.Fatalf("edit ended before staging: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err = s.Resume(ctx)
	check(t, err, checkpoint.ErrBusy)
	check(t, conversation.Ask(ctx, s.Run, reader, q), nil)
	close(release)
	check(t, <-done, nil)
	if result.Field != "goal" || c.accepted != 1 {
		t.Fatal(result, c)
	}
	check(t, conversation.Ask(ctx, s.Run, reader, q), checkpoint.ErrCompleted)
	after, err := s.Resume(ctx)
	check(t, err, nil)
	if after != result || c.model != 1 {
		t.Fatal(after, c)
	}
}

func TestQuestionChecksAccessBeforeReadAndAcceptance(t *testing.T) {
	ctx, s, d := setup(t)
	first, err := s.Start(ctx, d)
	check(t, err, nil)
	var c counters
	reader := c.reader(t)
	q := c.question("q", "courses?")
	check(t, conversation.Ask(context.Background(), s.Run, reader, q), denied)
	bad := q
	bad.Authorize = nil
	check(t, conversation.Ask(ctx, s.Run, reader, bad), conversation.ErrInvalid)
	if c.model != 0 {
		t.Fatal(c)
	}
	calls := 0
	q.Authorize = func(ctx context.Context, a conversation.Access) error {
		calls++
		if a.Kind != conversation.Question || a.EventID != q.ID || a.Scope.Thread != s.Run.Scope.Thread || a.Scope.RunID == s.Run.Scope.RunID {
			t.Fatal(a)
		}
		if calls > 1 {
			return denied
		}
		return authorize(ctx, a)
	}
	check(t, conversation.Ask(ctx, s.Run, reader, q), denied)
	if calls != 2 || c.accepted != 0 {
		t.Fatal(calls, c)
	}
	after, err := s.Resume(ctx)
	check(t, err, nil)
	if first != after {
		t.Fatal(after)
	}
}
