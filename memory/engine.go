package memory

import (
	"context"
	"encoding/json"
	"math"
	"time"
)

func (e Engine[T]) access(ctx context.Context, a Access) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.Store == nil || e.Authorize == nil || !a.Slot.valid() {
		return ErrInvalid
	}
	if err := e.Authorize(ctx, a); err != nil {
		return err
	}
	return ctx.Err()
}

func (e Engine[T]) load(ctx context.Context, slot Slot) (Record, error) {
	id := slot.id()
	r, err := e.Store.Load(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if r.Ref.ID != id || !r.Ref.Valid() {
		return Record{}, ErrInvalid
	}
	if r.Status == Expired {
		if r != (Record{Head: r.Head}) {
			return Record{}, ErrInvalid
		}
	} else if !r.Valid() {
		return Record{}, ErrInvalid
	}
	if r.Status == Confirmed && slot.Reach == ThreadOnly && r.Origin != slot.origin() {
		return Record{}, ErrInvalid
	}
	return r, nil
}

// verify checks authoritative evidence before decoding a private value.
// Round-trip through T to reject schema drift and mutated input.
func (e Engine[T]) verify(ctx context.Context, a Access, r Record) (T, error) {
	var zero, v T
	if e.Verify == nil || e.Validate == nil {
		return zero, ErrInvalid
	}
	proof := Evidence{Access: a, Source: r.Source, Ticket: r.ticket(), ConsentRef: r.ConsentRef, ExpiresAt: time.UnixMilli(r.ExpiresMS).UTC()}
	if err := e.Verify(ctx, proof); err != nil {
		return zero, err
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if err := json.Unmarshal([]byte(r.ValueJSON), &v); err != nil {
		return zero, ErrInvalid
	}
	if err := e.Validate(ctx, proof, v); err != nil {
		return zero, err
	}
	data, err := json.Marshal(v)
	if err != nil || string(data) != r.ValueJSON {
		return zero, ErrInvalid
	}
	if err := e.access(ctx, a); err != nil {
		return zero, err
	}
	return v, nil
}

func (c Candidate[T]) prepare() (Record, error) {
	if !c.Slot.valid() || c.Expected < 0 || c.Expected == math.MaxInt64 || !c.Source.valid() ||
		c.ExpiresAt.IsZero() || c.ExpiresAt.UTC().Year() > 9999 || c.ExpiresAt.UnixMilli() <= 0 {
		return Record{}, ErrInvalid
	}
	data, err := json.Marshal(c.Value)
	if err != nil || len(data) > MaxValueBytes || string(data) == "null" {
		return Record{}, ErrInvalid
	}
	r := Record{Head: Head{Ref: Ref{ID: c.Slot.id(), Revision: c.Expected + 1}, Status: Confirmed},
		Origin: c.Slot.origin(), Source: c.Source, ValueJSON: string(data), ExpiresMS: c.ExpiresAt.UnixMilli()}
	r.Digest = r.ticket().Digest
	return r, nil
}

// Propose validates a candidate without persisting it. A rejected or
// abandoned suggestion does not change an existing confirmed fact.
func (e Engine[T]) Propose(ctx context.Context, c Candidate[T]) (Ticket, error) {
	a := Access{Slot: c.Slot, Operation: Propose}
	if err := e.access(ctx, a); err != nil {
		return Ticket{}, err
	}
	r, err := c.prepare()
	if err != nil {
		return Ticket{}, err
	}
	if time.Now().UnixMilli() >= r.ExpiresMS {
		return Ticket{}, ErrExpired
	}
	current, err := e.load(ctx, c.Slot)
	if err != nil && err != ErrNotFound {
		return Ticket{}, err
	}
	if current.Ref.Revision != c.Expected {
		return Ticket{}, ErrConflict
	}
	if _, err := e.verify(ctx, a, r); err != nil {
		return Ticket{}, err
	}
	return r.ticket(), nil
}

// Confirm requires current source access and a verified host decision bound
// to the exact candidate. Reuse the same inputs after a lost acknowledgement.
func (e Engine[T]) Confirm(ctx context.Context, c Candidate[T], consent Consent) (Ref, error) {
	a := Access{Slot: c.Slot, Operation: Confirm}
	if err := e.access(ctx, a); err != nil {
		return Ref{}, err
	}
	r, err := c.prepare()
	if err != nil {
		return Ref{}, err
	}
	if !handle.MatchString(consent.Ref) || consent.Ticket != r.ticket() {
		return Ref{}, ErrConsent
	}
	r.ConsentRef = consent.Ref
	if _, err := e.verify(ctx, a, r); err != nil {
		return Ref{}, err
	}
	if err := e.Store.Save(ctx, r); err != nil {
		return Ref{}, err
	}
	return r.Ref, nil
}

// Inspect returns metadata for authorized management, including the latest
// revision after revocation, forgetting or expiry. It never returns a value.
func (e Engine[T]) Inspect(ctx context.Context, slot Slot) (Head, error) {
	if err := e.access(ctx, Access{Slot: slot, Operation: Inspect}); err != nil {
		return Head{}, err
	}
	r, err := e.load(ctx, slot)
	if err != nil {
		return Head{}, err
	}
	return r.Head, nil
}

// Recall reads one structured key without an index.
func (e Engine[T]) Recall(ctx context.Context, slot Slot) (Fact[T], error) {
	return e.read(ctx, slot, nil)
}

// Resolve revalidates an exact reference from a cache or index. Stale hits
// never silently select a replacement. Only the authoritative value is used.
func (e Engine[T]) Resolve(ctx context.Context, slot Slot, ref Ref) (Fact[T], error) {
	return e.read(ctx, slot, &ref)
}

func (e Engine[T]) read(ctx context.Context, slot Slot, expected *Ref) (Fact[T], error) {
	a := Access{Slot: slot, Operation: Recall}
	if err := e.access(ctx, a); err != nil {
		return Fact[T]{}, err
	}
	if expected != nil && (!expected.Valid() || expected.ID != slot.id()) {
		return Fact[T]{}, ErrNotFound
	}
	r, err := e.load(ctx, slot)
	if err != nil {
		return Fact[T]{}, err
	}
	if r.Status != Confirmed || expected != nil && r.Ref != *expected {
		return Fact[T]{}, ErrNotFound
	}
	v, err := e.verify(ctx, a, r)
	if err != nil {
		return Fact[T]{}, err
	}
	// A concurrent correction, revocation or expiry during the owner's checks
	// invalidates this result even if the first lookup was a hit.
	final, err := e.load(ctx, slot)
	if err != nil {
		return Fact[T]{}, err
	}
	if final != r {
		return Fact[T]{}, ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return Fact[T]{}, err
	}
	return Fact[T]{Ref: r.Ref, Source: r.Source, Value: v, ExpiresAt: time.UnixMilli(r.ExpiresMS).UTC()}, nil
}

// Revoke withdraws consent and clears the value and evidence references.
func (e Engine[T]) Revoke(ctx context.Context, slot Slot, ref Ref) (Ref, error) {
	return e.clear(ctx, slot, ref, Revoke, Revoked)
}

// Forget clears a confirmed, expired or revoked fact. Only a value-free
// revision marker survives, preventing replay of an old confirmation.
func (e Engine[T]) Forget(ctx context.Context, slot Slot, ref Ref) (Ref, error) {
	return e.clear(ctx, slot, ref, Forget, Forgotten)
}

func (e Engine[T]) clear(ctx context.Context, slot Slot, ref Ref, op Operation, status Status) (Ref, error) {
	if err := e.access(ctx, Access{Slot: slot, Operation: op}); err != nil {
		return Ref{}, err
	}
	if !ref.Valid() || ref.ID != slot.id() || ref.Revision == math.MaxInt64 {
		return Ref{}, ErrConflict
	}
	ref.Revision++
	if err := e.Store.Save(ctx, Record{Head: Head{Ref: ref, Status: status}}); err != nil {
		return Ref{}, err
	}
	return ref, nil
}
