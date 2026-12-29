// Package postgres implements checkpoint.Store over a host-owned database/sql
// pool. The application supplies a PostgreSQL driver and controls migrations.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
)

// Schema is the initial migration. This package never runs it automatically.
//
//go:embed schema.sql
var Schema string

// Store uses the pool's trusted search_path. All connections must resolve
// the same table. Multiple applications can share a pool with their own stores.
type Store struct{ DB *sql.DB }

var _ checkpoint.TimedStore = Store{}

// Acquire admits or reclaims an execution in one short transaction. Row locks
// end before application code runs. Only the database clock governs expiry.
func (s Store) Acquire(ctx context.Context, b checkpoint.Binding, ttl time.Duration) (checkpoint.Lease, error) {
	return s.acquire(ctx, b, ttl, false)
}

func (s Store) AcquireExisting(ctx context.Context, b checkpoint.Binding, ttl time.Duration) (checkpoint.Lease, error) {
	return s.acquire(ctx, b, ttl, true)
}

func (s Store) acquire(ctx context.Context, b checkpoint.Binding, ttl time.Duration, existing bool) (checkpoint.Lease, error) {
	if s.DB == nil || !b.Valid() || !checkpoint.ValidTTL(ttl) {
		return checkpoint.Lease{}, checkpoint.ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return checkpoint.Lease{}, err
	}
	defer tx.Rollback()
	if !existing {
		_, err = tx.ExecContext(ctx, `
		INSERT INTO codechuman_ai_checkpoint_v1 (run_key, fingerprint)
		VALUES ($1, $2) ON CONFLICT (run_key) DO NOTHING`, b.Key, b.Fingerprint)
		if err != nil {
			return checkpoint.Lease{}, err
		}
	}
	var fingerprint string
	var state checkpoint.State
	var revision int64
	err = tx.QueryRowContext(ctx, `
		SELECT fingerprint, step, result_ref, done, revision FROM codechuman_ai_checkpoint_v1
		WHERE run_key=$1 FOR UPDATE`, b.Key).Scan(&fingerprint, &state.Step, &state.Ref, &state.Done, &revision)
	switch {
	case errors.Is(err, sql.ErrNoRows) && existing:
		return checkpoint.Lease{}, checkpoint.ErrNotFound
	case err != nil:
		return checkpoint.Lease{}, err
	case fingerprint != b.Fingerprint:
		return checkpoint.Lease{}, checkpoint.ErrConflict
	case state != (checkpoint.State{}) && !state.Valid():
		return checkpoint.Lease{}, checkpoint.ErrInvalid
	case state.Done && existing:
		return checkpoint.Lease{Binding: b, State: state, Revision: revision}, nil
	case state.Done:
		return checkpoint.Lease{}, checkpoint.ErrCompleted
	}
	l := checkpoint.Lease{Binding: b, State: state}
	err = tx.QueryRowContext(ctx, `
		UPDATE codechuman_ai_checkpoint_v1
		SET revision=revision+1, lease_until=clock_timestamp()+$2::bigint*interval '1 millisecond',
		    updated_at=clock_timestamp()
		WHERE run_key=$1 AND (lease_until IS NULL OR lease_until<=clock_timestamp())
		RETURNING revision`, b.Key, ttl.Milliseconds()).Scan(&l.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return checkpoint.Lease{}, checkpoint.ErrBusy
	}
	if err != nil {
		return checkpoint.Lease{}, err
	}
	if err := tx.Commit(); err != nil {
		return checkpoint.Lease{}, err
	}
	return l, nil
}

func (s Store) Save(ctx context.Context, l checkpoint.Lease, next checkpoint.State) (checkpoint.Lease, error) {
	if !next.Valid() {
		return checkpoint.Lease{}, checkpoint.ErrInvalid
	}
	return s.update(ctx, l, next, false, nil, checkpoint.State{})
}

func (s Store) SaveUntil(ctx context.Context, l checkpoint.Lease, next checkpoint.State, until time.Time, expired checkpoint.State) (checkpoint.Lease, error) {
	if !checkpoint.ValidDeadline(until) || !next.Valid() || !expired.Valid() {
		return checkpoint.Lease{}, checkpoint.ErrInvalid
	}
	return s.update(ctx, l, next, false, &until, expired)
}

func (s Store) Release(ctx context.Context, l checkpoint.Lease) error {
	_, err := s.update(ctx, l, l.State, true, nil, checkpoint.State{})
	return err
}

func (s Store) update(ctx context.Context, l checkpoint.Lease, next checkpoint.State, release bool, until *time.Time, expired checkpoint.State) (checkpoint.Lease, error) {
	if s.DB == nil || !l.Valid() {
		return checkpoint.Lease{}, checkpoint.ErrInvalid
	}
	// Take the lock before testing the deadline. A writer that waited for
	// another transaction must not pass a check made before the wait.
	const query = `
		WITH locked AS MATERIALIZED (
			SELECT run_key, lease_until FROM codechuman_ai_checkpoint_v1
			WHERE run_key=$1 FOR UPDATE
		), checked AS MATERIALIZED (
			SELECT run_key, lease_until, clock_timestamp() AS checked_at FROM locked
		), decision AS (
			SELECT run_key, COALESCE(checked_at >= $10::timestamptz, false) AS expired
			FROM checked WHERE lease_until > checked_at
		)
		UPDATE codechuman_ai_checkpoint_v1 AS c
		SET step=CASE WHEN decision.expired THEN $11 ELSE $6 END,
		    result_ref=CASE WHEN decision.expired THEN $12 ELSE $7 END,
		    done=CASE WHEN decision.expired THEN $13::boolean ELSE $8::boolean END,
		    lease_until=CASE WHEN $9 OR (CASE WHEN decision.expired THEN $13 ELSE $8 END) THEN NULL ELSE c.lease_until END,
		    revision=c.revision+CASE WHEN $9 THEN 0 ELSE 1 END,
		    updated_at=clock_timestamp()
		FROM decision WHERE c.run_key=decision.run_key
		    AND c.fingerprint=$2 AND c.revision=$3 AND c.step=$4 AND c.result_ref=$5
		    AND NOT c.done
		RETURNING c.revision, c.step, c.result_ref, c.done`
	err := s.DB.QueryRowContext(ctx, query, l.Binding.Key, l.Binding.Fingerprint, l.Revision, l.State.Step, l.State.Ref,
		next.Step, next.Ref, next.Done, release, until, expired.Step, expired.Ref, expired.Done).Scan(&l.Revision, &l.State.Step, &l.State.Ref, &l.State.Done)
	if errors.Is(err, sql.ErrNoRows) {
		return checkpoint.Lease{}, checkpoint.ErrLost
	}
	if err != nil {
		return checkpoint.Lease{}, err
	}
	return l, nil
}
