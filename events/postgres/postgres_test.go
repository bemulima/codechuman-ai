//go:build integration && unix

package postgres_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/events"
	eventpg "github.com/bemulima/codechuman-ai/events/postgres"
	"github.com/bemulima/codechuman-ai/internal/testpg"
	"github.com/bemulima/codechuman-ai/memory"
	memorypg "github.com/bemulima/codechuman-ai/memory/postgres"
)

func TestOutboxPostgres(t *testing.T) {
	dir, db := testpg.Start(t, memorypg.Schema)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	engine := memory.Engine[string]{
		Store:     memorypg.Store{DB: db},
		Authorize: func(context.Context, memory.Access) error { return nil },
		Verify:    func(context.Context, memory.Evidence) error { return nil },
		Validate:  func(context.Context, memory.Evidence, string) error { return nil },
	}
	a := memory.Slot{Scope: memory.Scope{Tenant: "shop", Agent: "service", Subject: "customer", Boundary: "menu", Purpose: "order", Thread: "test"}, Key: "size"}
	b := a
	b.Key = "drink"
	save := func(slot memory.Slot, expected int64) memory.Ref {
		t.Helper()
		c := memory.Candidate[string]{Slot: slot, Expected: expected, Source: memory.Source{Ref: "source/secret", Revision: 1}, Value: "private", ExpiresAt: time.Now().Add(time.Hour)}
		ticket, err := engine.Propose(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		grant := memory.Consent{Ticket: ticket, Ref: "secret-consent"}
		for i := 0; i < 2; i++ {
			if ref, err := engine.Confirm(ctx, c, grant); err != nil || ticket.Ref != ref {
				t.Fatal(ref, err)
			}
		}
		return ticket.Ref
	}
	original := save(a, 0)
	if _, err := db.ExecContext(ctx, eventpg.Schema); err != nil {
		t.Fatal(err)
	}
	corrected := save(a, 1)
	revoked, err := engine.Revoke(ctx, a, corrected)
	if err != nil {
		t.Fatal(err)
	}
	forgotten, err := engine.Forget(ctx, a, revoked)
	if err != nil {
		t.Fatal(err)
	}

	// The trigger participates in the same transaction. A rollback leaves no event.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE codechuman_ai_memory_v1 SET revision=revision+1"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM codechuman_ai_outbox_v1").Scan(&count); err != nil || count != 5 {
		t.Fatal(count, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var rows string
	if err := db.QueryRowContext(ctx, "SELECT json_agg(o)::text FROM codechuman_ai_outbox_v1 o").Scan(&rows); err != nil || strings.Contains(rows, "secret") || strings.Contains(rows, "private") || strings.Count(rows, original.ID) != 4 {
		t.Fatal(rows, err)
	}

	o := eventpg.Outbox{DB: db, Lease: time.Minute}
	noMessage := func() {
		t.Helper()
		ok, err := o.Deliver(ctx, func(context.Context, events.Change) error { t.Fatal("unexpected claim"); return nil })
		if ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	deliver := func(o eventpg.Outbox, ref memory.Ref, status memory.Status) {
		t.Helper()
		ok, err := o.Deliver(ctx, func(call context.Context, c events.Change) error {
			if c.Ref != ref || c.Status != status {
				t.Fatal(c, ref, status)
			}
			if _, ok := call.Deadline(); !ok {
				t.Fatal("no lease deadline")
			}
			return nil
		})
		if !ok || err != nil {
			t.Fatal(ok, err)
		}
	}

	// Hold a database row lock. A different worker can deliver B, never A2.
	other := testpg.Connect(t, dir)
	locked, err := other.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback()
	if _, err := locked.ExecContext(ctx, "SELECT 1 FROM codechuman_ai_outbox_v1 WHERE revision=1 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	second := save(b, 0)
	deliver(o, second, memory.Confirmed)
	noMessage()
	if err := locked.Rollback(); err != nil {
		t.Fatal(err)
	}

	expire := func() {
		t.Helper()
		if _, err := db.ExecContext(ctx, "UPDATE codechuman_ai_outbox_v1 SET available_at=clock_timestamp() WHERE revision=1"); err != nil {
			t.Fatal(err)
		}
	}
	failure := errors.New("lost ack")
	ok, err := o.Deliver(ctx, func(call context.Context, c events.Change) error {
		if c.Ref != original {
			t.Fatal(c)
		}
		// With a pool size of one a retained connection would deadlock this call.
		if err := db.PingContext(call); err != nil {
			t.Fatal(err)
		}
		return failure
	})
	if ok || !errors.Is(err, failure) {
		t.Fatal(ok, err)
	}
	noMessage()
	expire()
	// Simulate a paused worker returning after its lease was reclaimed.
	next := eventpg.Outbox{DB: other, Lease: time.Minute}
	ok, err = o.Deliver(ctx, func(_ context.Context, c events.Change) error {
		if c.Ref != original {
			t.Fatal(c)
		}
		expire()
		_, err := next.Deliver(ctx, func(_ context.Context, again events.Change) error {
			if again.ID() != c.ID() {
				t.Fatal("changed id")
			}
			return failure
		})
		if !errors.Is(err, failure) {
			t.Fatal(err)
		}
		return nil
	})
	if ok || !errors.Is(err, events.ErrUncertain) {
		t.Fatal(ok, err)
	}
	noMessage()
	expire()
	deliver(next, original, memory.Confirmed)
	deliver(next, corrected, memory.Confirmed)
	deliver(next, revoked, memory.Revoked)
	deliver(next, forgotten, memory.Forgotten)
	noMessage()
}
