package subgraph_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	sg "github.com/bemulima/codechuman-ai/subgraph"
)

func root() sg.Parent {
	return sg.Parent{ID: "run1", Code: "order", Actor: "assistant", Tenant: "shop", Subject: "alex", Scope: "cart@4", Release: 7}
}

func TestBinding(t *testing.T) {
	ctx := context.Background()
	calls := 0
	c := sg.Contract[string, int]{Code: "estimate", Version: 1, Run: func(_ context.Context, i sg.Invocation, in string) (int, error) {
		calls++
		if i.Pin.Code != "estimate" || i.Pin.Path != "order" || i.AsParent().ID != i.Pin.ID {
			t.Fatal(i.Pin)
		}
		return len(in), nil
	}}
	p := root()
	pin, err := sg.Prepare(ctx, p, "quote", c, "private input")
	if err != nil || calls != 0 {
		t.Fatal(pin, err)
	}
	encoded, err := json.Marshal(pin)
	if err != nil || strings.Contains(string(encoded), "private input") || strings.Contains(string(encoded), p.Subject) {
		t.Fatal(string(encoded), err)
	}
	var stored sg.Pin
	if err = json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	changed, err := sg.Prepare(ctx, p, "quote", c, "updated")
	if err != nil || changed.ID != pin.ID || changed.InputDigest == pin.InputDigest {
		t.Fatal(changed, err)
	}
	for _, field := range []func(*sg.Parent){
		func(p *sg.Parent) { p.Tenant = "other" },
		func(p *sg.Parent) { p.Subject = "other" },
		func(p *sg.Parent) { p.Actor = "other" },
		func(p *sg.Parent) { p.Scope = "cart@5" },
		func(p *sg.Parent) { p.ID = "run2" },
		func(p *sg.Parent) { p.Release++ },
		func(p *sg.Parent) { p.Code = "other" },
	} {
		other := p
		field(&other)
		if _, err := sg.Resume(ctx, other, "quote", c, "private input", stored); !errors.Is(err, sg.ErrConflict) {
			t.Fatal(other, err)
		}
	}
	for _, mutate := range []func(*sg.Pin){
		func(p *sg.Pin) { p.Version++ }, func(p *sg.Pin) { p.InputDigest = "bad" }, func(p *sg.Pin) { p.ScopeDigest = "bad" },
		func(p *sg.Pin) { p.Step = "other" }, func(p *sg.Pin) { p.Path = "top/order" }, func(p *sg.Pin) { p.Code = "pay" },
	} {
		bad := stored
		mutate(&bad)
		if _, err := sg.Resume(ctx, p, "quote", c, "private input", bad); !errors.Is(err, sg.ErrConflict) {
			t.Fatal(bad, err)
		}
	}
	if _, err = sg.Resume(ctx, p, "quote", c, "changed", stored); !errors.Is(err, sg.ErrConflict) {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("mismatch reached handler")
	}
	if got, err := sg.Resume(ctx, p, "quote", c, "private input", stored); err != nil || got != len("private input") || calls != 1 {
		t.Fatal(got, err, calls)
	}
}

func TestRestoreNestedCall(t *testing.T) {
	var saved sg.Parent
	var outer sg.Contract[int, sg.Pin]
	inner := sg.Contract[int, string]{Code: "format", Version: 2, Run: func(ctx context.Context, i sg.Invocation, n int) (string, error) {
		if _, err := sg.Call(ctx, i.AsParent(), "again", outer, n); !errors.Is(err, sg.ErrConflict) {
			t.Fatal("recursive call", err)
		}
		return fmt.Sprint(n), nil
	}}
	outer = sg.Contract[int, sg.Pin]{Code: "summary", Version: 1, Run: func(ctx context.Context, i sg.Invocation, n int) (sg.Pin, error) {
		saved = i.AsParent()
		if _, err := sg.Call(ctx, root(), "wrong", inner, n); !errors.Is(err, sg.ErrConflict) {
			t.Fatal("parent substitution", err)
		}
		return sg.Prepare(ctx, saved, "format", inner, n)
	}}
	pin, err := sg.Call(context.Background(), root(), "show", outer, 42)
	if err != nil || pin.Path != "order/summary" {
		t.Fatal(pin, err)
	}
	out, err := sg.Resume(context.Background(), saved, "format", inner, 42, pin)
	if err != nil || out != "42" {
		t.Fatal(out, err)
	}
}

func TestDepthAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var next func(int) sg.Contract[int, int]
	next = func(n int) sg.Contract[int, int] {
		return sg.Contract[int, int]{Code: fmt.Sprintf("step%d", n), Version: 1, Run: func(ctx context.Context, i sg.Invocation, limit int) (int, error) {
			if n == limit {
				return n, nil
			}
			return sg.Call(ctx, i.AsParent(), "next", next(n+1), limit)
		}}
	}
	if n, err := sg.Call(ctx, root(), "start", next(1), sg.MaxDepth); n != sg.MaxDepth || err != nil {
		t.Fatal(n, err)
	}
	if _, err := sg.Call(ctx, root(), "start", next(1), sg.MaxDepth+1); !errors.Is(err, sg.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := sg.Prepare(ctx, sg.Parent{}, "start", next(1), 1); !errors.Is(err, sg.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := sg.Prepare(ctx, root(), "bad step", next(1), 1); !errors.Is(err, sg.ErrInvalid) {
		t.Fatal(err)
	}
	c := sg.Contract[int, int]{Code: "answer", Version: 1, Run: func(context.Context, sg.Invocation, int) (int, error) { cancel(); return 5, nil }}
	if n, err := sg.Call(ctx, root(), "start", c, 0); !errors.Is(err, context.Canceled) || n != 0 {
		t.Fatal(n, err)
	}
	if _, err := sg.Prepare(ctx, root(), "start", c, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
