//go:build integration && unix

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/checkpoint/postgres"
	_ "github.com/lib/pq"
)

// The opt-in suite uses a private, disposable Unix socket. It does not read
// a connection string or migrate the developer's running database.
func startDatabase(t *testing.T) (string, *sql.DB) {
	t.Helper()
	t.Setenv("LC_ALL", "C")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	init := exec.CommandContext(ctx, "initdb", "-D", data, "-U", "cai_test", "--no-sync", "--auth-local=trust", "--auth-host=reject", "--locale=C", "--encoding=UTF8")
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v\n%s", err, out)
	}
	logPath := filepath.Join(dir, "database.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	server := exec.CommandContext(ctx, "postgres", "-D", data, "-k", dir, "-c", "listen_addresses=", "-c", "unix_socket_permissions=0700", "-p", "5432")
	server.Stderr, server.Stdout = log, log
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { _ = server.Wait(); close(stopped) }()
	t.Cleanup(func() {
		_ = server.Process.Signal(os.Interrupt)
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			cancel()
			<-stopped
		}
	})
	db := connect(t, dir)
	deadline := time.Now().Add(15 * time.Second)
	for {
		err := db.PingContext(ctx)
		if err == nil {
			break
		}
		select {
		case <-stopped:
			out, _ := os.ReadFile(logPath)
			t.Fatalf("postgres stopped: %s", out)
		case <-time.After(20 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
		}
	}
	var socket string
	if err := db.QueryRowContext(ctx, "SHOW unix_socket_directories").Scan(&socket); err != nil || socket != dir {
		t.Fatalf("unexpected test database: %q, %v", socket, err)
	}
	if _, err := db.ExecContext(ctx, postgres.Schema); err != nil {
		t.Fatal(err)
	}
	return dir, db
}

func connect(t *testing.T, dir string) *sql.DB {
	t.Helper()
	dsn := "postgres://cai_test@/postgres?port=5432&sslmode=disable&host=" + url.QueryEscape(dir)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testScope(id string) checkpoint.Scope {
	return checkpoint.Scope{Tenant: "private-tenant", RunID: id, Thread: "thread", Actor: "actor", Subject: "subject", Boundary: "case-17", Release: 4}
}

func TestPostgres(t *testing.T) {
	crashWorker(t)
	dir, db := startDatabase(t)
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
