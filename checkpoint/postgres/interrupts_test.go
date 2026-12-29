//go:build integration && unix

package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/checkpoint/postgres"
	"github.com/bemulima/codechuman-ai/interrupt"
)

type actorKey struct{}

var accessDenied = errors.New("access denied")

func approval(db *sql.DB) (context.Context, interrupt.Gate[string], interrupt.Proposal[string]) {
	ctx := context.WithValue(context.Background(), actorKey{}, "actor")
	g := interrupt.Gate[string]{
		Run:    checkpoint.Run{Store: postgres.Store{DB: db}, Scope: testScope("approval"), TTL: time.Second},
		Action: "order.create",
		Authorize: func(ctx context.Context, a interrupt.Access) error {
			if ctx.Value(actorKey{}) != a.Scope.Actor {
				return accessDenied
			}
			return nil
		},
	}
	p := interrupt.Proposal[string]{Revision: 1, Payload: "private-item", Allowed: interrupt.Approve | interrupt.RequestRevision, ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)}
	return ctx, g, p
}

func interruptWorker(t *testing.T, db *sql.DB, mode string) {
	ctx, g, p := approval(db)
	if mode == "interrupt-wait" {
		s, err := g.Open(ctx, p)
		if err != nil || s.Status != interrupt.Waiting {
			t.Fatal(s, err)
		}
		os.Exit(crashExit)
	}
	p.Revision++
	p.Payload = "private-updated"
	_, err := g.Execute(ctx, p, interrupt.Owner[string]{
		Validate: func(_ context.Context, op interrupt.Operation, item string) error {
			if op.Ticket.Revision != 2 || item != "private-updated" {
				return interrupt.ErrStale
			}
			return nil
		},
		Commit: func(ctx context.Context, op interrupt.Operation, _ string) (interrupt.Receipt, error) {
			raw, err := json.Marshal(interrupt.Receipt{Operation: op, Ref: "purchase/1"})
			if err != nil {
				t.Fatal(err)
			}
			// The owner accepts the order and records its receipt in one durable row.
			if _, err := db.ExecContext(ctx, "INSERT INTO purchase(id,receipt) VALUES ($1,$2)", op.Key(), raw); err != nil {
				t.Fatal(err)
			}
			os.Exit(crashExit)
			return interrupt.Receipt{}, nil
		},
		Lookup: func(context.Context, interrupt.Operation) (interrupt.Receipt, error) {
			t.Fatal("unexpected lookup")
			return interrupt.Receipt{}, nil
		},
	})
	t.Fatal(err)
}

func testInterrupts(t *testing.T, dir string, db, other *sql.DB) {
	ctx, g, p := approval(other)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, "CREATE TABLE purchase (id text PRIMARY KEY, receipt bytea NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	crash := func(mode string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPostgres$", "--", mode, dir)
		out, err := cmd.CombinedOutput()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != crashExit {
			t.Fatalf("%s worker: %v %s", mode, err, out)
		}
	}
	var before, rows int
	const count = "SELECT count(*) FROM codechuman_ai_checkpoint_v1"
	if err := db.QueryRowContext(ctx, count).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Inspect(ctx); !errors.Is(err, checkpoint.ErrNotFound) {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, count).Scan(&rows); err != nil || rows != before {
		t.Fatal(err, rows)
	}
	crash("interrupt-wait")
	var row string
	if err := db.QueryRowContext(ctx, "SELECT row_to_json(c)::text FROM codechuman_ai_checkpoint_v1 c WHERE step='int1.waiting' AND lease_until IS NULL").Scan(&row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, p.Payload) || strings.Contains(row, g.Run.Scope.Tenant) {
		t.Fatal("private proposal in checkpoint")
	}
	if got, err := g.Inspect(context.WithValue(ctx, actorKey{}, "other")); !errors.Is(err, accessDenied) || got != (interrupt.Snapshot{}) {
		t.Fatal(got, err)
	}
	s, err := g.Inspect(ctx)
	if err != nil || s.Status != interrupt.Waiting {
		t.Fatal(s, err)
	}
	if _, err := g.Decide(ctx, s.Ticket, interrupt.RequestRevision); err != nil {
		t.Fatal(err)
	}
	p.Revision++
	p.Payload = "private-updated"
	invalid := p
	invalid.ExpiresAt = time.UnixMilli(1)
	if _, err := g.Revise(ctx, s.Ticket, invalid); !errors.Is(err, interrupt.ErrInvalid) {
		t.Fatal(err)
	}
	next, err := g.Revise(ctx, s.Ticket, p)
	if err != nil || next.Status != interrupt.Waiting {
		t.Fatal(next, err)
	}
	if _, err := g.Decide(ctx, s.Ticket, interrupt.Approve); !errors.Is(err, interrupt.ErrStale) {
		t.Fatal(err)
	}
	start := make(chan struct{})
	replies := make(chan error, 12)
	for range cap(replies) {
		go func() { <-start; _, err := g.Decide(ctx, next.Ticket, interrupt.Approve); replies <- err }()
	}
	close(start)
	winners := 0
	for range cap(replies) {
		err := <-replies
		if err == nil {
			winners++
		} else if !errors.Is(err, checkpoint.ErrBusy) && !errors.Is(err, interrupt.ErrTransition) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatal(winners)
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM purchase").Scan(&rows); err != nil || rows != 0 {
		t.Fatal(err, rows)
	}
	crash("interrupt-dispatch")
	lookups := 0
	owner := interrupt.Owner[string]{
		Validate: func(context.Context, interrupt.Operation, string) error {
			t.Fatal("unexpected validation after dispatch")
			return nil
		},
		Commit: func(context.Context, interrupt.Operation, string) (interrupt.Receipt, error) {
			t.Fatal("duplicate commit")
			return interrupt.Receipt{}, nil
		},
		Lookup: func(ctx context.Context, op interrupt.Operation) (interrupt.Receipt, error) {
			lookups++
			var raw []byte
			if err := db.QueryRowContext(ctx, "SELECT receipt FROM purchase WHERE id=$1", op.Key()).Scan(&raw); err != nil {
				return interrupt.Receipt{}, err
			}
			var r interrupt.Receipt
			err := json.Unmarshal(raw, &r)
			return r, err
		},
	}
	var result interrupt.Snapshot
	for {
		result, err = g.Execute(ctx, p, owner)
		if !errors.Is(err, checkpoint.ErrBusy) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || result.Status != interrupt.Applied || result.ReceiptRef != "purchase/1" {
		t.Fatal(result, err)
	}
	if _, err := g.Execute(ctx, p, owner); !errors.Is(err, checkpoint.ErrCompleted) {
		t.Fatal(err)
	}
	if got, err := g.Inspect(ctx); err != nil || got != result {
		t.Fatal(got, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM purchase").Scan(&rows); err != nil || rows != 1 || lookups != 1 {
		t.Fatal(err, rows, lookups)
	}
	t.Log("two process exits, stale ticket refused, 12 concurrent decisions, one approval, one purchase, one receipt lookup")
}

func testProposalDeadline(t *testing.T, store, other postgres.Store) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := checkpoint.Bind(testScope("deadline"), "v1", "input")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := store.Acquire(ctx, b, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var until time.Time
	if err := tx.QueryRowContext(ctx, "SELECT date_trunc('milliseconds',clock_timestamp())+interval '250 milliseconds' FROM codechuman_ai_checkpoint_v1 WHERE run_key=$1 FOR UPDATE", b.Key).Scan(&until); err != nil {
		t.Fatal(err)
	}
	expired := checkpoint.State{Step: "expired", Done: true}
	done := make(chan error, 1)
	go func() {
		saved, err := other.SaveUntil(ctx, lease, checkpoint.State{Step: "approved"}, until, expired)
		if err == nil && saved.State != expired {
			err = errors.New("approved past deadline")
		}
		done <- err
	}()
	if _, err := tx.ExecContext(ctx, "SELECT pg_sleep(0.35)"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	final, err := store.AcquireExisting(ctx, b, time.Minute)
	if err != nil || final.State != expired {
		t.Fatal(final, err)
	}
	t.Log("proposal expired under row lock while the worker lease was still valid")
}
