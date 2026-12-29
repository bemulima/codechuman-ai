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

var _ checkpoint.Store = Store{}

// Acquire admits or reclaims an execution in one short transaction. Row locks
// end before application code runs. Only the database clock governs expiry.
func (s Store) Acquire(ctx context.Context, b checkpoint.Binding, ttl time.Duration) (checkpoint.Lease, error) {
	if s.DB == nil || !b.Valid() || !checkpoint.ValidTTL(ttl) {
		return checkpoint.Lease{}, checkpoint.ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return checkpoint.Lease{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO codechuman_ai_checkpoint_v1 (run_key, fingerprint)
		VALUES ($1, $2) ON CONFLICT (run_key) DO NOTHING`, b.Key, b.Fingerprint)
	if err != nil {
		return checkpoint.Lease{}, err
	}
	var fingerprint string
	var state checkpoint.State
	err = tx.QueryRowContext(ctx, `
		SELECT fingerprint, step, result_ref, done FROM codechuman_ai_checkpoint_v1
		WHERE run_key=$1 FOR UPDATE`, b.Key).Scan(&fingerprint, &state.Step, &state.Ref, &state.Done)
	switch {
	case err != nil:
		return checkpoint.Lease{}, err
	case fingerprint != b.Fingerprint:
		return checkpoint.Lease{}, checkpoint.ErrConflict
	case state.Done:
		return checkpoint.Lease{}, checkpoint.ErrCompleted
	case state != (checkpoint.State{}) && !state.Valid():
		return checkpoint.Lease{}, checkpoint.ErrInvalid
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
	return s.update(ctx, l, next, false)
}

func (s Store) Release(ctx context.Context, l checkpoint.Lease) error {
	_, err := s.update(ctx, l, l.State, true)
	return err
}

func (s Store) update(ctx context.Context, l checkpoint.Lease, next checkpoint.State, release bool) (checkpoint.Lease, error) {
	if s.DB == nil || !l.Valid() {
		return checkpoint.Lease{}, checkpoint.ErrInvalid
	}
	// Take the lock before testing the deadline. A writer that waited for
	// another transaction must not pass a check made before the wait.
	const query = `
		WITH locked AS MATERIALIZED (
			SELECT run_key, lease_until FROM codechuman_ai_checkpoint_v1
			WHERE run_key=$1 FOR UPDATE
		)
		UPDATE codechuman_ai_checkpoint_v1 AS c
		SET step=$6, result_ref=$7, done=$8,
		    lease_until=CASE WHEN $9 OR $8 THEN NULL ELSE c.lease_until END,
		    revision=c.revision+CASE WHEN $9 THEN 0 ELSE 1 END,
		    updated_at=clock_timestamp()
		FROM locked WHERE c.run_key=locked.run_key
		    AND c.fingerprint=$2 AND c.revision=$3 AND c.step=$4 AND c.result_ref=$5
		    AND NOT c.done AND locked.lease_until > clock_timestamp()
		RETURNING c.revision`
	err := s.DB.QueryRowContext(ctx, query, l.Binding.Key, l.Binding.Fingerprint, l.Revision, l.State.Step, l.State.Ref,
		next.Step, next.Ref, next.Done, release).Scan(&l.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return checkpoint.Lease{}, checkpoint.ErrLost
	}
	if err != nil {
		return checkpoint.Lease{}, err
	}
	l.State = next
	return l, nil
}
