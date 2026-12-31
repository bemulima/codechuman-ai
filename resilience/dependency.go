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
	maxWait          time.Duration
	changed          chan struct{}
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

// NewWaitingDependency allows a saturated dependency to wait up to maxWait
// per attempt. Zero preserves immediate rejection. Open circuits never queue.
func NewWaitingDependency(limit, threshold int, cooldown, maxWait time.Duration) (*Dependency, error) {
	if maxWait < 0 {
		return nil, ErrInvalid
	}
	d, err := NewDependency(limit, threshold, cooldown)
	if err != nil {
		return nil, err
	}
	d.maxWait = maxWait
	return d, nil
}

func (d *Dependency) acquire(ctx context.Context) (uint64, error) {
	var timer *time.Timer
	var end time.Time
	for {
		d.mu.Lock()
		if err := ctx.Err(); err != nil {
			d.mu.Unlock()
			return 0, err
		}
		if d.probing || d.now().Before(d.until) {
			d.mu.Unlock()
			return 0, ErrOpen
		}
		if timer != nil && !time.Now().Before(end) {
			d.mu.Unlock()
			return 0, ErrSaturated
		}
		if d.active < d.limit {
			if !d.until.IsZero() {
				d.probing = true
			}
			d.active++
			generation := d.generation
			d.mu.Unlock()
			return generation, nil
		}
		if d.maxWait == 0 {
			d.mu.Unlock()
			return 0, ErrSaturated
		}
		if timer == nil {
			end = time.Now().Add(d.maxWait)
			timer = time.NewTimer(d.maxWait)
			defer timer.Stop()
		}
		// Subscribe under the same lock as the capacity check so a release
		// cannot be missed. Recheck both the circuit and capacity on wake.
		if d.changed == nil {
			d.changed = make(chan struct{})
		}
		changed := d.changed
		d.mu.Unlock()
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-timer.C:
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, ErrSaturated
		case <-changed:
		}
	}
}

func (d *Dependency) finish(generation uint64, success, outage bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active--
	if d.changed != nil {
		close(d.changed)
		d.changed = nil
	}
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

// Call admits at most one probe after cooldown. Only NewWaitingDependency
// can wait for capacity. Call never retries fn. A panic or cancellation still releases the slot.
func (d *Dependency) Call(ctx context.Context, fn func(context.Context) error) (err error) {
	if d == nil || d.now == nil || fn == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	generation, err := d.acquire(ctx)
	if err != nil {
		return err
	}
	completed := false
	defer func() { d.finish(generation, completed && err == nil, completed && Retryable(err)) }()
	if err = ctx.Err(); err != nil {
		return err
	}
	err = fn(ctx)
	if err == nil {
		err = ctx.Err()
	}
	completed = true
	return err
}
