//go:build integration && unix

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/checkpoint/postgres"
	"github.com/bemulima/codechuman-ai/internal/testpg"
)

func connect(t *testing.T, dir string) *sql.DB { return testpg.Connect(t, dir) }

func testScope(id string) checkpoint.Scope {
	return checkpoint.Scope{Tenant: "private-tenant", RunID: id, Thread: "thread", Actor: "actor", Subject: "subject", Boundary: "case-17", Release: 4}
}

func TestPostgres(t *testing.T) {
	crashWorker(t)
	dir, db := testpg.Start(t, postgres.Schema)
	store := postgres.Store{DB: db}
	other := postgres.Store{DB: connect(t, dir)}
	ctx := context.Background()
	t.Run("conversation", func(t *testing.T) { testConversation(t, dir, db, other.DB) })
	t.Run("interrupts", func(t *testing.T) { testInterrupts(t, dir, db, other.DB) })
	t.Run("proposal-deadline", func(t *testing.T) { testProposalDeadline(t, store, other) })
	t.Run("receipt-recovery", func(t *testing.T) { testReceipts(t, dir, db, other.DB) })
	t.Run("compare-and-swap", func(t *testing.T) {
		b, err := checkpoint.Bind(testScope("cas"), "v1", "query")
		if err != nil {
			t.Fatal(err)
		}
		l, err := store.Acquire(ctx, b, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := other.Acquire(ctx, b, time.Minute); !errors.Is(err, checkpoint.ErrBusy) {
			t.Fatal(err)
		}
		drift, _ := checkpoint.Bind(testScope("cas"), "v2", "query")
		if _, err := other.Acquire(ctx, drift, time.Minute); !errors.Is(err, checkpoint.ErrConflict) {
			t.Fatal(err)
		}
		next := checkpoint.State{Step: "read", Ref: "menu.read"}
		saved, err := store.Save(ctx, l, next)
		if err != nil || saved.Revision <= l.Revision {
			t.Fatal(err)
		}
		if _, err := store.Save(ctx, l, next); !errors.Is(err, checkpoint.ErrLost) {
			t.Fatal(err)
		}
		if err := other.Release(ctx, l); !errors.Is(err, checkpoint.ErrLost) {
			t.Fatal(err)
		}
		if err := store.Release(ctx, saved); err != nil {
			t.Fatal(err)
		}
		if err := store.Release(ctx, saved); !errors.Is(err, checkpoint.ErrLost) {
			t.Fatal(err)
		}
		resumed, err := other.Acquire(ctx, b, time.Minute)
		if err != nil || resumed.State != next || resumed.Revision <= saved.Revision {
			t.Fatal(resumed, err)
		}
		if _, err := store.Save(ctx, saved, next); !errors.Is(err, checkpoint.ErrLost) {
			t.Fatal(err)
		}
		if _, err := other.Save(ctx, resumed, checkpoint.State{Step: "done", Done: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Acquire(ctx, b, time.Minute); !errors.Is(err, checkpoint.ErrCompleted) {
			t.Fatal(err)
		}
	})
	t.Run("concurrent-admission", func(t *testing.T) {
		b, _ := checkpoint.Bind(testScope("race"), "v1", "input")
		type result struct {
			l   checkpoint.Lease
			err error
		}
		ready := make(chan struct{})
		out := make(chan result, 12)
		for range cap(out) {
			go func() { <-ready; l, err := store.Acquire(ctx, b, time.Minute); out <- result{l, err} }()
		}
		close(ready)
		winners := 0
		var owner checkpoint.Lease
		for range cap(out) {
			r := <-out
			if r.err == nil && r.l.Valid() {
				owner = r.l
				winners++
			} else if !errors.Is(r.err, checkpoint.ErrBusy) {
				t.Fatal(r.err)
			}
		}
		if winners != 1 {
			t.Fatalf("got %d concurrent owners", winners)
		}
		// Even two callers holding a copy of the same token cannot both commit.
		ready = make(chan struct{})
		for i := range cap(out) {
			go func() {
				<-ready
				l, err := other.Save(ctx, owner, checkpoint.State{Step: "deliver", Ref: strconv.Itoa(i)})
				out <- result{l, err}
			}()
		}
		close(ready)
		writes := 0
		for range cap(out) {
			r := <-out
			if r.err == nil && r.l.Revision == owner.Revision+1 {
				writes++
			} else if !errors.Is(r.err, checkpoint.ErrLost) {
				t.Fatal(r.err)
			}
		}
		if writes != 1 {
			t.Fatalf("got %d commits of the same revision", writes)
		}
		t.Logf("%d contenders, %d owner, %d committed update", cap(out), winners, writes)
	})
	t.Run("expired-during-lock", func(t *testing.T) {
		b, _ := checkpoint.Bind(testScope("expiry"), "v1", "input")
		l, err := store.Acquire(ctx, b, 300*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "SELECT 1 FROM codechuman_ai_checkpoint_v1 WHERE run_key=$1 FOR UPDATE", b.Key); err != nil {
			t.Fatal(err)
		}
		errs := make(chan error, 1)
		go func() {
			_, err := other.Save(ctx, l, checkpoint.State{Step: "stale"})
			errs <- err
		}()
		if _, err := tx.ExecContext(ctx, "SELECT pg_sleep(0.35)"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-errs; !errors.Is(err, checkpoint.ErrLost) {
			t.Fatal(err)
		}
		newLease, err := other.Acquire(ctx, b, time.Minute)
		if err != nil || newLease.State != (checkpoint.State{}) {
			t.Fatal(newLease, err)
		}
		if err := store.Release(ctx, l); !errors.Is(err, checkpoint.ErrLost) {
			t.Fatal(err)
		}
	})
	t.Run("restart", func(t *testing.T) {
		if _, err := db.Exec("CREATE TABLE calls (kind text NOT NULL)"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPostgres$", "--", "crash-on-read", dir)
		b, err := child.CombinedOutput()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != crashExit {
			t.Fatalf("worker: %v %s", err, b)
		}
		var persisted string
		if err := db.QueryRowContext(ctx, `
			SELECT row_to_json(c)::text FROM codechuman_ai_checkpoint_v1 c
			WHERE step='read' AND result_ref='menu.read' AND lease_until IS NOT NULL`).Scan(&persisted); err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"private-tenant", "private-question", "private-reply", "private-input"} {
			if strings.Contains(persisted, s) {
				t.Fatal("checkpoint retained private data")
			}
		}
		if got := counts(t, db); got != "1/0/0" {
			t.Fatalf("before recovery: %s", got)
		}
		// A fresh agent and a different connection pool resume the committed step.
		for {
			err = process(t, ctx, other, other.DB)
			if !errors.Is(err, checkpoint.ErrBusy) {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := process(t, ctx, store, db); !errors.Is(err, checkpoint.ErrCompleted) {
			t.Fatal(err)
		}
		got := counts(t, db)
		t.Logf("model/read/accept before restart 1/0/0, after restart and duplicate %s", got)
		if got != "1/1/1" {
			t.Fatal(got)
		}
	})
}

func counts(t *testing.T, db *sql.DB) string {
	t.Helper()
	var parts []string
	for _, kind := range []string{"model", "read", "accept"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM calls WHERE kind=$1", kind).Scan(&n); err != nil {
			t.Fatal(err)
		}
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, "/")
}
