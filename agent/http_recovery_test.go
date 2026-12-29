package agent_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/model/chatcompletions"
	"github.com/bemulima/codechuman-ai/resilience"
)

type faultTransport func(*http.Request) (*http.Response, error)

func (f faultTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHTTPFailuresRequireProofBeforeAnotherCall(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		verdict       agent.Outcome
		want          error
		calls, checks int
	}{
		{"429 with proof", 429, agent.NotApplied, nil, 2, 1},
		{"503 with no proof", 503, agent.Unknown, checkpoint.ErrUncertain, 1, 1},
		{"503 with committed choice", 503, agent.Applied, nil, 1, 1},
		{"503 exhausted", 503, agent.NotApplied, resilience.ErrExhausted, 3, 3},
		{"no credits", 402, agent.NotApplied, model.ErrRejected, 1, 0},
		{"bad JSON", 200, agent.NotApplied, model.ErrResponse, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, checks := 0, 0
			var key string
			var reads, accepted atomic.Int32
			g, err := chatcompletions.New("https://provider.invalid/v1/chat/completions", "demo", "", faultTransport(func(req *http.Request) (*http.Response, error) {
				_ = req.Body.Close()
				n++
				op := current(t, req.Context(), "selecting")
				if n == 1 {
					key = op.Key()
				}
				if op.Key() != key || op.Attempt != n {
					t.Fatal(op)
				}
				status, body := tc.status, "invalid"
				if n > 1 && tc.status == 429 {
					status = 200
					body = `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"menu.read"}}]}`
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			cfg, c := setup(t, g, &reads)
			a, err := agent.New(cfg, c)
			if err != nil {
				t.Fatal(err)
			}
			r := recovery(func(ctx context.Context, op agent.Operation) (agent.Receipt, error) {
				checks++
				receipt := agent.Receipt{Operation: op, Outcome: tc.verdict}
				if tc.verdict == agent.Applied {
					receipt.Intent = "menu.read"
				}
				return receipt, nil
			})
			err = a.ProcessWithRecovery(context.Background(), execution(), request(&accepted), r)
			if !errors.Is(err, tc.want) || n != tc.calls || checks != tc.checks {
				t.Fatal(err, n, checks)
			}
			if (tc.want == nil) != (accepted.Load() == 1) {
				t.Fatal(accepted.Load())
			}
		})
	}
}
