package capability

import (
	"context"

	"github.com/bemulima/codechuman-ai/resilience"
)

// Protect bounds a repeatable source check. A local timeout is an outage only
// while the caller remains active. Joined errors and denials still fail closed.
func Protect[Q any](src Source[Q], dep *resilience.Dependency, p resilience.Policy) (Source[Q], error) {
	if src.Check == nil || dep == nil || !p.Valid() {
		return Source[Q]{}, ErrRegistration
	}
	return Source[Q]{Name: src.Name, Check: func(ctx context.Context, q Q) error {
		err := p.Read(ctx, func(attempt context.Context) error {
			return dep.Call(attempt, func(call context.Context) error { return src.Check(call, q) })
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if resilience.SingleCause(err, context.DeadlineExceeded) {
			return ErrUnavailable
		}
		return err
	}}, nil
}
