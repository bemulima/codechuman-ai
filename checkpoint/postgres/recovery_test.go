//go:build integration && unix

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/checkpoint/postgres"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
)

const crashExit = 73

type crashOnRead struct{ checkpoint.Store }

func (s crashOnRead) Save(ctx context.Context, l checkpoint.Lease, next checkpoint.State) (checkpoint.Lease, error) {
	saved, err := s.Store.Save(ctx, l, next)
	if err == nil && next.Step == "read" {
		os.Exit(crashExit) // No deferred Release, no application cleanup.
	}
	return saved, err
}

func crashWorker(t *testing.T) {
	if flag.NArg() != 2 || !filepath.IsAbs(flag.Arg(1)) {
		return
	}
	switch mode := flag.Arg(0); mode {
	case "conversation-stage", "conversation-saved":
		conversationWorker(t, connect(t, flag.Arg(1)), mode)
		t.Fatal("conversation worker unexpectedly returned")
	case "interrupt-wait", "interrupt-dispatch":
		interruptWorker(t, connect(t, flag.Arg(1)), mode)
		t.Fatal("interrupt worker unexpectedly returned")
	case "crash-on-read":
		db := connect(t, flag.Arg(1))
		t.Fatalf("worker unexpectedly returned: %v", process(t, context.Background(), crashOnRead{postgres.Store{DB: db}}, db))
	case "selecting", "accepting":
		t.Fatalf("worker unexpectedly returned: %v", receiptProcess(t, connect(t, flag.Arg(1)), mode))
	}
}

func process(t *testing.T, ctx context.Context, store checkpoint.Store, db *sql.DB) error {
	t.Helper()
	record := func(ctx context.Context, kind string) error {
		_, err := db.ExecContext(ctx, "INSERT INTO calls(kind) VALUES ($1)", kind)
		return err
	}
	p, err := flow.Compile([]byte(`{"code":"menu","version":1,"intent":"menu.read","entry":"read","steps":[
	{"id":"read","kind":"read","action":"menu.read","next":{"ok":"show"}},
	{"id":"show","kind":"respond","next":{"ok":"end"}},{"id":"end","kind":"end"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	reads, err := capability.New(capability.Read[string]{
		Name: "menu.read",
		Authorize: func(_ context.Context, s string) error {
			if s != "private-input" {
				return errors.New("denied")
			}
			return nil
		},
		Execute: func(ctx context.Context, _ string, _ capability.Availability) (flow.Reply, error) {
			return flow.Reply{Body: "private-reply", Reason: "menu"}, record(ctx, "read")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	gateway := model.Func(func(ctx context.Context, _ model.Request) (string, error) { return "menu.read", record(ctx, "model") })
	a, err := agent.New(agent.Config{Name: "cafe", Version: 1, Gateway: "demo", Flows: []agent.FlowRef{{Code: "menu", Version: 1}}},
		agent.Components[string]{Gateways: map[string]model.Gateway{"demo": gateway}, Programs: []flow.Program{p}, Reads: reads})
	if err != nil {
		t.Fatal(err)
	}
	run := checkpoint.Run{Store: store, Scope: testScope("restart"), TTL: time.Second}
	return a.Process(ctx, run, agent.Turn[string]{
		Question: "private-question", Input: "private-input", InputRef: "order-v1",
		Accept: func(ctx context.Context, r flow.Reply) error {
			if r.Body != "private-reply" {
				return errors.New("wrong reply")
			}
			return record(ctx, "accept")
		},
	})
}
