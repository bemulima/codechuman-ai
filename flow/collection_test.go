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

const order = `{
 "code":"details","version":2,"intent":"order.next","entry":"size",
 "steps":[
 {"id":"size","kind":"guard","action":"size","next":{"true":"ask_size","false":"milk"}},
 {"id":"ask_size","kind":"collect","action":"size"},
 {"id":"milk","kind":"guard","action":"milk","next":{"true":"ask_milk","false":"done"}},
 {"id":"ask_milk","kind":"collect","action":"milk"},
 {"id":"done","kind":"end"}
 ]}`

func TestCollect(t *testing.T) {
	c, err := flow.CompileCollection([]byte(order), "milk", "size")
	if err != nil {
		t.Fatal(err)
	}
	if c.Ref().Version != 2 || c.Intent() != "order.next" {
		t.Fatal(c.Ref())
	}
	for _, tc := range []struct {
		missing []string
		want    string
		trace   []string
	}{
		{nil, "", []string{"false", "false", "end"}},
		{[]string{"milk"}, "milk", []string{"false", "true", "collect"}},
		{[]string{"size"}, "size", []string{"true", "collect"}},
		{[]string{"milk", "size"}, "size", []string{"true", "collect"}},
	} {
		var trace []string
		got, err := c.Next(context.Background(), tc.missing, func(ev flow.Transition) { trace = append(trace, ev.Outcome) })
		if err != nil || tc.want != got || !slices.Equal(tc.trace, trace) {
			t.Fatal(got, trace, err)
		}
	}
	for _, bad := range [][]string{{"extra"}, {"milk", "milk"}} {
		if _, e := c.Next(context.Background(), bad, nil); !errors.Is(e, flow.ErrInvalid) {
			t.Fatal(bad, e)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got, err := c.Next(ctx, []string{"milk"}, func(ev flow.Transition) {
		if ev.Kind == "collect" {
			cancel()
		}
	})
	if got != "" || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
}

func TestRejectInvalidCollection(t *testing.T) {
	for _, fields := range [][]string{nil, {"milk"}, {"size", "milk", "milk"}, {"size", "milk", "extra"}, make([]string, flow.MaxFields+1)} {
		if _, err := flow.CompileCollection([]byte(order), fields...); !errors.Is(err, flow.ErrInvalid) {
			t.Fatal(fields, err)
		}
	}
	for i, raw := range []string{
		sample,
		strings.Replace(order, `"action":"size"}`, `"action":"milk"}`, 1),
		strings.Replace(order, `"false":"done"`, `"false":"size"`, 1),
		strings.Replace(order, `"true":"ask_milk","false":"done"`, `"true":"done","false":"ask_milk"`, 1),
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			if _, err := flow.CompileCollection([]byte(raw), "size", "milk"); !errors.Is(err, flow.ErrInvalid) {
				t.Fatal(err)
			}
		})
	}
	if _, err := flow.Compile([]byte(order)); !errors.Is(err, flow.ErrInvalid) {
		t.Fatal("collection accepted as read")
	}
}
