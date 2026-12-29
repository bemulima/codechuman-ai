package events

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
)

var (
	subjectPattern = regexp.MustCompile("^[A-Za-z0-9_-]+([.][A-Za-z0-9_-]+)*$")
	streamPattern  = regexp.MustCompile("^[A-Za-z0-9_-]+$")
)

// JetStream uses an existing authenticated connection. Request sets the
// Nats-Msg-Id header, sends the canonical bytes to the supplied subject and
// returns the raw JetStream publish acknowledgement. See docs/search.md.
type JetStream struct {
	Stream, Subject string
	Request         func(ctx context.Context, subject, messageID string, data []byte) ([]byte, error)
}

func (j JetStream) Publish(ctx context.Context, c Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if j.Request == nil || len(j.Stream) > 128 || len(j.Subject) > 256 || !streamPattern.MatchString(j.Stream) || !subjectPattern.MatchString(j.Subject) {
		return ErrInvalid
	}
	data, err := c.Encode()
	if err != nil {
		return err
	}
	ack, err := j.Request(ctx, j.Subject, c.ID(), data)
	if err != nil {
		return errors.Join(ErrUncertain, err)
	}
	var reply struct {
		Stream   string          `json:"stream"`
		Sequence uint64          `json:"seq"`
		Error    json.RawMessage `json:"error"`
	}
	if len(ack) > 4096 || json.Unmarshal(ack, &reply) != nil || reply.Stream != j.Stream || reply.Sequence == 0 || len(reply.Error) != 0 {
		return ErrUncertain
	}
	return nil
}
