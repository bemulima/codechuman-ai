package checkpoint

import (
	"context"
	"sync"
	"time"
)

// Memory is a process-local Store for tests and development. Its zero value
// is ready for use. It cannot provide recovery across process restarts.
type Memory struct {
	mu    sync.Mutex
	rows  map[string]entry
	clock func() time.Time
}

type entry struct {
	lease Lease
	until time.Time
}

func (m *Memory) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}

func (m *Memory) Acquire(ctx context.Context, b Binding, ttl time.Duration) (Lease, error) {
	return m.acquire(ctx, b, ttl, false)
}

func (m *Memory) AcquireExisting(ctx context.Context, b Binding, ttl time.Duration) (Lease, error) {
	return m.acquire(ctx, b, ttl, true)
}

func (m *Memory) acquire(ctx context.Context, b Binding, ttl time.Duration, existing bool) (Lease, error) {
	if m == nil || !b.Valid() || !ValidTTL(ttl) {
		return Lease{}, ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Lease{}, err
	}
	if m.rows == nil {
		m.rows = make(map[string]entry)
	}
	now := m.now()
	e, found := m.rows[b.Key]
	if existing && !found {
		return Lease{}, ErrNotFound
	}
	if found {
		switch {
		case e.lease.Binding != b:
			return Lease{}, ErrConflict
		case e.lease.State.Done && existing:
			return e.lease, nil
		case e.lease.State.Done:
			return Lease{}, ErrCompleted
		case now.Before(e.until):
			return Lease{}, ErrBusy
		}
	}
	e.lease.Binding = b
	e.lease.Revision++
	e.until = now.Add(ttl)
	m.rows[b.Key] = e
	return e.lease, nil
}

func (m *Memory) Save(ctx context.Context, l Lease, next State) (Lease, error) {
	if !next.Valid() {
		return Lease{}, ErrInvalid
	}
	return m.update(ctx, l, &next, time.Time{}, State{})
}

func (m *Memory) SaveUntil(ctx context.Context, l Lease, next State, until time.Time, expired State) (Lease, error) {
	if !ValidDeadline(until) || !next.Valid() || !expired.Valid() {
		return Lease{}, ErrInvalid
	}
	return m.update(ctx, l, &next, until, expired)
}

func (m *Memory) Release(ctx context.Context, l Lease) error {
	_, err := m.update(ctx, l, nil, time.Time{}, State{})
	return err
}

func (m *Memory) update(ctx context.Context, l Lease, next *State, until time.Time, expired State) (Lease, error) {
	if m == nil || !l.Valid() {
		return Lease{}, ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Lease{}, err
	}
	e, ok := m.rows[l.Binding.Key]
	now := m.now()
	if !ok || e.lease != l || !now.Before(e.until) {
		return Lease{}, ErrLost
	}
	if !until.IsZero() && !now.Before(until) {
		next = &expired
	}
	if next != nil {
		e.lease.State = *next
		e.lease.Revision++
	}
	if next == nil || next.Done {
		e.until = time.Time{}
	}
	m.rows[l.Binding.Key] = e
	return e.lease, nil
}
