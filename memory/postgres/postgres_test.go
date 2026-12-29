//go:build integration && unix

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/internal/testpg"
	"github.com/bemulima/codechuman-ai/memory"
	"github.com/bemulima/codechuman-ai/memory/postgres"
)

const crashExit = 73

type actorKey struct{}

var denied = errors.New("access denied")

func setup(db *sql.DB) (memory.Engine[string], memory.Candidate[string]) {
	slot := memory.Slot{Scope: memory.Scope{Tenant: "private-tenant", Subject: "private-user", Thread: "private-chat", Agent: "guide", Boundary: "go", Purpose: "tutorial"}, Key: "reply.format", Reach: memory.AcrossThreads}
	c := memory.Candidate[string]{Slot: slot, Source: memory.Source{Ref: "source/42", Revision: 4}, Value: "terminal", ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)}
	e := memory.Engine[string]{Store: postgres.Store{DB: db},
		Authorize: func(ctx context.Context, a memory.Access) error {
			if ctx.Value(actorKey{}) != a.Slot.Scope.Subject {
				return denied
			}
			return nil
		},
		Verify: func(_ context.Context, v memory.Evidence) error {
			if v.Source != c.Source || v.Access.Operation != memory.Propose && v.ConsentRef != "grant/42" {
				return denied
			}
			return nil
		},
		Validate: func(_ context.Context, _ memory.Evidence, v string) error {
			if v != "terminal" && v != "editor" {
				return denied
			}
			return nil
		}}
	return e, c
}

func check(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func propose(t *testing.T, ctx context.Context, e memory.Engine[string], c memory.Candidate[string]) memory.Consent {
	t.Helper()
	tk, err := e.Propose(ctx, c)
	check(t, err, nil)
	return memory.Consent{Ticket: tk, Ref: "grant/42"}
}

func TestMemoryPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), actorKey{}, "private-user"), 35*time.Second)
	defer cancel()
	if flag.NArg() == 2 && flag.Arg(0) == "after-confirm" && filepath.IsAbs(flag.Arg(1)) {
		e, c := setup(testpg.Connect(t, flag.Arg(1)))
		_, err := e.Confirm(ctx, c, propose(t, ctx, e, c))
		check(t, err, nil)
		os.Exit(crashExit) // Commit succeeded. No response was delivered to the caller.
	}
	dir, db := testpg.Start(t, postgres.Schema)
	other := testpg.Connect(t, dir)
	t.Run("lost-ack-and-withdrawal", func(t *testing.T) {
		e, c := setup(db)
		reader, _ := setup(other)
		grant := propose(t, ctx, e, c)
		var count int
		check(t, db.QueryRowContext(ctx, "SELECT count(*) FROM codechuman_ai_memory_v1").Scan(&count), nil)
		if count != 0 {
			t.Fatal("proposal persisted")
		}
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMemoryPostgres$", "--", "after-confirm", dir)
		out, err := child.CombinedOutput()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != crashExit {
			t.Fatalf("worker: %v %s", err, out)
		}
		ref, err := e.Confirm(ctx, c, grant)
		check(t, err, nil)
		if ref != grant.Ticket.Ref || ref.Revision != 1 {
			t.Fatal(ref)
		}
		var raw string
		check(t, db.QueryRowContext(ctx, "SELECT row_to_json(m)::text FROM codechuman_ai_memory_v1 m WHERE slot_id=$1", ref.ID).Scan(&raw), nil)
		if strings.Contains(raw, "private-") {
			t.Fatal("record retained raw scope")
		}
		target := c.Slot
		target.Scope.Thread = "second-chat"
		_, err = reader.Resolve(context.Background(), target, ref)
		check(t, err, denied)
		got, err := reader.Resolve(ctx, target, ref)
		check(t, err, nil)
		if got.Value != "terminal" || got.Source != c.Source {
			t.Fatal(got)
		}
		// Commit a revocation on another pool between the two authoritative reads.
		var revoked memory.Ref
		reader.Verify = func(_ context.Context, _ memory.Evidence) error {
			var err error
			revoked, err = e.Revoke(ctx, c.Slot, ref)
			return err
		}
		got, err = reader.Resolve(ctx, target, ref)
		check(t, err, memory.ErrNotFound)
		if got != (memory.Fact[string]{}) {
			t.Fatal("revocation leaked value")
		}
		_, err = e.Resolve(ctx, target, ref)
		check(t, err, memory.ErrNotFound)
		_, err = e.Confirm(ctx, c, grant)
		check(t, err, memory.ErrConflict)
		for _, op := range []memory.Status{memory.Revoked, memory.Forgotten} {
			if op == memory.Forgotten {
				_, err = e.Forget(ctx, c.Slot, revoked)
				check(t, err, nil)
			}
			head, err := e.Inspect(ctx, c.Slot)
			check(t, err, nil)
			if head.Status != op {
				t.Fatal(head)
			}
			check(t, db.QueryRowContext(ctx, "SELECT row_to_json(m)::text FROM codechuman_ai_memory_v1 m WHERE slot_id=$1", ref.ID).Scan(&raw), nil)
			for _, value := range []string{"terminal", "source/42", "grant/42", grant.Ticket.Digest} {
				if strings.Contains(raw, value) {
					t.Fatal("content survived withdrawal")
				}
			}
		}
		_, err = e.Confirm(ctx, c, grant)
		check(t, err, memory.ErrConflict)
		t.Log("process exited after confirmation, one revision after replay, cross-chat recall authorized, concurrent revocation suppressed the hit, tombstone verified")
	})
	t.Run("concurrent-revisions", func(t *testing.T) {
		e, c := setup(db)
		c.Slot.Key = "parallel"
		for _, expected := range []int64{0, 1} {
			c.Expected = expected
			const workers = 12
			ch := make(chan error, workers)
			start := make(chan struct{})
			for i := range workers {
				p := c
				p.ExpiresAt = c.ExpiresAt.Add(time.Duration(i) * time.Minute)
				if expected == 1 {
					p.Value = "editor"
				}
				grant := propose(t, ctx, e, p)
				go func() { <-start; _, err := e.Confirm(ctx, p, grant); ch <- err }()
			}
			close(start)
			winners := 0
			for range workers {
				err := <-ch
				if err == nil {
					winners++
				} else {
					check(t, err, memory.ErrConflict)
				}
			}
			if winners != 1 {
				t.Fatalf("got %d committed versions", winners)
			}
			current, err := e.Recall(ctx, c.Slot)
			check(t, err, nil)
			if current.Ref.Revision != expected+1 {
				t.Fatal(current)
			}
			if expected == 1 && current.Value != "editor" {
				t.Fatal(current)
			}
			t.Logf("%d competing confirmations, %d accepted at revision %d", workers, winners, current.Ref.Revision)
		}
	})
	t.Run("expiry-under-lock", func(t *testing.T) { testDeadline(t, ctx, db, other) })
}

func testDeadline(t *testing.T, ctx context.Context, db, other *sql.DB) {
	t.Helper()
	e, c := setup(other)
	c.Slot.Key = "deadline"
	initial, err := e.Confirm(ctx, c, propose(t, ctx, e, c))
	check(t, err, nil)
	tx, err := db.BeginTx(ctx, nil)
	check(t, err, nil)
	defer tx.Rollback()
	var now time.Time
	check(t, tx.QueryRowContext(ctx, "SELECT clock_timestamp() FROM codechuman_ai_memory_v1 WHERE slot_id=$1 FOR UPDATE", initial.ID).Scan(&now), nil)
	c.Expected = initial.Revision
	c.Value = "editor"
	c.ExpiresAt = now.Add(450 * time.Millisecond)
	grant := propose(t, ctx, e, c)
	result := make(chan error, 1)
	go func() { _, err := e.Confirm(ctx, c, grant); result <- err }()
	_, err = tx.ExecContext(ctx, "SELECT pg_sleep(0.55)")
	check(t, err, nil)
	check(t, tx.Commit(), nil)
	check(t, <-result, memory.ErrExpired)
	existing, err := e.Recall(ctx, c.Slot)
	check(t, err, nil)
	if existing.Ref != initial || existing.Value != "terminal" {
		t.Fatal(existing)
	}
	c.Slot.Key = "short"
	c.Expected = 0
	c.ExpiresAt = time.Now().Add(400 * time.Millisecond)
	short, err := e.Confirm(ctx, c, propose(t, ctx, e, c))
	check(t, err, nil)
	late := c
	late.Slot.Key = "too-late"
	lateGrant := propose(t, ctx, e, late)
	_, err = db.ExecContext(ctx, "SELECT pg_sleep(0.5)")
	check(t, err, nil)
	// A late first decision must leave no slot, even transiently committed.
	_, err = e.Confirm(ctx, late, lateGrant)
	check(t, err, memory.ErrExpired)
	_, err = e.Inspect(ctx, late.Slot)
	check(t, err, memory.ErrNotFound)
	_, err = e.Resolve(ctx, c.Slot, short)
	check(t, err, memory.ErrNotFound)
	head, err := e.Inspect(ctx, c.Slot)
	check(t, err, nil)
	if head.Status != memory.Expired {
		t.Fatal(head)
	}
	_, err = e.Forget(ctx, c.Slot, short)
	check(t, err, nil)
	t.Log("expired correction rejected under row lock, earlier value intact, expired fact hidden and erased")
}
