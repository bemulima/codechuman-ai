// Package events carries memory invalidations without personal values,
// source handles, user identifiers, queries or embeddings.
package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/bemulima/codechuman-ai/memory"
)

var (
	ErrInvalid   = errors.New("invalid memory event")
	ErrUncertain = errors.New("event acknowledgement unavailable")
)

// Change identifies one committed revision. Treat it as a notification.
// Always verify current state before exporting a document.
type Change memory.Head

func (c Change) Valid() bool {
	if !c.Ref.Valid() {
		return false
	}
	switch c.Status {
	case memory.Confirmed:
		return true
	case memory.Revoked, memory.Forgotten:
		return c.Ref.Revision > 1
	}
	return false
}

// ID stays stable across transport retries. One slot revision has one status.
func (c Change) ID() string {
	return "memory.v1/" + c.Ref.ID + "/" + strconv.FormatInt(c.Ref.Revision, 10)
}

type envelope struct {
	Version  int           `json:"version"`
	Slot     string        `json:"slot"`
	Revision int64         `json:"revision"`
	Status   memory.Status `json:"status"`
}

// Encode returns the canonical v1 wire representation.
func (c Change) Encode() ([]byte, error) {
	if !c.Valid() {
		return nil, ErrInvalid
	}
	return json.Marshal(envelope{1, c.Ref.ID, c.Ref.Revision, c.Status})
}

// Decode accepts exactly the bytes produced by Encode. Do not reserialize
// broker payloads. Extra fields, duplicate keys and other versions fail closed.
func Decode(data []byte) (Change, error) {
	var w envelope
	if len(data) > 256 || json.Unmarshal(data, &w) != nil || w.Version != 1 {
		return Change{}, ErrInvalid
	}
	c := Change{Ref: memory.Ref{ID: w.Slot, Revision: w.Revision}, Status: w.Status}
	canonical, err := c.Encode()
	if err != nil || !bytes.Equal(data, canonical) {
		return Change{}, ErrInvalid
	}
	return c, nil
}

// Publish must be idempotent and return nil only after durable acceptance.
// A timeout can leave the outcome unknown and cause another delivery.
type Publish func(context.Context, Change) error

// Consume validates a notification and dispatches it to the application.
// A broker consumer should acknowledge the message only on success.
func Consume(ctx context.Context, data []byte, handle Publish) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if handle == nil {
		return ErrInvalid
	}
	c, err := Decode(data)
	if err != nil {
		return err
	}
	return handle(ctx, c)
}
