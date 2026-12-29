package checkpoint

import (
	"context"
	"errors"
	"time"
)

// Run controls one attempt. Set TTL above the maximum permitted duration of
// the attempt. A crashed worker's lease can be reclaimed after that interval.
type Run struct {
	Store Store
	Scope Scope
	TTL   time.Duration
}

// Cursor belongs to a single Do callback. Use it synchronously. An unsuccessful
// save invalidates the cursor for the rest of the attempt.
type Cursor struct {
	store  Store
	lease  Lease
	failed error
}

func (c *Cursor) State() State { return c.lease.State }

// Binding identifies this execution for host-owned idempotency and receipts.
func (c *Cursor) Binding() Binding { return c.lease.Binding }

func (c *Cursor) Save(ctx context.Context, next State) error {
	return c.save(ctx, next, nil, State{})
}

// SaveUntil commits one of two states. Check State before dispatching an
// operation because an expired transition is also a successful save.
func (c *Cursor) SaveUntil(ctx context.Context, next State, until time.Time, expired State) error {
	return c.save(ctx, next, &until, expired)
}

func (c *Cursor) save(ctx context.Context, next State, until *time.Time, expired State) error {
	if c.failed != nil {
		return c.failed
	}
	if c.lease.State.Done {
		return ErrCompleted
	}
	var l Lease
	var err error
	if until == nil {
		l, err = c.store.Save(ctx, c.lease, next)
	} else if store, ok := c.store.(TimedStore); ok {
		l, err = store.SaveUntil(ctx, c.lease, next, *until, expired)
	} else {
		err = ErrInvalid
	}
	if err != nil {
		c.failed = err
		return err
	}
	c.lease = l
	return nil
}

// Do serializes one attempt and releases a nonterminal cursor on return.
// Each Save commits independently. There is no transaction around work and
// no retry on ambiguous outcomes. The host must authorize each invocation.
func (r Run) Do(ctx context.Context, definition, input any, work func(*Cursor) error) error {
	return r.do(ctx, definition, input, work, false)
}

// Resume only opens an existing execution. A terminal cursor allows inspection
// but rejects further saves. Requires a TimedStore.
func (r Run) Resume(ctx context.Context, definition, input any, work func(*Cursor) error) error {
	return r.do(ctx, definition, input, work, true)
}

func (r Run) do(ctx context.Context, definition, input any, work func(*Cursor) error, existing bool) (err error) {
	if r.Store == nil || work == nil || !ValidTTL(r.TTL) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := Bind(r.Scope, definition, input)
	if err != nil {
		return err
	}
	acquire := r.Store.Acquire
	if existing {
		store, ok := r.Store.(TimedStore)
		if !ok {
			return ErrInvalid
		}
		acquire = store.AcquireExisting
	}
	l, err := acquire(ctx, b, r.TTL)
	if err != nil {
		return err
	}
	c := &Cursor{store: r.Store, lease: l}
	defer func() {
		if c.lease.State.Done {
			return
		}
		// A canceled caller must not leave the next worker waiting for TTL.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if releaseErr := r.Store.Release(cleanup, c.lease); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	err = work(c)
	if c.failed != nil && !errors.Is(err, c.failed) {
		err = errors.Join(err, c.failed)
	}
	return err
}
