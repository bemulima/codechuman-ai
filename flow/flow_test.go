package flow_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bemulima/codechuman-ai/flow"
)

const sample = `{
 "code":"items","version":1,"intent":"items.list","entry":"fetch",
 "steps":[
  {"id":"fetch","kind":"read","action":"items.list","next":{"ok":"check"}},
  {"id":"check","kind":"guard","action":"reply.present","next":{"true":"send","false":"stop"}},
  {"id":"send","kind":"respond","next":{"ok":"end"}},
  {"id":"end","kind":"end"},
  {"id":"stop","kind":"cancel"}
 ]}`

func mustCompile(t *testing.T, raw string) flow.Program {
	t.Helper()
	p, err := flow.Compile([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRef(t *testing.T) {
	p := mustCompile(t, sample)
	same := mustCompile(t, strings.Replace(sample, `"code":"items","version":1`, `"version":1, "code":"items"`, 1))
	next := mustCompile(t, strings.Replace(sample, `"version":1`, `"version":2`, 1))
	if p.Ref() != same.Ref() || p.Ref().Digest == next.Ref().Digest || len(p.Ref().Digest) != 64 || p.Intent() != "items.list" {
		t.Fatal("unstable identity")
	}
}

func TestRejectInvalid(t *testing.T) {
	for name, change := range map[string][2]string{
		"version":              {`"version":1`, `"version":0`},
		"unknown":              {`"version":1`, `"version":1,"url":"x"`},
		"duplicate":            {`"version":1`, `"version":1,"versio\u006e":2`},
		"capitalized":          {`"version"`, `"Version"`},
		"nested":               {`"ok":"check"`, `"ok":"end","ok":"check"`},
		"nested-unknown":       {`"id":"fetch"`, `"id":"fetch","extra":0`},
		"null":                 {`"kind":"end"`, `"kind":"end","next":null`},
		"duplicate-id":         {`"id":"stop"`, `"id":"end"`},
		"handler-substitution": {`"action":"items.list"`, `"action":"items.delete"`},
		"invalid-kind":         {`"kind":"read"`, `"kind":"write"`},
		"extra-edge":           {`"ok":"check"`, `"ok":"check","other":"end"`},
		"invalid-guard":        {`"reply.present"`, `"always"`},
		"bad-start":            {`"entry":"fetch"`, `"entry":"check"`},
		"cycle":                {`"false":"stop"`, `"false":"check"`},
		"missing-step":         {`"false":"stop"`, `"false":"bad"`},
		"unreachable":          {`"false":"stop"`, `"false":"send"`},
		"skip-reply":           {`"false":"stop"`, `"false":"end"`},
		"trailing":             {`]}`, `]} {}`},
		"no-success":           {`"kind":"end"`, `"kind":"fail"`},
	} {
		t.Run(name, func(t *testing.T) {
			raw := strings.Replace(sample, change[0], change[1], 1)
			if raw == sample {
				t.Fatal("invalid fixture")
			}
			if _, err := flow.Compile([]byte(raw)); !errors.Is(err, flow.ErrInvalid) {
				t.Fatalf("got %v", err)
			}
		})
	}
	for _, raw := range []string{"", "[", strings.Repeat("x", flow.MaxBytes+1), sample + string([]byte{0xff})} {
		if _, err := flow.Compile([]byte(raw)); !errors.Is(err, flow.ErrInvalid) {
			t.Fatal(err)
		}
	}
}

func TestRead(t *testing.T) {
	p := mustCompile(t, sample)
	sourceError := errors.New("source error")
	for _, tc := range []struct {
		name          string
		reply         flow.Reply
		failure, want error
		path          []string
	}{
		{"ok", flow.Reply{Body: "data", Reason: "listed"}, nil, nil, []string{"fetch/ok", "check/true", "send/ok", "end/end"}},
		{"empty", flow.Reply{Body: " ", Reason: "listed"}, nil, flow.ErrStopped, []string{"fetch/ok", "check/false", "stop/cancel"}},
		{"no-reason", flow.Reply{Body: "data"}, nil, flow.ErrStopped, []string{"fetch/ok", "check/false", "stop/cancel"}},
		{"failed", flow.Reply{Body: "partial", Reason: "listed"}, sourceError, sourceError, []string{"fetch/error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var trace []string
			calls := 0
			reply, err := p.RunRead(context.Background(), func(_ context.Context, action string) (flow.Reply, error) {
				calls++
				if action != "items.list" {
					t.Fatal(action)
				}
				return tc.reply, tc.failure
			}, func(ev flow.Transition) {
				if ev.Ref != p.Ref() {
					t.Fatal(ev)
				}
				trace = append(trace, ev.Step+"/"+ev.Outcome)
			})
			if calls != 1 || !slices.Equal(tc.path, trace) || !errors.Is(err, tc.want) {
				t.Fatal(calls, trace, err)
			}
			if err != nil && reply != (flow.Reply{}) || err == nil && reply != tc.reply {
				t.Fatal(reply)
			}
		})
	}
}

func TestCanceled(t *testing.T) {
	p := mustCompile(t, sample)
	for _, before := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		if before {
			cancel()
		}
		got, err := p.RunRead(ctx, func(context.Context, string) (flow.Reply, error) {
			if before {
				t.Fatal("read after cancellation")
			}
			cancel()
			return flow.Reply{Body: "private", Reason: "listed"}, nil
		}, nil)
		cancel()
		if got != (flow.Reply{}) || !errors.Is(err, context.Canceled) {
			t.Fatal(got, err)
		}
	}
}

func TestBound(t *testing.T) {
	for _, n := range []int{flow.MaxSteps, flow.MaxSteps + 1} {
		var guards strings.Builder
		for i := 1; i <= n-5; i++ {
			next := fmt.Sprintf("g%d", i+1)
			if i == n-5 {
				next = "check"
			}
			fmt.Fprintf(&guards, `{"id":"g%d","kind":"guard","action":"reply.present","next":{"true":"%s","false":"stop"}},`, i, next)
		}
		raw := strings.Replace(sample, `"ok":"check"`, `"ok":"g1"`, 1)
		raw = strings.Replace(raw, `{"id":"check"`, guards.String()+`{"id":"check"`, 1)
		_, err := flow.Compile([]byte(raw))
		if (err == nil) != (n == flow.MaxSteps) {
			t.Fatalf("steps=%d err=%v", n, err)
		}
	}
}

func TestCancellationDuringTrace(t *testing.T) {
	p := mustCompile(t, sample)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reply, err := p.RunRead(ctx, func(context.Context, string) (flow.Reply, error) {
		return flow.Reply{Body: "data", Reason: "listed"}, nil
	}, func(ev flow.Transition) {
		if ev.Kind == "end" {
			cancel()
		}
	})
	if reply != (flow.Reply{}) || !errors.Is(err, context.Canceled) {
		t.Fatal(reply, err)
	}
}

func FuzzCompile(f *testing.F) {
	f.Add([]byte(sample))
	f.Add([]byte(`{"version":1,"version":2}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		p, err := flow.Compile(raw)
		if err != nil {
			return
		}
		count := 0
		_, _ = p.RunRead(context.Background(), func(_ context.Context, op string) (flow.Reply, error) {
			count++
			if op != p.Intent() {
				t.Fatalf("unexpected action %q", op)
			}
			return flow.Reply{Body: "verified", Reason: "ok"}, nil
		}, nil)
		if count != 1 {
			t.Fatalf("got %d reads", count)
		}
	})
}
