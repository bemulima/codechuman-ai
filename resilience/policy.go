// Package resilience bounds repeatable reads and isolates dependency outages.
// A retry policy cannot establish whether an external effect took place.
package resilience

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"
)

var (
	ErrInvalid     = errors.New("invalid resilience configuration")
	ErrUnavailable = errors.New("source unavailable")
	ErrExhausted   = errors.New("attempt budget exhausted")
)

// Policy counts the first attempt. Budget includes callbacks and backoff.
// AttemptTimeout is cooperative. All callbacks must respect cancellation.
type Policy struct {
	MaxAttempts    int
	AttemptTimeout time.Duration
	Budget         time.Duration
	Backoff        time.Duration
	MaxBackoff     time.Duration
}

type attemptKey struct{}

func (p Policy) Valid() bool {
	return p.MaxAttempts >= 1 && p.MaxAttempts <= 16 &&
		p.AttemptTimeout > 0 && p.AttemptTimeout <= p.Budget && p.Budget <= 24*time.Hour &&
		p.Backoff >= 0 && p.MaxBackoff >= p.Backoff && p.MaxBackoff <= p.Budget &&
		(p.MaxAttempts == 1 || p.Backoff > 0)
}

// SingleCause accepts a sentinel or an unbroken chain of single wrappers.
// A joined error can hide a simultaneous denial or an uncertain outcome.
func SingleCause(err error, causes ...error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		for _, cause := range causes {
			if err == cause {
				return true
			}
		}
	}
	return false
}

// Retryable reports a transient read failure. A saturated dependency or open
// circuit must shed load immediately. The parent context always takes priority.
func Retryable(err error) bool {
	return !SingleCause(err, ErrOpen, ErrSaturated) && SingleCause(err, ErrUnavailable, context.DeadlineExceeded)
}

func (p Policy) delay(previous int) time.Duration {
	d := p.Backoff
	for i := 1; i < previous && d < p.MaxBackoff; i++ {
		d = min(d*2, p.MaxBackoff)
	}
	// Equal jitter. The validated 24-hour ceiling prevents overflow.
	return d/2 + time.Duration(rand.Int64N(int64(d-d/2)+1))
}

// Wait checks the remaining attempt count and pauses before a retry. The
// caller supplies the total deadline. Pass zero before the first attempt.
func (p Policy) Wait(ctx context.Context, previous int) error {
	if !p.Valid() || previous < 0 {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if previous >= p.MaxAttempts {
		return ErrExhausted
	}
	if previous == 0 {
		return nil
	}
	timer := time.NewTimer(p.delay(previous))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

// Attempt calls fn once under a child deadline. A failure returned by the
// application wins over a simultaneous timeout so denials stay visible.
func (p Policy) Attempt(ctx context.Context, fn func(context.Context) error) error {
	if !p.Valid() || fn == nil {
		return ErrInvalid
	}
	call, cancel := context.WithTimeout(ctx, p.AttemptTimeout)
	defer cancel()
	if err := call.Err(); err != nil {
		return err
	}
	if err := fn(context.WithValue(call, attemptKey{}, true)); err != nil {
		return err
	}
	return call.Err()
}

// Read retries only pure reads. Never wrap generation, publishing or any
// externally observable write here. Only consume results on a nil return.
func (p Policy) Read(ctx context.Context, fn func(context.Context) error) error {
	if !p.Valid() || fn == nil {
		return ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, p.Budget)
	defer cancel()
	// A nested read (including a guarded capability source) inherits the
	// outer retry owner. Keep its shorter timeout without multiplying retries.
	if ctx.Value(attemptKey{}) != nil {
		return p.Attempt(ctx, fn)
	}
	for n := 0; ; n++ {
		if err := p.Wait(ctx, n); err != nil {
			return err
		}
		err := p.Attempt(ctx, fn)
		if !Retryable(err) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n+1 >= p.MaxAttempts {
			return err
		}
	}
}
