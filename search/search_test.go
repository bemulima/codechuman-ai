package search_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/events"
	"github.com/bemulima/codechuman-ai/memory"
	"github.com/bemulima/codechuman-ai/search"
)

type rankFunc func(context.Context, search.Query, []memory.Ref) ([]memory.Ref, error)

func (f rankFunc) Rank(ctx context.Context, q search.Query, refs []memory.Ref) ([]memory.Ref, error) {
	return f(ctx, q, refs)
}

var slot = memory.Slot{Scope: memory.Scope{Tenant: "shop", Agent: "service", Subject: "customer", Boundary: "menu", Purpose: "order", Thread: "test"}, Key: "size"}
var query = search.Query{Text: "coffee", Limit: 5}
var denied = errors.New("access denied")

func allow(context.Context, memory.Slot, memory.Ref) (bool, error) { return true, nil }
func finder(index rankFunc) search.Finder[string] {
	engine := memory.Engine[string]{
		Store:     &memory.InMemory{},
		Authorize: func(context.Context, memory.Access) error { return nil },
		Verify:    func(context.Context, memory.Evidence) error { return nil },
		Validate:  func(context.Context, memory.Evidence, string) error { return nil },
	}
	return search.Finder[string]{Engine: engine, Index: index, Allow: allow, Authorize: func(context.Context, memory.Scope, search.Query) error { return nil }}
}

func save(t *testing.T, engine memory.Engine[string], s memory.Slot, expected int64, value string) memory.Ref {
	t.Helper()
	ctx := context.Background()
	c := memory.Candidate[string]{Slot: s, Expected: expected, Source: memory.Source{Ref: "source/1", Revision: 1}, Value: value, ExpiresAt: time.Now().Add(time.Hour)}
	ticket, err := engine.Propose(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := engine.Confirm(ctx, c, memory.Consent{Ticket: ticket, Ref: "decision"})
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestRankOnlyAllowedAndResolveAuthoritativeValues(t *testing.T) {
	ctx := context.Background()
	f := finder(nil)
	a := save(t, f.Engine, slot, 0, "large")
	b, excluded, missing := slot, slot, slot
	b.Key, excluded.Key, missing.Key = "drink", "allergy", "missing"
	old := save(t, f.Engine, b, 0, "tea")
	current := save(t, f.Engine, b, 1, "latte")
	private := save(t, f.Engine, excluded, 0, "private")
	f.Allow = func(_ context.Context, s memory.Slot, _ memory.Ref) (bool, error) { return s != excluded, nil }
	f.Index = rankFunc(func(_ context.Context, q search.Query, refs []memory.Ref) ([]memory.Ref, error) {
		if q.Text != "coffee" || !slices.Equal(refs, []memory.Ref{a, current}) {
			t.Fatal(q, refs)
		}
		refs[0] = private
		return []memory.Ref{private, old, current, current, a}, nil
	})
	facts, err := f.Find(ctx, query, []memory.Slot{slot, slot, b, excluded, missing})
	if err != nil || len(facts) != 2 || facts[0].Value != "latte" || facts[1].Value != "large" {
		t.Fatal(facts, err)
	}
}

func TestChangesDuringSearch(t *testing.T) {
	ctx := context.Background()
	for _, action := range []string{"correct", "withdraw", "forget", "deny source", "deny index", "deny read", "cancel"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			f := finder(nil)
			ref := save(t, f.Engine, slot, 0, "private")
			var verifyErr, authErr, want error
			approved := true
			f.Allow = func(context.Context, memory.Slot, memory.Ref) (bool, error) { return approved, nil }
			f.Engine.Verify = func(context.Context, memory.Evidence) error { return verifyErr }
			f.Engine.Authorize = func(context.Context, memory.Access) error { return authErr }
			f.Index = rankFunc(func(_ context.Context, _ search.Query, refs []memory.Ref) ([]memory.Ref, error) {
				switch action {
				case "correct":
					save(t, f.Engine, slot, 1, "new")
				case "withdraw":
					if _, err := f.Engine.Revoke(ctx, slot, ref); err != nil {
						t.Fatal(err)
					}
				case "forget":
					if _, err := f.Engine.Forget(ctx, slot, ref); err != nil {
						t.Fatal(err)
					}
				case "deny source":
					verifyErr, want = denied, denied
				case "deny index":
					approved = false
				case "deny read":
					authErr, want = denied, denied
				case "cancel":
					cancel()
					want = context.Canceled
				}
				return refs, nil
			})
			facts, err := f.Find(ctx, query, []memory.Slot{slot})
			if len(facts) != 0 || err != want {
				t.Fatal(facts, err, want)
			}
		})
	}
}

func TestNoDisclosure(t *testing.T) {
	ctx := context.Background()
	f := finder(func(context.Context, search.Query, []memory.Ref) ([]memory.Ref, error) {
		t.Fatal("query leaked")
		return nil, nil
	})
	save(t, f.Engine, slot, 0, "private")
	check := func(s []memory.Slot, want error) {
		t.Helper()
		if facts, err := f.Find(ctx, query, s); len(facts) != 0 || err != want {
			t.Fatal(facts, err)
		}
	}
	other := slot
	other.Scope.Thread = "other"
	check([]memory.Slot{slot, other}, search.ErrInvalid)
	check(make([]memory.Slot, search.MaxSlots+1), search.ErrInvalid)
	check(nil, search.ErrInvalid)
	slots := []memory.Slot{slot}
	f.Allow = func(context.Context, memory.Slot, memory.Ref) (bool, error) { return false, nil }
	check(slots, nil)
	f.Allow = func(context.Context, memory.Slot, memory.Ref) (bool, error) { return false, denied }
	check(slots, denied)
	f.Allow = allow
	f.Authorize = func(context.Context, memory.Scope, search.Query) error { return denied }
	check(slots, denied)
	f.Authorize = nil
	check(slots, search.ErrInvalid)
}

func TestSearchOutageLeavesStructuredReadsAvailable(t *testing.T) {
	ctx := context.Background()
	f := finder(nil)
	ref := save(t, f.Engine, slot, 0, "large")
	slots := []memory.Slot{slot}
	f.Index = nil
	if _, err := f.Find(ctx, query, slots); err != search.ErrUnavailable {
		t.Fatal(err)
	}
	f.Index = rankFunc(func(context.Context, search.Query, []memory.Ref) ([]memory.Ref, error) {
		return []memory.Ref{ref}, search.ErrUnavailable
	})
	if hits, err := f.Find(ctx, query, slots); err != search.ErrUnavailable || len(hits) != 0 {
		t.Fatal(hits, err)
	}
	if got, err := f.Engine.Recall(ctx, slot); err != nil || got.Ref != ref || got.Value != "large" {
		t.Fatal(got, err)
	}
	f.Index = rankFunc(func(context.Context, search.Query, []memory.Ref) ([]memory.Ref, error) {
		return make([]memory.Ref, query.Limit+1), nil
	})
	if _, err := f.Find(ctx, query, slots); err != search.ErrResponse {
		t.Fatal(err)
	}
}

func TestBounds(t *testing.T) {
	for _, q := range []search.Query{
		{}, {Limit: 1}, {Text: "x"}, {Text: "x", Limit: search.MaxSlots + 1},
		{Text: " ", Limit: 1}, {Text: "x\x00", Limit: 1}, {Text: "\xff", Limit: 1},
		{Text: strings.Repeat("x", search.MaxTextBytes+1), Limit: 1},
		{Vector: []float32{0, 0}, Limit: 1}, {Vector: []float32{1, float32(math.NaN())}, Limit: 1},
		{Vector: []float32{float32(math.Inf(1))}, Limit: 1}, {Vector: make([]float32, search.MaxDimensions+1), Limit: 1},
	} {
		if q.Valid() {
			t.Fatal("invalid query accepted")
		}
	}
}

type writer struct {
	docs     map[memory.Ref]search.Document
	afterPut func()
}

func (w *writer) Put(_ context.Context, d search.Document) error {
	w.docs[d.Ref] = d
	if w.afterPut != nil {
		w.afterPut()
	}
	return nil
}
func (w *writer) Remove(_ context.Context, r memory.Ref) error {
	for ref := range w.docs {
		if ref.ID == r.ID && ref.Revision <= r.Revision {
			delete(w.docs, ref)
		}
	}
	return nil
}

func projector(engine memory.Engine[string], w *writer) search.Projector[string] {
	return search.Projector[string]{
		Engine: engine, Index: w, Allow: allow,
		Slot: func(context.Context, string) (memory.Slot, error) { return slot, nil },
		Project: func(_ context.Context, _ memory.Slot, f memory.Fact[string]) (search.Projection, error) {
			return search.Projection{ID: f.Ref.Revision, Text: "approved"}, nil
		},
	}
}

func TestProjectorReplayCorrectionAndRemoval(t *testing.T) {
	ctx := context.Background()
	w := &writer{docs: make(map[memory.Ref]search.Document)}
	p := projector(finder(nil).Engine, w)
	publish := func(ref memory.Ref, status memory.Status) {
		t.Helper()
		data, err := (events.Change{Ref: ref, Status: status}).Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := events.Consume(ctx, data, p.Publish); err != nil {
			t.Fatal(err)
		}
	}
	a := save(t, p.Engine, slot, 0, "private")
	publish(a, memory.Confirmed)
	publish(a, memory.Confirmed)
	if len(w.docs) != 1 || w.docs[a].Text != "approved" {
		t.Fatal(w.docs)
	}
	b := save(t, p.Engine, slot, 1, "corrected")
	publish(b, memory.Confirmed)
	publish(a, memory.Confirmed)
	if len(w.docs) != 1 || w.docs[b].ID != 2 {
		t.Fatal(w.docs)
	}
	if err := p.Publish(ctx, events.Change{Ref: b, Status: memory.Forgotten}); err != memory.ErrConflict || len(w.docs) != 1 {
		t.Fatal(err)
	}
	future := b
	future.Revision++
	if err := p.Publish(ctx, events.Change{Ref: future, Status: memory.Revoked}); err != memory.ErrConflict {
		t.Fatal(err)
	}
	bad := b
	bad.ID = strings.Repeat("a", 64)
	if err := p.Publish(ctx, events.Change{Ref: bad, Status: memory.Confirmed}); err != memory.ErrConflict {
		t.Fatal(err)
	}
	revoked, err := p.Engine.Revoke(ctx, slot, b)
	if err != nil {
		t.Fatal(err)
	}
	p.Project = nil
	p.Allow = nil
	p.Engine.Verify = nil
	publish(a, memory.Confirmed)
	publish(revoked, memory.Revoked)
	if len(w.docs) != 0 {
		t.Fatal(w.docs)
	}
}

func TestProjectorWithdrawal(t *testing.T) {
	ctx := context.Background()
	for _, stage := range []string{"before", "project", "put", "disallow", "offline"} {
		t.Run(stage, func(t *testing.T) {
			w := &writer{docs: make(map[memory.Ref]search.Document)}
			p := projector(finder(nil).Engine, w)
			ref := save(t, p.Engine, slot, 0, "private")
			var want error
			withdraw := func() {
				if _, err := p.Engine.Revoke(ctx, slot, ref); err != nil {
					t.Fatal(err)
				}
			}
			switch stage {
			case "before":
				p.Allow = func(context.Context, memory.Slot, memory.Ref) (bool, error) { return false, nil }
				p.Project = func(context.Context, memory.Slot, memory.Fact[string]) (search.Projection, error) {
					t.Fatal("leaked fact")
					return search.Projection{}, nil
				}
			case "project":
				p.Project = func(context.Context, memory.Slot, memory.Fact[string]) (search.Projection, error) {
					withdraw()
					return search.Projection{ID: 1, Text: "approved"}, nil
				}
			case "put":
				w.afterPut = withdraw
			case "disallow", "offline":
				allowed := true
				var err error
				p.Allow = func(context.Context, memory.Slot, memory.Ref) (bool, error) { return allowed, err }
				w.afterPut = func() {
					allowed = false
					if stage == "offline" {
						err, want = denied, denied
					}
				}
			}
			err := p.Publish(ctx, events.Change{Ref: ref, Status: memory.Confirmed})
			if !errors.Is(err, want) || len(w.docs) != 0 {
				t.Fatal(err, w.docs)
			}
		})
	}
}
