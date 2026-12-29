package memory

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestExpiryAndStorageContract(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(100, 0)
	m := &InMemory{clock: func() time.Time { return now }}
	r := Record{Head: Head{Ref: Ref{ID: hash("id"), Revision: 1}, Status: Confirmed},
		Origin: hash("chat"), Source: Source{Ref: "message", Revision: 2}, ConsentRef: "grant",
		ExpiresMS: now.Add(time.Minute).UnixMilli(), ValueJSON: `{"format":"terminal"}`}
	r.Digest = r.ticket().Digest
	if err := m.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got, err := m.Load(ctx, r.Ref.ID); err != nil || got != r {
		t.Fatal(got, err)
	}
	for _, change := range []func(*Record){
		func(r *Record) { r.Digest = hash("forged") },
		func(r *Record) { r.Ref.Revision = 0 },
		func(r *Record) { r.Status = Revoked },
		func(r *Record) { r.ConsentRef = "" },
		func(r *Record) { r.Source.Revision++ },
		func(r *Record) { r.ValueJSON = "null" },
		func(r *Record) { r.ValueJSON = "{invalid" },
		func(r *Record) { r.ExpiresMS++ },
	} {
		bad := r
		change(&bad)
		if err := m.Save(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	now = time.UnixMilli(r.ExpiresMS)
	if err := m.Save(ctx, r); !errors.Is(err, ErrExpired) {
		t.Fatal(err)
	}
	current, err := m.Load(ctx, r.Ref.ID)
	if err != nil || current != (Record{Head: Head{Ref: r.Ref, Status: Expired}}) {
		t.Fatal(current, err)
	}
	next := Record{Head: Head{Ref: r.Ref, Status: Forgotten}}
	next.Ref.Revision++
	if err := m.Save(ctx, next); err != nil {
		t.Fatal(err)
	}
	if m.records[r.Ref.ID] != next {
		t.Fatal("old data survived a forget")
	}
	next.Ref.Revision++
	next.Status = Revoked
	if err := m.Save(ctx, next); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
