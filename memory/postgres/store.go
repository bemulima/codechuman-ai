// Package postgres stores current memory revisions in an application-owned
// PostgreSQL database. The application supplies the driver and migration.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/bemulima/codechuman-ai/memory"
)

// Schema is the optional v1 migration. It is never executed automatically.
//
//go:embed schema.sql
var Schema string

type Store struct{ DB *sql.DB }

var _ memory.Store = Store{}

const columns = `slot_id, revision, status, origin_digest, source_ref, source_revision,
 consent_ref, ticket_digest, expires_ms, value_json`

func scan(row *sql.Row) (memory.Record, time.Time, error) {
	var r memory.Record
	var now time.Time
	err := row.Scan(&r.Ref.ID, &r.Ref.Revision, &r.Status, &r.Origin, &r.Source.Ref, &r.Source.Revision,
		&r.ConsentRef, &r.Digest, &r.ExpiresMS, &r.ValueJSON, &now)
	return r, now, err
}

func (s Store) Load(ctx context.Context, id string) (memory.Record, error) {
	if s.DB == nil || !memory.ValidSlotID(id) {
		return memory.Record{}, memory.ErrInvalid
	}
	r, now, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+columns+`, clock_timestamp()
 FROM codechuman_ai_memory_v1 WHERE slot_id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return memory.Record{}, memory.ErrNotFound
	}
	if err != nil {
		return memory.Record{}, err
	}
	return r.At(now)
}

func (s Store) Save(ctx context.Context, next memory.Record) error {
	if s.DB == nil || !next.Valid() {
		return memory.ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	args := []any{next.Ref.ID, next.Ref.Revision, next.Status, next.Origin, next.Source.Ref, next.Source.Revision,
		next.ConsentRef, next.Digest, next.ExpiresMS, next.ValueJSON}
	// An insert remains private until the same deadline and replay checks
	// as updates have passed. Only revision one can create a slot.
	if next.Ref.Revision == 1 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO codechuman_ai_memory_v1 (`+columns+`)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (slot_id) DO NOTHING`, args...); err != nil {
			return err
		}
	}
	// Compute time after any lock wait, including a concurrent first insert.
	current, now, err := scan(tx.QueryRowContext(ctx, `WITH locked AS MATERIALIZED (
 SELECT `+columns+` FROM codechuman_ai_memory_v1 WHERE slot_id=$1 FOR UPDATE
 ) SELECT `+columns+`,clock_timestamp() FROM locked`, next.Ref.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return memory.ErrConflict
	}
	if err != nil {
		return err
	}
	change, err := memory.CheckTransition(current, next, now)
	if err != nil {
		return err
	}
	if change {
		_, err = tx.ExecContext(ctx, `UPDATE codechuman_ai_memory_v1
 SET revision=$2, status=$3, origin_digest=$4, source_ref=$5, source_revision=$6,
 consent_ref=$7, ticket_digest=$8, expires_ms=$9, value_json=$10 WHERE slot_id=$1`, args...)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
