package postgres_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/events"
	"github.com/bemulima/codechuman-ai/events/postgres"
)

func TestInvalidOutbox(t *testing.T) {
	ctx := context.Background()
	publish := func(context.Context, events.Change) error { t.Fatal("unexpected delivery"); return nil }
	for _, lease := range []time.Duration{0, -1, time.Microsecond, time.Millisecond + 1, 25 * time.Hour} {
		o := postgres.Outbox{DB: &sql.DB{}, Lease: lease}
		if ok, err := o.Deliver(ctx, publish); ok || err != events.ErrInvalid {
			t.Fatal(lease, ok, err)
		}
	}
	o := postgres.Outbox{Lease: time.Second}
	if ok, err := o.Deliver(ctx, publish); ok || err != events.ErrInvalid {
		t.Fatal(ok, err)
	}
	o.DB = &sql.DB{}
	if ok, err := o.Deliver(ctx, nil); ok || err != events.ErrInvalid {
		t.Fatal(ok, err)
	}
}
