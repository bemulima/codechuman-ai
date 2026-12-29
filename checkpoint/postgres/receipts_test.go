//go:build integration && unix

package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/checkpoint/postgres"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/resilience"
)

// Independent owner records simulate a committed generation and application
// outbox. Both callbacks lose their reply by terminating the worker process.
func testReceipts(t *testing.T, dir string, db, other *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`
		CREATE TABLE owner_receipt (id text PRIMARY KEY, receipt bytea NOT NULL);
		CREATE TABLE owner_calls (stage text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for i, stage := range []string{"selecting", "accepting"} {
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPostgres$", "--", stage, dir)
		out, err := child.CombinedOutput()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != crashExit {
			t.Fatalf("%s child: %v %s", stage, err, out)
		}
		var receipts, markers int
		if err := db.QueryRow("SELECT count(*) FROM owner_receipt").Scan(&receipts); err != nil || receipts != i+1 {
			t.Fatal(err, receipts)
		}
		if err := db.QueryRow("SELECT count(*) FROM codechuman_ai_checkpoint_v1 WHERE step=$1 AND NOT done AND lease_until IS NOT NULL", "ft1."+stage).Scan(&markers); err != nil || markers != 1 {
			t.Fatal(err, markers)
		}
	}
	if err := receiptProcess(t, other, ""); err != nil {
		t.Fatal(err)
	}
	if err := receiptProcess(t, db, ""); !errors.Is(err, checkpoint.ErrCompleted) {
		t.Fatal(err)
	}
	for _, stage := range []string{"selecting", "read", "accepting", "lookup-selecting", "lookup-accepting"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM owner_calls WHERE stage=$1", stage).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d calls, %v", stage, n, err)
		}
	}
	t.Log("two crashes, one model call, one authorized read, one acceptance, two verified receipts")
}

func receiptProcess(t *testing.T, db *sql.DB, crash string) error {
	t.Helper()
	record := func(ctx context.Context, stage string) error {
		_, err := db.ExecContext(ctx, "INSERT INTO owner_calls(stage) VALUES ($1)", stage)
		return err
	}
	commit := func(ctx context.Context, stage, intent string) error {
		op, ok := agent.CurrentOperation(ctx)
		if !ok || op.Stage != stage {
			return errors.New("missing operation")
		}
		if err := record(ctx, stage); err != nil {
			return err
		}
		raw, err := json.Marshal(agent.Receipt{Operation: op, Outcome: agent.Applied, Intent: intent})
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO owner_receipt(id,receipt) VALUES ($1,$2)", op.Key(), raw); err != nil {
			return err
		}
		if stage == crash {
			os.Exit(crashExit)
		}
		return nil
	}
	lookup := func(ctx context.Context, op agent.Operation) (agent.Receipt, error) {
		var receipt agent.Receipt
		var raw []byte
		if err := record(ctx, "lookup-"+op.Stage); err != nil {
			return receipt, err
		}
		if err := db.QueryRowContext(ctx, "SELECT receipt FROM owner_receipt WHERE id=$1", op.Key()).Scan(&raw); err != nil {
			return receipt, err
		}
		err := json.Unmarshal(raw, &receipt)
		return receipt, err
	}
	p, err := flow.Compile([]byte(`{"code":"status","version":1,"intent":"order.status","entry":"read","steps":[
	{"id":"read","kind":"read","action":"order.status","next":{"ok":"show"}},
	{"id":"show","kind":"respond","next":{"ok":"end"}},{"id":"end","kind":"end"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	reads, err := capability.New(capability.Read[string]{Name: "order.status",
		Authorize: func(_ context.Context, user string) error {
			if user != "customer" {
				return errors.New("access denied")
			}
			return nil
		},
		Execute: func(ctx context.Context, _ string, _ capability.Availability) (flow.Reply, error) {
			return flow.Reply{Body: "ready", Reason: "status"}, record(ctx, "read")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	gateway := model.Func(func(ctx context.Context, _ model.Request) (string, error) {
		return "order.status", commit(ctx, "selecting", "order.status")
	})
	a, err := agent.New(agent.Config{Name: "orders", Version: 1, Gateway: "demo", Flows: []agent.FlowRef{{Code: "status", Version: 1}}},
		agent.Components[string]{Gateways: map[string]model.Gateway{"demo": gateway}, Programs: []flow.Program{p}, Reads: reads})
	if err != nil {
		t.Fatal(err)
	}
	run := checkpoint.Run{Store: postgres.Store{DB: db}, Scope: testScope("lost-replies"), TTL: time.Second}
	turn := agent.Turn[string]{Question: "order status", Input: "customer", InputRef: "order-v1",
		Accept: func(ctx context.Context, r flow.Reply) error {
			if r.Body != "ready" {
				return errors.New("unexpected reply")
			}
			return commit(ctx, "accepting", "")
		},
	}
	r := agent.Recovery{Policy: resilience.Policy{MaxAttempts: 2, AttemptTimeout: 400 * time.Millisecond, Budget: 800 * time.Millisecond,
		Backoff: time.Millisecond, MaxBackoff: time.Millisecond}, Lookup: lookup}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	for {
		err = a.ProcessWithRecovery(ctx, run, turn, r)
		if !errors.Is(err, checkpoint.ErrBusy) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}
