package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/checkpoint/postgres"
)

func TestRejectInvalidCallsBeforeDatabaseAccess(t *testing.T) {
	ctx := context.Background()
	b, err := checkpoint.Bind(checkpoint.Scope{
		Tenant: "t", RunID: "r", Thread: "chat", Actor: "a", Subject: "s", Boundary: "b", Release: 1,
	}, "v1", "query")
	if err != nil {
		t.Fatal(err)
	}
	store := postgres.Store{}
	if _, err := store.Acquire(ctx, b, time.Minute); !errors.Is(err, checkpoint.ErrInvalid) {
		t.Fatal(err)
	}
	store.DB = &sql.DB{} // unusable pool, no real database
	if _, err := store.Acquire(ctx, b, time.Nanosecond); !errors.Is(err, checkpoint.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := store.Acquire(ctx, checkpoint.Binding{}, time.Minute); !errors.Is(err, checkpoint.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, checkpoint.Lease{Binding: b, Revision: 1}, checkpoint.State{Step: "read", Ref: "do not store me"}); !errors.Is(err, checkpoint.ErrInvalid) {
		t.Fatal(err)
	}
	if err := store.Release(ctx, checkpoint.Lease{}); !errors.Is(err, checkpoint.ErrInvalid) {
		t.Fatal(err)
	}
}
