package conversation

import (
	"context"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/flow"
)

// Read is an independent question in an authenticated thread. Only the host's
// selected question and the registered intent names reach the model.
type Read[Q any] struct {
	ID        string
	Turn      agent.Turn[Q]
	Authorize Authorize
	Recovery  *agent.Recovery
}

// Ask routes a separate read through the existing checkpointed agent. It
// never opens a draft or approval. The host supplies the read's own boundary
// and release in thread.Scope. The parent run ID is not part of event identity.
func Ask[Q any](ctx context.Context, thread checkpoint.Run, reader *agent.Agent[Q], q Read[Q]) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if reader == nil || q.Authorize == nil || q.Turn.Accept == nil || !validID(q.ID) {
		return ErrInvalid
	}
	// Keep the key stable even if the foreground task changes during delivery.
	id := "question.v1/" + hash(thread.Scope.Tenant, thread.Scope.Thread, q.ID)
	if id == thread.Scope.RunID {
		return checkpoint.ErrConflict
	}
	thread.Scope.RunID = id
	access := Access{Scope: thread.Scope, Kind: Question, EventID: q.ID}
	if err := q.Authorize(ctx, access); err != nil {
		return err
	}
	accept := q.Turn.Accept
	q.Turn.Accept = func(ctx context.Context, r flow.Reply) error {
		if err := q.Authorize(ctx, access); err != nil {
			return err
		}
		return accept(ctx, r)
	}
	if q.Recovery != nil {
		return reader.ProcessWithRecovery(ctx, thread, q.Turn, *q.Recovery)
	}
	return reader.Process(ctx, thread, q.Turn)
}
