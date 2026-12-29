// Package postgres provides an opt-in transactional outbox for the PostgreSQL
// memory adapter. The application owns the polling schedule and publishers.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/bemulima/codechuman-ai/events"
)

// Schema is applied explicitly by the host after the memory migration.
//
//go:embed schema.sql
var Schema string

type Outbox struct {
	DB    *sql.DB
	Lease time.Duration
}

// Deliver claims at most one change. The oldest pending revision blocks
// later changes to the same slot, while independent slots remain available.
// No database connection is held across Publish. On failure or process exit
// the claim becomes available again after Lease. Publishers must deduplicate.
func (o Outbox) Deliver(ctx context.Context, publish events.Publish) (bool, error) {
	if o.DB == nil || o.Lease < time.Millisecond || o.Lease > 24*time.Hour || o.Lease%time.Millisecond != 0 || publish == nil {
		return false, events.ErrInvalid
	}
	const claim = `WITH candidate AS (
    SELECT slot_id, revision FROM codechuman_ai_outbox_v1 o
    WHERE available_at<=clock_timestamp() AND NOT EXISTS (
        SELECT 1 FROM codechuman_ai_outbox_v1 earlier
        WHERE earlier.slot_id=o.slot_id AND earlier.revision<o.revision
    )
    ORDER BY available_at,slot_id LIMIT 1 FOR UPDATE SKIP LOCKED
 )
 UPDATE codechuman_ai_outbox_v1 o SET
    available_at=clock_timestamp()+$1::bigint*interval '1 millisecond',
    attempt=attempt+1
 FROM candidate c WHERE (o.slot_id,o.revision)=(c.slot_id,c.revision)
 RETURNING o.slot_id,o.revision,o.status,o.attempt`
	var change events.Change
	var attempt int64
	err := o.DB.QueryRowContext(ctx, claim, o.Lease.Milliseconds()).Scan(&change.Ref.ID, &change.Ref.Revision, &change.Status, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !change.Valid() {
		return false, events.ErrInvalid
	}
	call, cancel := context.WithTimeout(ctx, o.Lease)
	defer cancel()
	if err := publish(call, change); err != nil {
		return false, err
	}
	if err := call.Err(); err != nil {
		return false, errors.Join(events.ErrUncertain, err)
	}
	var acknowledged int
	err = o.DB.QueryRowContext(ctx, `DELETE FROM codechuman_ai_outbox_v1
 WHERE slot_id=$1 AND revision=$2 AND attempt=$3 AND available_at>clock_timestamp()
 RETURNING 1`, change.Ref.ID, change.Ref.Revision, attempt).Scan(&acknowledged)
	if err != nil {
		return false, errors.Join(events.ErrUncertain, err)
	}
	return true, nil
}
