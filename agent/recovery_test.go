package agent_test

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

func recovery(lookup func(context.Context, agent.Operation) (agent.Receipt, error)) agent.Recovery {
	return agent.Recovery{Policy: resilience.Policy{MaxAttempts: 3, AttemptTimeout: time.Second,
		Budget: 2 * time.Second, Backoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond}, Lookup: lookup}
}

func testAgent(t *testing.T, fn model.Func, reads *atomic.Int32) *agent.Agent[string] {
	t.Helper()
	cfg, c := setup(t, fn, reads)
	a, err := agent.New(cfg, c)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func current(t *testing.T, ctx context.Context, stage string) agent.Operation {
	t.Helper()
	op, ok := agent.CurrentOperation(ctx)
	if !ok || op.Stage != stage || op.Attempt < 1 || !op.Binding.Valid() {
		t.Fatal(op)
	}
	return op
}

func TestReceiptsRecoverBothLostReplies(t *testing.T) {
	var reads atomic.Int32
	var events []agent.Attempt
	owned := make(map[string]agent.Receipt)
	a := testAgent(t, func(ctx context.Context, _ model.Request) (string, error) {
		op := current(t, ctx, "selecting")
		owned[op.Key()] = agent.Receipt{Operation: op, Outcome: agent.Applied, Intent: "menu.read"}
		return "", model.ErrUnavailable
	}, &reads)
	turn := request(&reads)
	turn.Accept = func(ctx context.Context, _ flow.Reply) error {
		op := current(t, ctx, "accepting")
		if op.Intent != "menu.read" || len(op.ReplyDigest) != 64 {
			t.Fatal(op)
		}
		owned[op.Key()] = agent.Receipt{Operation: op, Outcome: agent.Applied}
		return errors.New("owner acknowledgement lost")
	}
	r := recovery(func(ctx context.Context, op agent.Operation) (agent.Receipt, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded lookup")
		}
		return owned[op.Key()], nil
	})
	r.Trace = func(e agent.Attempt) { events = append(events, e) }
	run := execution()
	if err := a.ProcessWithRecovery(context.Background(), run, turn, r); err != nil {
		t.Fatal(err)
	}
	if err := a.ProcessWithRecovery(context.Background(), run, turn, r); !errors.Is(err, checkpoint.ErrCompleted) {
		t.Fatal(err)
	}
	want := []agent.Attempt{{"selecting", 1}, {"receipt", 1}, {"read", 1}, {"accepting", 1}, {"receipt", 1}}
	if !reflect.DeepEqual(events, want) || reads.Load() != 1 || len(owned) != 2 {
		t.Fatal(events, reads.Load(), owned)
	}
}

func TestRetryRequiresTransientAndVerifiedAbsence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failure  error
		want     error
		attempts int
	}{
		{"transient", model.ErrUnavailable, nil, 2},
		{"permanent", model.ErrRejected, model.ErrRejected, 1},
		{"malformed", model.ErrResponse, model.ErrResponse, 1},
		{"cancelled", context.Canceled, agent.ErrNotApplied, 1},
		{"ambiguous", errors.Join(denied, model.ErrUnavailable), agent.ErrNotApplied, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, accepted atomic.Int32
			var key string
			n, checks := 0, 0
			a := testAgent(t, func(ctx context.Context, _ model.Request) (string, error) {
				n++
				op := current(t, ctx, "selecting")
				if n == 1 {
					key = op.Key()
					return "", tc.failure
				}
				if op.Key() != key || op.Attempt != 2 || checks != 1 {
					t.Fatal(op, n, checks)
				}
				return "menu.read", nil
			}, &reads)
			r := recovery(func(_ context.Context, op agent.Operation) (agent.Receipt, error) {
				checks++
				return agent.Receipt{Outcome: agent.NotApplied, Operation: op}, nil
			})
			err := a.ProcessWithRecovery(context.Background(), execution(), request(&accepted), r)
			if !errors.Is(err, tc.want) || n != tc.attempts {
				t.Fatal(err, n)
			}
			if tc.want != nil && accepted.Load() != 0 {
				t.Fatal("unexpected acceptance")
			}
		})
	}
}

func TestLookupFailsClosedAndBudgetSurvivesResume(t *testing.T) {
	for _, mode := range []string{"pending", "different-run", "wrong-phase", "wrong-attempt", "unlisted", "provider-error"} {
		t.Run(mode, func(t *testing.T) {
			var reads, accepted atomic.Int32
			generations, checks := 0, 0
			fn := model.Func(func(context.Context, model.Request) (string, error) { generations++; return "", model.ErrUnavailable })
			r := recovery(func(_ context.Context, op agent.Operation) (agent.Receipt, error) {
				checks++
				got := agent.Receipt{Operation: op, Outcome: agent.Applied, Intent: "menu.read"}
				switch mode {
				case "pending":
					return agent.Receipt{}, nil
				case "different-run":
					got.Operation.Binding.Key = "other"
				case "wrong-phase":
					got.Operation.Stage = "accepting"
				case "wrong-attempt":
					got.Operation.Attempt++
				case "unlisted":
					got.Intent = "profile.read"
				case "provider-error":
					return got, resilience.ErrUnavailable
				}
				return got, nil
			})
			run := execution()
			for i := 0; i <= r.Policy.MaxAttempts; i++ {
				a := testAgent(t, fn, &reads)
				err := a.ProcessWithRecovery(context.Background(), run, request(&accepted), r)
				if !errors.Is(err, checkpoint.ErrUncertain) {
					t.Fatal(i, err)
				}
				if i == r.Policy.MaxAttempts && !errors.Is(err, resilience.ErrExhausted) {
					t.Fatal(err)
				}
			}
			if generations != 1 || checks != r.Policy.MaxAttempts || reads.Load() != 0 || accepted.Load() != 0 {
				t.Fatal(generations, checks, reads.Load())
			}
			r.Policy.MaxAttempts++
			if err := testAgent(t, fn, &reads).ProcessWithRecovery(context.Background(), run, request(&accepted), r); !errors.Is(err, checkpoint.ErrConflict) {
				t.Fatal(err)
			}
		})
	}
}

func TestRetryAcceptanceRequiresSameReplyAndLiveAccess(t *testing.T) {
	for _, mode := range []string{"same", "changed", "denied", "lost-ack"} {
		t.Run(mode, func(t *testing.T) {
			var unused atomic.Int32
			generations, auth, reads, accepts := 0, 0, 0, 0
			cfg, c := setup(t, model.Func(func(context.Context, model.Request) (string, error) {
				generations++
				return "menu.read", nil
			}), &unused)
			reg, err := capability.New(capability.Read[string]{Name: "menu.read", Authorize: func(context.Context, string) error {
				auth++
				if mode == "denied" && auth == 2 {
					return denied
				}
				return nil
			}, Execute: func(context.Context, string, capability.Availability) (flow.Reply, error) {
				reads++
				body := "original"
				if mode == "changed" && reads == 2 {
					body = "changed"
				}
				return flow.Reply{Body: body, Reason: "ok"}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			c.Reads = reg
			a, err := agent.New(cfg, c)
			if err != nil {
				t.Fatal(err)
			}
			var first agent.Operation
			turn := request(&unused)
			turn.Accept = func(ctx context.Context, _ flow.Reply) error {
				accepts++
				op := current(t, ctx, "accepting")
				if accepts == 1 {
					first = op
					return context.DeadlineExceeded
				}
				if op.Key() != first.Key() || op.Attempt != 2 || op.ReplyDigest != first.ReplyDigest {
					t.Fatal(op)
				}
				return nil
			}
			r := recovery(func(_ context.Context, op agent.Operation) (agent.Receipt, error) {
				if op != first {
					t.Fatal(op)
				}
				got := agent.Receipt{Operation: op, Outcome: agent.NotApplied}
				if mode == "lost-ack" {
					got.Outcome = agent.Applied
				}
				return got, nil
			})
			err = a.ProcessWithRecovery(context.Background(), execution(), turn, r)
			want, wantAccepts, wantChecks := error(nil), 1, 2
			switch mode {
			case "same":
				wantAccepts = 2
			case "denied":
				want = denied
			case "changed":
				want = checkpoint.ErrConflict
			case "lost-ack":
				wantChecks = 1
			}
			if !errors.Is(err, want) || auth != wantChecks || accepts != wantAccepts || generations != 1 {
				t.Fatal(err, auth, accepts, generations)
			}
		})
	}
}

func TestUpgradePendingProcessWithoutRedispatch(t *testing.T) {
	for _, stage := range []string{"selecting", "accepting"} {
		t.Run(stage, func(t *testing.T) {
			ctx := context.Background()
			var reads, accepted atomic.Int32
			generations := 0
			a := testAgent(t, func(context.Context, model.Request) (string, error) {
				generations++
				if stage == "selecting" {
					return "", model.ErrUnavailable
				}
				return "menu.read", nil
			}, &reads)
			run := execution()
			turn := request(&accepted)
			if stage == "accepting" {
				turn.Accept = func(context.Context, flow.Reply) error { accepted.Add(1); return errors.New("receipt lost") }
			}
			if err := a.Process(ctx, run, turn); !errors.Is(err, checkpoint.ErrUncertain) {
				t.Fatal(err)
			}
			r := recovery(func(_ context.Context, op agent.Operation) (agent.Receipt, error) {
				if op.Stage != stage {
					t.Fatal(op)
				}
				receipt := agent.Receipt{Operation: op, Outcome: agent.Applied}
				if stage == "selecting" {
					receipt.Intent = "menu.read"
				}
				return receipt, nil
			})
			if err := a.ProcessWithRecovery(ctx, run, turn, r); err != nil {
				t.Fatal(err)
			}
			if generations != 1 || reads.Load() != 1 || accepted.Load() != 1 {
				t.Fatal(generations, reads.Load(), accepted.Load())
			}
		})
	}
}

func TestReadBudgetIsDurable(t *testing.T) {
	var unused atomic.Int32
	modelCalls, reads := 0, 0
	cfg, c := setup(t, model.Func(func(context.Context, model.Request) (string, error) {
		modelCalls++
		return "menu.read", nil
	}), &unused)
	reg, err := capability.New(capability.Read[string]{Name: "menu.read",
		Authorize: func(context.Context, string) error { return nil },
		Execute: func(context.Context, string, capability.Availability) (flow.Reply, error) {
			reads++
			return flow.Reply{}, capability.ErrUnavailable
		}})
	if err != nil {
		t.Fatal(err)
	}
	c.Reads = reg
	run := execution()
	r := recovery(func(context.Context, agent.Operation) (agent.Receipt, error) {
		t.Fatal("read errors need no write receipt")
		return agent.Receipt{}, nil
	})
	for range 3 {
		a, err := agent.New(cfg, c)
		if err != nil {
			t.Fatal(err)
		}
		err = a.ProcessWithRecovery(context.Background(), run, request(&unused), r)
		if !errors.Is(err, resilience.ErrExhausted) {
			t.Fatal(err)
		}
	}
	if reads != 3 || modelCalls != 1 || unused.Load() != 0 {
		t.Fatal(reads, modelCalls, unused.Load())
	}
}

func TestInvalidRecoveryConfigAndScopeDrift(t *testing.T) {
	var reads, accepted atomic.Int32
	generations, checks := 0, 0
	a := testAgent(t, func(context.Context, model.Request) (string, error) { generations++; return "", model.ErrUnavailable }, &reads)
	run := execution()
	turn := request(&accepted)
	r := recovery(func(context.Context, agent.Operation) (agent.Receipt, error) { checks++; return agent.Receipt{}, nil })
	bad := r
	bad.Policy.Budget = run.TTL
	ctx := context.Background()
	for _, invalid := range []agent.Recovery{{}, bad} {
		if err := a.ProcessWithRecovery(ctx, run, turn, invalid); err != resilience.ErrInvalid {
			t.Fatal(err)
		}
	}
	if err := a.ProcessWithRecovery(ctx, run, turn, r); !errors.Is(err, checkpoint.ErrUncertain) {
		t.Fatal(err)
	}
	run.Scope.Boundary = "changed"
	if err := a.ProcessWithRecovery(ctx, run, turn, r); !errors.Is(err, checkpoint.ErrConflict) {
		t.Fatal(err)
	}
	if checks != 1 || generations != 1 || reads.Load() != 0 || accepted.Load() != 0 {
		t.Fatal(checks, generations)
	}
}
