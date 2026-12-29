// Review an order, change its quantity, and recover a lost acknowledgement.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/interrupt"
)

type order struct {
	Item        string
	Quantity    int
	MenuVersion int
}
type actorKey struct{}

var denied = errors.New("access denied")

// A single-threaded shop for the example. In production the shop must
// atomically check access and stock, create the order and persist the receipt.
type shop struct {
	current  order
	receipts map[string]interrupt.Receipt
	calls    int
}

func (s *shop) validate(ctx context.Context, op interrupt.Operation, in order) error {
	if ctx.Value(actorKey{}) != "buyer" || op.Action != "order.create" {
		return denied
	}
	if !time.Now().Before(op.ExpiresAt) {
		return interrupt.ErrExpired
	}
	if s.current != in {
		return interrupt.ErrStale
	}
	return nil
}

func (s *shop) commit(ctx context.Context, op interrupt.Operation, in order) (interrupt.Receipt, error) {
	s.calls++
	if err := s.validate(ctx, op, in); err != nil {
		return interrupt.Receipt{}, err
	}
	if previous, ok := s.receipts[op.Key()]; ok {
		if previous.Operation != op {
			return interrupt.Receipt{}, checkpoint.ErrConflict
		}
		return previous, nil
	}
	s.receipts[op.Key()] = interrupt.Receipt{Operation: op, Ref: "orders/42"}
	return interrupt.Receipt{}, context.DeadlineExceeded // committed, but the reply was lost
}

func (s *shop) lookup(ctx context.Context, op interrupt.Operation) (interrupt.Receipt, error) {
	if ctx.Value(actorKey{}) != "buyer" {
		return interrupt.Receipt{}, denied
	}
	return s.receipts[op.Key()], nil
}

func run() error {
	ctx := context.WithValue(context.Background(), actorKey{}, "buyer")
	scope := checkpoint.Scope{Tenant: "shop", RunID: "review-42", Thread: "chat-5", Actor: "buyer", Subject: "account-7", Boundary: "basket-42", Release: 1}
	gate := interrupt.Gate[order]{
		Run:    checkpoint.Run{Store: &checkpoint.Memory{}, Scope: scope, TTL: time.Minute},
		Action: "order.create",
		Authorize: func(ctx context.Context, a interrupt.Access) error {
			if ctx.Value(actorKey{}) != scope.Actor || a.Scope != scope || a.Action != "order.create" {
				return denied
			}
			return nil
		},
	}
	store := &shop{current: order{"Latte", 1, 3}, receipts: make(map[string]interrupt.Receipt)}
	owner := interrupt.Owner[order]{Validate: store.validate, Commit: store.commit, Lookup: store.lookup}
	draft := interrupt.Proposal[order]{Revision: 1, Payload: store.current, ExpiresAt: time.Now().Add(time.Hour), Allowed: interrupt.Approve | interrupt.RequestRevision | interrupt.Cancel}
	first, err := gate.Open(ctx, draft)
	if err != nil {
		return err
	}
	fmt.Printf("Review v%d: %d x %s\n", first.Ticket.Revision, draft.Payload.Quantity, draft.Payload.Item)

	// Simulate separate authenticated requests. Keep each immutable draft in
	// private application storage until the associated operation is resolved.
	if _, err := gate.Decide(ctx, first.Ticket, interrupt.RequestRevision); err != nil {
		return err
	}
	store.current.Quantity = 2
	revised := draft
	revised.Revision++
	revised.Payload = store.current
	next, err := gate.Revise(ctx, first.Ticket, revised)
	if err != nil {
		return err
	}
	fmt.Printf("Review v%d: %d x %s\n", next.Ticket.Revision, revised.Payload.Quantity, revised.Payload.Item)
	if _, err := gate.Decide(ctx, first.Ticket, interrupt.Approve); !errors.Is(err, interrupt.ErrStale) {
		return fmt.Errorf("expected a stale decision, got %v", err)
	}
	fmt.Println("Old approval rejected")
	if _, err := gate.Decide(ctx, next.Ticket, interrupt.Approve); err != nil {
		return err
	}
	fmt.Printf("Approved v%d, orders so far %d\n", next.Ticket.Revision, store.calls)
	if _, err := gate.Execute(ctx, revised, owner); !errors.Is(err, checkpoint.ErrUncertain) {
		return fmt.Errorf("expected a lost reply, got %v", err)
	}
	// The dispatch marker makes this a lookup, even on a new worker.
	result, err := gate.Execute(ctx, revised, owner)
	if err != nil {
		return err
	}
	fmt.Printf("Recovered %s, purchase calls %d\n", result.ReceiptRef, store.calls)
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
