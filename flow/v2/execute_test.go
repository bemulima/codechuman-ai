package flowv2_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/budget"
	"github.com/bemulima/codechuman-ai/capability"
	v2 "github.com/bemulima/codechuman-ai/flow/v2"
)

func parcelConfig() v2.Config {
	status := v2.Input{Action: "order.status", Field: "status", Type: v2.String}
	allow := func(context.Context, v2.Values) error { return nil }
	return v2.Config{
		Timeout: time.Second, AttemptTimeout: 500 * time.Millisecond, MaxReads: 2,
		Reads: map[string]v2.Read{
			"order.status": {Output: v2.Fields{"status": v2.String, "tracking": v2.Int}, Authorize: allow,
				Execute: func(context.Context, v2.Values) (v2.Values, error) {
					return v2.Values{"status": "paid", "tracking": int64(42)}, nil
				}},
			"parcel.status": {Optional: true, Inputs: v2.Inputs{"number": {Action: "order.status", Field: "tracking", Type: v2.Int}}, Output: v2.Fields{"eta": v2.String}, Authorize: allow,
				Execute: func(_ context.Context, v v2.Values) (v2.Values, error) {
					if len(v) != 1 || v["number"] != int64(42) {
						return nil, errors.New("bad projection")
					}
					return v2.Values{"eta": "Friday"}, nil
				}},
		},
		Assets: v2.Assets{Version: 3, Locale: "en",
			Templates: map[string]v2.Template{
				"order.basic": {Text: "Order {status}", Inputs: v2.Inputs{"status": status}},
				"order.full":  {Text: "Order {status}. Delivery {eta}", Inputs: v2.Inputs{"status": status, "eta": {Action: "parcel.status", Field: "eta", Type: v2.String}}},
			},
			Prompts: map[string]v2.Prompt{
				"order.welcome": {Template: "order.full", System: "Greet briefly", Fields: []string{"status"}, Tokens: 100, Approve: func(s string) bool { return s == "Welcome!" }},
			}},
	}
}

func ExampleEngine_Execute() {
	doc, err := os.ReadFile("testdata/parcel.yaml")
	if err != nil {
		panic(err)
	}
	plan, err := v2.Compile(doc)
	if err != nil {
		panic(err)
	}
	engine, err := plan.Prepare(parcelConfig())
	if err != nil {
		panic(err)
	}
	result, err := engine.Execute(context.Background(), budget.Attempt{})
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Body)
	// Output: Order paid. Delivery Friday
}

func engine(t *testing.T, c v2.Config) *v2.Engine {
	t.Helper()
	e, err := compile(t, fixture(t, "parcel.yaml")).Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestReadPaths(t *testing.T) {
	denied := errors.New("denied")
	for _, test := range []struct {
		name             string
		auth, read, want error
		body             string
		reads            int
	}{
		{"success", nil, nil, nil, "Order paid. Delivery Friday", 2},
		{"skip", nil, nil, nil, "Order paid", 1},
		{"optional", nil, fmt.Errorf("offline: %w", capability.ErrUnavailable), nil, "Order paid", 2},
		{"denied", denied, nil, denied, "", 1},
		{"auth outage", capability.ErrUnavailable, nil, capability.ErrUnavailable, "", 1},
		{"combined", nil, errors.Join(denied, capability.ErrUnavailable), denied, "", 2},
		{"timeout", nil, context.DeadlineExceeded, context.DeadlineExceeded, "", 2},
		{"canceled", nil, context.Canceled, context.Canceled, "", 2},
		{"empty", nil, nil, v2.ErrMissing, "", 2},
		{"malformed", nil, nil, v2.ErrInvalid, "", 2},
		{"budget", nil, nil, budget.ErrLimit, "", 1},
		{"required", nil, nil, capability.ErrUnavailable, "", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := parcelConfig()
			first, second := c.Reads["order.status"], c.Reads["parcel.status"]
			auth, calls := 0, 0
			if test.name == "budget" {
				c.MaxReads = 1
			}
			get := first.Execute
			first.Execute = func(ctx context.Context, v v2.Values) (v2.Values, error) {
				if test.name == "required" {
					return nil, capability.ErrUnavailable
				}
				if test.name == "skip" {
					return v2.Values{"status": "paid"}, nil
				}
				return get(ctx, v)
			}
			second.Authorize = func(_ context.Context, v v2.Values) error {
				auth++
				if v["number"] != int64(42) {
					t.Fatal(v)
				}
				delete(v, "number")
				return test.auth
			}
			deliver := second.Execute
			second.Execute = func(ctx context.Context, v v2.Values) (v2.Values, error) {
				calls++
				if test.read != nil {
					return v2.Values{"eta": "discard"}, test.read
				}
				switch test.name {
				case "empty":
					return v2.Values{}, nil
				case "malformed":
					return v2.Values{"eta": false}, nil
				}
				return deliver(ctx, v)
			}
			c.Reads["order.status"], c.Reads["parcel.status"] = first, second
			out, err := engine(t, c).Execute(context.Background(), budget.Attempt{})
			if !errors.Is(err, test.want) || out.Reads != test.reads || out.Body != test.body || out.ModelCalls != 0 || calls != test.reads-1 {
				t.Fatal(out, err, calls)
			}
			if (auth == 1) != (test.reads == 2 || test.auth != nil) {
				t.Fatal(auth)
			}
			if test.name == "optional" && out.Transitions[2].To != "basic" {
				t.Fatal(out)
			}
		})
	}
}

func TestPrepareRejectsUnsafeBindings(t *testing.T) {
	doc := fixture(t, "parcel.yaml")
	for _, pair := range [][2]string{
		{"number: order.tracking", "number: order.status"},
		{"number: order.tracking", "number: parcel.eta"},
		{"parcel.status", "parcel.write"},
		{"on_unavailable: basic", "on_unavailable: full"},
		{"template: order.full", "template: unknown"},
		{"prompt: order.welcome", "prompt: unknown"},
		{"template: order.full", "other: ignored"},
		{"template: order.full", "template: order.full, gateway: arbitrary"},
		{"order.basic, inputs: {status: order.status}", "order.basic, inputs: {status: parcel.eta}"},
		{"action: parcel.status", "action: parcel.status, permissions: all"},
	} {
		p, err := v2.Compile([]byte(strings.Replace(doc, pair[0], pair[1], 1)))
		if err == nil {
			_, err = p.Prepare(parcelConfig())
		}
		if !errors.Is(err, v2.ErrInvalid) {
			t.Fatal(pair, err)
		}
	}
	p := compile(t, doc)
	for _, kind := range []string{"access", "policy", "projection", "prompt", "placeholder", "type", "origin", "template"} {
		c := parcelConfig()
		op := c.Reads["order.status"]
		prompt := c.Assets.Prompts["order.welcome"]
		tmp := c.Assets.Templates["order.full"]
		switch kind {
		case "access":
			op.Authorize = nil
		case "policy":
			c.AttemptTimeout = 0
		case "projection":
			prompt.Fields = []string{"tracking"}
		case "prompt":
			prompt.Approve = nil
		case "placeholder":
			tmp.Text = "{tracking}"
		case "type":
			op.Output["tracking"] = v2.Bool
		case "origin":
			tmp.Inputs["eta"] = tmp.Inputs["status"]
		case "template":
			tmp.Text = ""
		}
		c.Reads["order.status"] = op
		c.Assets.Prompts["order.welcome"] = prompt
		c.Assets.Templates["order.full"] = tmp
		if _, e := p.Prepare(c); !errors.Is(e, v2.ErrInvalid) {
			t.Fatal(kind, e)
		}
	}
}

// The configuration must not downgrade a required source to optional.
// Even for an optional source, its result is absent from the outage path.
func TestOutageCannotGrantAccess(t *testing.T) {
	doc := fixture(t, "parcel.yaml")
	c := parcelConfig()
	op := c.Reads["parcel.status"]
	op.Optional = false
	c.Reads["parcel.status"] = op
	if _, err := compile(t, doc).Prepare(c); !errors.Is(err, v2.ErrInvalid) {
		t.Fatal(err)
	}
	bad := strings.Replace(doc, "on_unavailable: basic", "on_unavailable: leak", 1) +
		"  leak: {kind: response, template: order.full, inputs: {status: order.status, eta: parcel.eta}}\n"
	if _, err := compile(t, bad).Prepare(parcelConfig()); !errors.Is(err, v2.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestIndependentOutageAndDeadline(t *testing.T) {
	c := parcelConfig()
	op := c.Reads["order.status"]
	op.Execute = func(ctx context.Context, _ v2.Values) (v2.Values, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	c.Reads["order.status"] = op
	c.AttemptTimeout = 10 * time.Millisecond
	for _, total := range []time.Duration{10 * time.Millisecond, time.Second} {
		c.Timeout = total
		out, err := engine(t, c).Execute(context.Background(), budget.Attempt{})
		if !errors.Is(err, context.DeadlineExceeded) || out.Reads != 1 || out.Body != "" {
			t.Fatal(out, err)
		}
	}
	// A separate plan with no external reads is independent of the order source.
	doc := "format: flow.v2\ncode: help\nversion: 1\ntrigger: {button: help}\nentry: show\nmax_steps: 1\nsteps:\n  show: {kind: response, template: help}\n"
	c.Assets.Templates["help"] = v2.Template{Text: "Help"}
	c.MaxReads = 0
	e, err := compile(t, doc).Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.Execute(context.Background(), budget.Attempt{})
	if err != nil || out.Reads != 0 || out.Body != "Help" {
		t.Fatal(out, err)
	}
}
