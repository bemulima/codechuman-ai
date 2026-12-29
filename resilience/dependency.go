package resilience

import (
	"context"
	"fmt"
	"sync"
	"time"
)

var (
	ErrOpen      = fmt.Errorf("circuit open: %w", ErrUnavailable)
	ErrSaturated = fmt.Errorf("concurrency limit reached: %w", ErrUnavailable)
)

// Dependency is a process-local concurrency limit and circuit breaker.
// Share a pointer between operations backed by the same upstream dependency.
// Each unrelated upstream needs its own instance.
type Dependency struct {
	mu               sync.Mutex
	limit, threshold int
	cooldown         time.Duration
	now              func() time.Time
	active, failures int
	generation       uint64
	until            time.Time
	probing          bool
}

func NewDependency(limit, threshold int, cooldown time.Duration) (*Dependency, error) {
	if limit < 1 || threshold < 1 || cooldown <= 0 {
		return nil, ErrInvalid
	}
	return &Dependency{limit: limit, threshold: threshold, cooldown: cooldown, now: time.Now}, nil
}

func (d *Dependency) acquire() (uint64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.probing || d.now().Before(d.until) {
		return 0, ErrOpen
	}
	if d.active >= d.limit {
		return 0, ErrSaturated
	}
	if !d.until.IsZero() {
		d.probing = true
	}
	d.active++
	return d.generation, nil
}

func (d *Dependency) finish(generation uint64, success, outage bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active--
	if generation != d.generation {
		return
	}
	probe := d.probing
	d.probing = false
	if success {
		d.failures = 0
		d.until = time.Time{}
		return
	}
	if !outage {
		return
	}
	d.failures++
	if probe || d.failures >= d.threshold {
		d.generation++
		d.until = d.now().Add(d.cooldown)
	}
}

// Call admits at most one probe after cooldown. It never waits for a slot
// and never retries fn. A panic or cancellation still releases the slot.
func (d *Dependency) Call(ctx context.Context, fn func(context.Context) error) (err error) {
	if d == nil || d.now == nil || fn == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	generation, err := d.acquire()
	if err != nil {
		return err
	}
	completed := false
	defer func() { d.finish(generation, completed && err == nil, completed && Retryable(err)) }()
	err = fn(ctx)
	if err == nil {
		err = ctx.Err()
	}
	completed = true
	return err
}
