package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/bemulima/codechuman-ai/memory"
	"github.com/bemulima/codechuman-ai/memory/postgres"
)

func TestRejectInvalidCallsBeforeDatabaseAccess(t *testing.T) {
	ctx := context.Background()
	id := strings.Repeat("a", 64)
	s := postgres.Store{}
	if _, err := s.Load(ctx, id); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal(err)
	}
	marker := memory.Record{Head: memory.Head{Ref: memory.Ref{ID: id, Revision: 2}, Status: memory.Forgotten}}
	if err := s.Save(ctx, marker); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal(err)
	}
	s.DB = &sql.DB{} // unusable pool
	if _, err := s.Load(ctx, "invalid"); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal(err)
	}
	marker.ValueJSON = `"leftover"`
	if err := s.Save(ctx, marker); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal(err)
	}
}
