package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestDefault(t *testing.T) {
	var out, diagnostics bytes.Buffer
	if status := run(context.Background(), nil, &out, &diagnostics); status != 0 || diagnostics.Len() != 0 {
		t.Fatal(status, diagnostics.String())
	}
	const want = `profile=down catalogue=up loyalty=down ack=both

Read           Outcome       Profile  Catalogue  Loyalty  Handler
progress.read  unavailable   2        0          0        0
course.search  ok            0        1          0        1
progress.read  circuit_open  0        0          0        0
menu.read      basic_menu    0        0          2        1

Order status: accepted, replay: completed
Model calls: 1, reply submissions: 1, receipt checks: 2
`
	if out.String() != want {
		t.Fatalf("got\n%s", out.String())
	}
}

func runJSON(t *testing.T, args ...string) report {
	t.Helper()
	var out, diagnostics bytes.Buffer
	if code := run(context.Background(), append(args, "-json"), &out, &diagnostics); code != 0 || diagnostics.Len() != 0 {
		t.Fatal(code, diagnostics.String())
	}
	var got report
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"event-1", "order-1", "Is my order ready?", "demo", "visit"} {
		if strings.Contains(out.String(), private) {
			t.Fatal("unexpected session data in report")
		}
	}
	return got
}

func TestIndependentReads(t *testing.T) {
	available := readResult{Intent: "progress.read", Outcome: "ok", Profile: 1, Handler: 1}
	cases := []struct {
		modes []string
		want  []readResult
	}{
		{[]string{"-profile=up", "-catalogue=down", "-loyalty=up"}, []readResult{
			available, {Intent: "course.search", Outcome: "unavailable", Catalogue: 2}, available,
			{Intent: "menu.read", Outcome: "rewards_menu", Loyalty: 1, Handler: 1},
		}},
		{[]string{"-profile=slow", "-catalogue=flaky", "-loyalty=denied"}, []readResult{
			{Intent: "progress.read", Outcome: "unavailable", Profile: 2},
			{Intent: "course.search", Outcome: "ok", Catalogue: 2, Handler: 1},
			{Intent: "progress.read", Outcome: "circuit_open"},
			{Intent: "menu.read", Outcome: "denied", Loyalty: 1},
		}},
		{[]string{"-profile=flaky", "-catalogue=denied", "-loyalty=slow"}, []readResult{
			{Intent: "progress.read", Outcome: "ok", Profile: 2, Handler: 1},
			{Intent: "course.search", Outcome: "denied", Catalogue: 1}, available,
			{Intent: "menu.read", Outcome: "basic_menu", Loyalty: 2, Handler: 1},
		}},
		{[]string{"-profile=denied", "-catalogue=up", "-loyalty=flaky"}, []readResult{
			{Intent: "progress.read", Outcome: "denied", Profile: 1},
			{Intent: "course.search", Outcome: "ok", Catalogue: 1, Handler: 1},
			{Intent: "progress.read", Outcome: "denied", Profile: 1},
			{Intent: "menu.read", Outcome: "rewards_menu", Loyalty: 2, Handler: 1},
		}},
	}
	for _, tc := range cases {
		got := runJSON(t, tc.modes...)
		if !slices.Equal(got.Reads, tc.want) {
			t.Fatalf("%v: got %+v", tc.modes, got.Reads)
		}
	}
}

func TestRecoveryAndReplay(t *testing.T) {
	for _, tc := range []struct {
		mode, first, replay string
		checks              int
	}{
		{"none", "accepted", "completed", 0},
		{"model", "accepted", "completed", 1},
		{"reply", "accepted", "completed", 1},
		{"both", "accepted", "completed", 2},
		{"late", "uncertain", "accepted", 2},
		{"unknown", "uncertain", "uncertain", 2},
	} {
		got := runJSON(t, "-ack="+tc.mode)
		want := deliveryResult{First: tc.first, Replay: tc.replay, Lookups: tc.checks, ModelCalls: 1, Submissions: 1}
		if got.Settings.Ack != tc.mode || got.Delivery != want {
			t.Fatal(tc.mode, got.Delivery)
		}
	}
}

func TestFlagsAndCancellation(t *testing.T) {
	for _, arg := range []string{"-profile=bad", "-loyalty=", "-catalogue=no", "-ack=lost", "-unknown", "extra"} {
		var out, diagnostics bytes.Buffer
		if code := run(context.Background(), []string{arg}, &out, &diagnostics); code != 2 || diagnostics.Len() == 0 || out.Len() > 0 {
			t.Fatal(arg, code)
		}
	}
	if run(context.Background(), []string{"-help"}, io.Discard, io.Discard) != 0 {
		t.Fatal("help failed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if run(ctx, nil, io.Discard, io.Discard) != 1 {
		t.Fatal("cancellation lost")
	}
}
