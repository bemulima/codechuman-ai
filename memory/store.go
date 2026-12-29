package memory

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"
)

// Store is a trusted storage port, never a public user API. Load returns
// the exact ErrNotFound sentinel for an absent slot. For an existing slot
// it applies Record.At with the store clock.
// Save must apply CheckTransition under the same lock as its write.
type Store interface {
	Load(context.Context, string) (Record, error)
	Save(context.Context, Record) error
}

// Record holds one current revision. Only a confirmed row has content.
// Origin is a digest of the original thread. ValueJSON is canonical Go JSON.
type Record struct {
	Head
	Origin     string
	Source     Source
	ConsentRef string
	Digest     string
	ExpiresMS  int64
	ValueJSON  string
}

func (r Record) ticket() Ticket {
	return Ticket{Ref: r.Ref, Digest: hash("candidate.v1", r.Ref.ID, strconv.FormatInt(r.Ref.Revision, 10),
		r.Origin, r.Source.Ref, strconv.FormatInt(r.Source.Revision, 10), strconv.FormatInt(r.ExpiresMS, 10), r.ValueJSON)}
}

// Valid checks the persisted format. Expired is synthesized on reads.
func (r Record) Valid() bool {
	if !r.Ref.Valid() {
		return false
	}
	switch r.Status {
	case Revoked, Forgotten:
		return r.Ref.Revision >= 2 && r == (Record{Head: r.Head})
	case Confirmed:
		return r.ExpiresMS > 0 && r.ExpiresMS <= 253402300799999 && digest.MatchString(r.Origin) && r.Source.valid() &&
			handle.MatchString(r.ConsentRef) && len(r.ValueJSON) <= MaxValueBytes && r.ValueJSON != "null" &&
			utf8.ValidString(r.ValueJSON) && json.Valid([]byte(r.ValueJSON)) && r.Digest == r.ticket().Digest
	}
	return false
}

// At removes content from expired reads without rewriting the row. The
// host can still erase the stored payload with Forget and the current Ref.
func (r Record) At(now time.Time) (Record, error) {
	if !r.Valid() || now.IsZero() {
		return Record{}, ErrInvalid
	}
	if r.Status == Confirmed && now.UnixMilli() >= r.ExpiresMS {
		return Record{Head: Head{Ref: r.Ref, Status: Expired}}, nil
	}
	return r, nil
}

// CheckTransition returns whether to write. An exact replay is a no-op.
// Supply the zero Record for an absent slot. Use the actual stored record,
// including for an expired fact, so the owner can still remove it.
func CheckTransition(current, next Record, now time.Time) (bool, error) {
	if !next.Valid() || now.IsZero() || current != (Record{}) && !current.Valid() {
		return false, ErrInvalid
	}
	if next.Status == Confirmed && now.UnixMilli() >= next.ExpiresMS {
		return false, ErrExpired
	}
	if current == next {
		return false, nil
	}
	if (current != (Record{}) && current.Ref.ID != next.Ref.ID) || next.Ref.Revision-1 != current.Ref.Revision {
		return false, ErrConflict
	}
	switch next.Status {
	case Revoked:
		if current.Status != Confirmed {
			return false, ErrConflict
		}
	case Forgotten:
		if current.Status != Confirmed && current.Status != Revoked {
			return false, ErrConflict
		}
	}
	return true, nil
}

// InMemory is a process-local Store for examples and tests. Its zero value
// is ready to use. It retains only the current revision of each slot.
type InMemory struct {
	mu      sync.Mutex
	records map[string]Record
	clock   func() time.Time
}

func (m *InMemory) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}

func (m *InMemory) Load(ctx context.Context, id string) (Record, error) {
	if m == nil || !ValidSlotID(id) {
		return Record{}, ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	r, ok := m.records[id]
	if !ok {
		return Record{}, ErrNotFound
	}
	return r.At(m.now())
}

func (m *InMemory) Save(ctx context.Context, next Record) error {
	if m == nil {
		return ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	change, err := CheckTransition(m.records[next.Ref.ID], next, m.now())
	if err != nil || !change {
		return err
	}
	if m.records == nil {
		m.records = make(map[string]Record)
	}
	m.records[next.Ref.ID] = next
	return nil
}
