package search

import (
	"context"
	"errors"

	"github.com/bemulima/codechuman-ai/events"
	"github.com/bemulima/codechuman-ai/memory"
)

// Projector resolves notifications using the host's private slot catalogue.
// Keep that mapping available for cleanup. Project must return a stable
// approved projection for this exact revision, never an entire conversation.
type Projector[T any] struct {
	Engine  memory.Engine[T]
	Index   Writer
	Slot    func(context.Context, string) (memory.Slot, error)
	Allow   Policy
	Project func(context.Context, memory.Slot, memory.Fact[T]) (Projection, error)
}

// Publish can be used directly by the outbox or after consuming a broker
// notification. Delayed events can clean up old revisions but cannot publish
// old content or remove a newer document.
func (p Projector[T]) Publish(ctx context.Context, c events.Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.Valid() || p.Slot == nil || p.Index == nil {
		return ErrInvalid
	}
	slot, err := p.Slot(ctx, c.Ref.ID)
	if err != nil {
		return err
	}
	head, err := p.Engine.Inspect(ctx, slot)
	if err != nil {
		return err
	}
	if head.Ref.ID != c.Ref.ID || head.Ref.Revision < c.Ref.Revision {
		return memory.ErrConflict
	}
	if head.Status != memory.Confirmed {
		return p.Index.Remove(ctx, head.Ref)
	}
	if head.Ref != c.Ref {
		return p.Index.Remove(ctx, c.Ref)
	}
	if c.Status != memory.Confirmed {
		return memory.ErrConflict
	}
	if p.Allow == nil || p.Project == nil {
		return ErrInvalid
	}
	ok, err := p.Allow(ctx, slot, c.Ref)
	if err != nil {
		return err
	}
	if !ok {
		return p.Index.Remove(ctx, c.Ref)
	}
	fact, err := p.Engine.Resolve(ctx, slot, c.Ref)
	if err == memory.ErrNotFound {
		return p.Index.Remove(ctx, c.Ref)
	}
	if err != nil {
		return err
	}
	projection, err := p.Project(ctx, slot, fact)
	if err != nil {
		return err
	}
	doc := Document{Ref: c.Ref, Projection: projection, ExpiresAt: fact.ExpiresAt}
	if !doc.Valid() {
		return ErrInvalid
	}
	// Expensive embedding work may have outlived consent.
	if ok, err := p.current(ctx, slot, c.Ref); err != nil {
		return err
	} else if !ok {
		return p.Index.Remove(ctx, c.Ref)
	}
	if err := p.Index.Put(ctx, doc); err != nil {
		return err
	}
	// A concurrent withdrawal can finish while the index is accepting a write.
	ok, err = p.current(ctx, slot, c.Ref)
	if err != nil {
		return errors.Join(err, p.Index.Remove(ctx, c.Ref))
	}
	if !ok {
		return p.Index.Remove(ctx, c.Ref)
	}
	if c.Ref.Revision > 1 {
		prior := c.Ref
		prior.Revision--
		return p.Index.Remove(ctx, prior)
	}
	return nil
}

func (p Projector[T]) current(ctx context.Context, slot memory.Slot, ref memory.Ref) (bool, error) {
	ok, err := p.Allow(ctx, slot, ref)
	if err != nil || !ok {
		return false, err
	}
	_, err = p.Engine.Resolve(ctx, slot, ref)
	if err == memory.ErrNotFound {
		return false, nil
	}
	return err == nil, err
}
