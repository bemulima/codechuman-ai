// Package budget tracks host-estimated token reservations for one attempt.
// It performs no tokenization, model calls, retries or persistent accounting.
package budget

import (
	"errors"
	"sync"
)

var (
	ErrInvalid = errors.New("invalid budget input")
	ErrLimit   = errors.New("attempt limit reached")
	ErrForeign = errors.New("reservation belongs to another attempt")
	ErrSettled = errors.New("reservation already settled")
)

// Limits bounds outgoing requests, their cumulative wire bytes and total tokens.
type Limits struct{ Calls, Bytes, Tokens int64 }

// Usage counts cached input as a subset of Input.
type Usage struct{ Input, CachedInput, Output int64 }

// Snapshot separates fresh calls, cache hits, missing telemetry and receipt lookups.
type Snapshot struct {
	Calls, Bytes, Reserved, Reported, CacheHits, Unknown, Replays int64
	Usage
	Exceeded bool
}

// Attempt is safe to share across goroutines. Create a new one for each attempt.
type Attempt struct{ state *ledger }
type ledger struct {
	sync.Mutex
	limits Limits
	totals Snapshot
}

// Ticket identifies a single POST. Copies refer to the same reservation.
type Ticket struct{ entry *reservation }
type reservation struct {
	owner   *ledger
	tokens  int64
	settled bool
}

func New(l Limits) (Attempt, error) {
	if l.Calls <= 0 || l.Bytes <= 0 || l.Tokens <= 0 {
		return Attempt{}, ErrInvalid
	}
	return Attempt{&ledger{limits: l}}, nil
}

// Reserve charges a call and its bytes immediately. Include all input,
// framing and expected output in tokens. No charge is made on rejection.
func (a Attempt) Reserve(bytes, tokens int64) (Ticket, error) {
	b := a.state
	if b == nil || bytes <= 0 || tokens <= 0 {
		return Ticket{}, ErrInvalid
	}
	b.Lock()
	defer b.Unlock()
	s := &b.totals
	if s.Exceeded || s.Calls >= b.limits.Calls || bytes > b.limits.Bytes-s.Bytes || tokens > b.limits.Tokens-s.Input-s.Output-s.Reserved {
		return Ticket{}, ErrLimit
	}
	s.Calls++
	s.Bytes += bytes
	s.Reserved += tokens
	return Ticket{&reservation{owner: b, tokens: tokens}}, nil
}

// Report records one fresh response. Missing telemetry (nil) retains the
// estimate. Invalid telemetry is rejected without releasing the reservation.
func (a Attempt) Report(t Ticket, u *Usage) error { return a.settle(t, u, false) }

// CacheHit releases the estimate without recording fresh model usage.
func (a Attempt) CacheHit(t Ticket) error { return a.settle(t, nil, true) }

func (a Attempt) settle(t Ticket, u *Usage, cached bool) error {
	b, r := a.state, t.entry
	if b == nil || r == nil {
		return ErrInvalid
	}
	if r.owner != b {
		return ErrForeign
	}
	b.Lock()
	defer b.Unlock()
	if r.settled {
		return ErrSettled
	}
	s := &b.totals
	if u != nil && (u.Input < 0 || u.CachedInput < 0 || u.CachedInput > u.Input || u.Output < 0) {
		return ErrInvalid
	}
	r.settled = true
	if cached {
		s.CacheHits++
		s.Reserved -= r.tokens
		return nil
	}
	if u == nil {
		s.Unknown++
		return nil
	}
	s.Reserved -= r.tokens
	s.Reported++
	s.Input = add(s.Input, u.Input, &s.Exceeded)
	s.CachedInput = add(s.CachedInput, u.CachedInput, &s.Exceeded)
	s.Output = add(s.Output, u.Output, &s.Exceeded)
	// An outstanding estimate may still be released by a cache hit.
	// Reserve checks it on every request. Only actual overuse is permanent.
	if s.Input > b.limits.Tokens-s.Output {
		s.Exceeded = true
	}
	return nil
}

func add(a, b int64, overflow *bool) int64 {
	const max = 1<<63 - 1
	if b > max-a {
		*overflow = true
		return max
	}
	return a + b
}

// Replay records a receipt lookup, never a new POST.
func (a Attempt) Replay() {
	if a.state == nil {
		return
	}
	b := a.state
	b.Lock()
	defer b.Unlock()
	if b.totals.Replays < 1<<63-1 {
		b.totals.Replays++
	}
}

// Snapshot returns a consistent copy without exposing internal state.
func (a Attempt) Snapshot() Snapshot {
	b := a.state
	if b == nil {
		return Snapshot{}
	}
	b.Lock()
	defer b.Unlock()
	return b.totals
}
