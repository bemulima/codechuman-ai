// Package search ranks a bounded set of authorized memory references.
// An external index can influence order, never supply a fact or a permission.
package search

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bemulima/codechuman-ai/memory"
)

var (
	ErrInvalid     = errors.New("invalid search request")
	ErrUnavailable = errors.New("search index unavailable")
	ErrResponse    = errors.New("invalid index response")
)

const (
	MaxSlots      = 32
	MaxDimensions = 4096
	MaxTextBytes  = 4096
)

// Query selects full text, nearest neighbors, or both for hybrid ranking.
// The host supplies any embeddings. Use the same model for query and document.
type Query struct {
	Text   string
	Vector []float32
	Limit  int
}

func validText(s string) bool {
	return len(s) <= MaxTextBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.TrimSpace(s) != ""
}

func validVector(v []float32) bool {
	if len(v) == 0 || len(v) > MaxDimensions {
		return false
	}
	nonzero := false
	for _, x := range v {
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return false
		}
		if x != 0 {
			nonzero = true
		}
	}
	return nonzero
}

func (q Query) Valid() bool {
	return q.Limit > 0 && q.Limit <= MaxSlots && (q.Text != "" || len(q.Vector) > 0) &&
		(q.Text == "" || validText(q.Text)) && (len(q.Vector) == 0 || validVector(q.Vector))
}

// Projection contains only what the host has explicitly approved for export.
// ID must be positive, stable on retries and unique per slot revision.
type Projection struct {
	ID     int64
	Text   string
	Vector []float32
}

type Document struct {
	Ref memory.Ref
	Projection
	ExpiresAt time.Time
}

func (d Document) Valid() bool {
	return d.Ref.Valid() && d.ID > 0 && d.ExpiresAt.UnixMilli() > 0 &&
		(d.Text != "" || len(d.Vector) > 0) && (d.Text == "" || validText(d.Text)) && (len(d.Vector) == 0 || validVector(d.Vector))
}

// Ranker must constrain its search to allowed references and honor cancellation.
type Ranker interface {
	Rank(context.Context, Query, []memory.Ref) ([]memory.Ref, error)
}

// Writer must make Put idempotent and Remove revision-bounded. Removing
// through revision N must preserve N+1, even during delayed delivery.
type Writer interface {
	Put(context.Context, Document) error
	Remove(ctx context.Context, through memory.Ref) error
}

// Policy controls index use separately from permission to read the fact.
// Return false for an excluded revision and an error for an unavailable check.
type Policy func(context.Context, memory.Slot, memory.Ref) (bool, error)

// Finder searches only explicit slots within one authenticated scope.
// Authorize must approve disclosing the query and vector to this index.
type Finder[T any] struct {
	Engine    memory.Engine[T]
	Index     Ranker
	Allow     Policy
	Authorize func(context.Context, memory.Scope, Query) error
}

func (f Finder[T]) Find(ctx context.Context, q Query, slots []memory.Slot) ([]memory.Fact[T], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !q.Valid() || len(slots) == 0 || len(slots) > MaxSlots || f.Authorize == nil || f.Allow == nil {
		return nil, ErrInvalid
	}
	if f.Index == nil {
		return nil, ErrUnavailable
	}
	for _, slot := range slots {
		if slot.Scope != slots[0].Scope {
			return nil, ErrInvalid
		}
	}
	q.Vector = slices.Clone(q.Vector)
	if err := f.Authorize(ctx, slots[0].Scope, q); err != nil {
		return nil, err
	}
	// Build the allowlist from current, authorized records. Omit missing
	// facts. Other errors abort the request instead of exposing partial data.
	allowed := make(map[memory.Ref]memory.Slot)
	var refs []memory.Ref
	for _, slot := range slots {
		fact, err := f.Engine.Recall(ctx, slot)
		if err == memory.ErrNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		if _, seen := allowed[fact.Ref]; seen {
			continue
		}
		ok, err := f.Allow(ctx, slot, fact.Ref)
		if err != nil {
			return nil, err
		}
		if ok {
			allowed[fact.Ref] = slot
			refs = append(refs, fact.Ref)
		}
	}
	if len(refs) == 0 {
		return nil, ctx.Err()
	}
	hits, err := f.Index.Rank(ctx, q, refs)
	if err != nil {
		return nil, err
	}
	if len(hits) > q.Limit {
		return nil, ErrResponse
	}
	var result []memory.Fact[T]
	for _, hit := range hits {
		slot, ok := allowed[hit]
		if !ok {
			continue
		}
		delete(allowed, hit)
		ok, err := f.Allow(ctx, slot, hit)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		fact, err := f.Engine.Resolve(ctx, slot, hit)
		if err == memory.ErrNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		result = append(result, fact)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
