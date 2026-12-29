package memory_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/memory"
)

type preference struct{ Format string }
type principal struct{}

var denied = errors.New("access denied")
var staleSource = errors.New("source unavailable")

func setup() (context.Context, memory.Engine[preference], memory.Candidate[preference]) {
	ctx := context.WithValue(context.Background(), principal{}, "user-1")
	slot := memory.Slot{Scope: memory.Scope{Tenant: "t", Subject: "user-1", Agent: "guide", Thread: "chat-1", Boundary: "go", Purpose: "explain"}, Key: "reply.format.v1"}
	candidate := memory.Candidate[preference]{Slot: slot, Source: memory.Source{Ref: "message/42", Revision: 2},
		Value: preference{"terminal"}, ExpiresAt: time.Now().Add(time.Hour)}
	engine := memory.Engine[preference]{
		Store: &memory.InMemory{},
		Authorize: func(ctx context.Context, a memory.Access) error {
			if a.Slot.Scope.Subject != ctx.Value(principal{}) {
				return denied
			}
			return nil
		},
		Validate: func(_ context.Context, _ memory.Evidence, v preference) error {
			if v.Format != "terminal" && v.Format != "editor" {
				return memory.ErrInvalid
			}
			return nil
		},
		Verify: func(_ context.Context, v memory.Evidence) error {
			if v.Source != candidate.Source {
				return staleSource
			}
			if v.Access.Operation != memory.Propose && v.ConsentRef != "grant/1" {
				return denied
			}
			return nil
		},
	}
	return ctx, engine, candidate
}

func check(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func approve(t *testing.T, ctx context.Context, e memory.Engine[preference], c memory.Candidate[preference]) (memory.Consent, memory.Ref) {
	t.Helper()
	tk, err := e.Propose(ctx, c)
	check(t, err, nil)
	consent := memory.Consent{Ticket: tk, Ref: "grant/1"}
	ref, err := e.Confirm(ctx, c, consent)
	check(t, err, nil)
	if ref != tk.Ref || ref.Revision != c.Expected+1 {
		t.Fatal(ref)
	}
	return consent, ref
}

func TestCandidateConsentAndCorrection(t *testing.T) {
	ctx, e, c := setup()
	tk, err := e.Propose(ctx, c)
	check(t, err, nil)
	if !tk.Ref.Valid() || tk.Ref.Revision != 1 {
		t.Fatal(tk)
	}
	_, err = e.Inspect(ctx, c.Slot)
	check(t, err, memory.ErrNotFound)
	_, err = e.Resolve(ctx, c.Slot, tk.Ref)
	check(t, err, memory.ErrNotFound)
	proof := memory.Consent{Ticket: tk, Ref: "grant/1"}
	_, err = e.Confirm(ctx, c, memory.Consent{})
	check(t, err, memory.ErrConsent)
	fake := proof
	fake.Ref = "grant/other"
	_, err = e.Confirm(ctx, c, fake)
	check(t, err, denied)
	for _, change := range []func(*memory.Candidate[preference]){
		func(p *memory.Candidate[preference]) { p.Value.Format = "editor" },
		func(p *memory.Candidate[preference]) { p.Source.Revision++ },
		func(p *memory.Candidate[preference]) { p.Source.Ref = "message/43" },
		func(p *memory.Candidate[preference]) { p.Slot.Key = "other" },
		func(p *memory.Candidate[preference]) { p.Expected++ },
		func(p *memory.Candidate[preference]) { p.ExpiresAt = p.ExpiresAt.Add(time.Second) },
		func(p *memory.Candidate[preference]) { p.Slot.Reach = memory.AcrossThreads },
	} {
		other := c
		change(&other)
		_, err = e.Confirm(ctx, other, proof)
		check(t, err, memory.ErrConsent)
	}
	ref, err := e.Confirm(ctx, c, proof)
	check(t, err, nil)
	replay, err := e.Confirm(ctx, c, proof)
	check(t, err, nil)
	if ref != replay {
		t.Fatal(ref, replay)
	}
	fact, err := e.Recall(ctx, c.Slot)
	check(t, err, nil)
	if fact.Value != c.Value || fact.Source != c.Source || fact.Ref != ref || !fact.ExpiresAt.Equal(c.ExpiresAt.Truncate(time.Millisecond)) {
		t.Fatal(fact)
	}
	updated := c
	updated.Expected = ref.Revision
	updated.Value.Format = "editor"
	_, err = e.Propose(ctx, updated)
	check(t, err, nil)
	unchanged, err := e.Recall(ctx, c.Slot)
	check(t, err, nil)
	if unchanged != fact {
		t.Fatal(unchanged)
	}
	_, next := approve(t, ctx, e, updated)
	if next.ID != ref.ID || next.Revision != 2 {
		t.Fatal(next)
	}
	_, err = e.Resolve(ctx, c.Slot, ref)
	check(t, err, memory.ErrNotFound)
	_, err = e.Confirm(ctx, c, proof)
	check(t, err, memory.ErrConflict)
	_, err = e.Propose(ctx, c)
	check(t, err, memory.ErrConflict)
	_, err = e.Forget(ctx, c.Slot, ref)
	check(t, err, memory.ErrConflict)
	current, err := e.Resolve(ctx, c.Slot, next)
	check(t, err, nil)
	if current.Value != updated.Value {
		t.Fatal(current)
	}
}

func TestBoundariesAndExplicitTransfer(t *testing.T) {
	ctx, e, c := setup()
	_, local := approve(t, ctx, e, c)
	for _, change := range []func(*memory.Slot){
		func(s *memory.Slot) { s.Scope.Tenant = "other" },
		func(s *memory.Slot) { s.Scope.Subject = "other" },
		func(s *memory.Slot) { s.Scope.Agent = "other" },
		func(s *memory.Slot) { s.Scope.Boundary = "python" },
		func(s *memory.Slot) { s.Scope.Purpose = "analytics" },
		func(s *memory.Slot) { s.Scope.Thread = "other" },
		func(s *memory.Slot) { s.Key = "other" },
		func(s *memory.Slot) { s.Reach = memory.AcrossThreads },
	} {
		other := c.Slot
		change(&other)
		caller := context.WithValue(ctx, principal{}, other.Scope.Subject)
		_, err := e.Recall(caller, other)
		check(t, err, memory.ErrNotFound)
		_, err = e.Resolve(caller, other, local)
		check(t, err, memory.ErrNotFound)
		_, err = e.Forget(caller, other, local)
		check(t, err, memory.ErrConflict)
	}
	c.Slot.Reach = memory.AcrossThreads
	consent, shared := approve(t, ctx, e, c)
	c.Slot.Scope.Thread = "chat-2"
	_, err := e.Confirm(ctx, c, consent)
	check(t, err, memory.ErrConsent)
	got, err := e.Resolve(ctx, c.Slot, shared)
	check(t, err, nil)
	if got.Value != c.Value || shared.ID == local.ID {
		t.Fatal(got)
	}
	foreign := c.Slot
	foreign.Scope.Boundary = "javascript"
	_, err = e.Resolve(ctx, foreign, shared)
	check(t, err, memory.ErrNotFound)
	e.Verify = func(_ context.Context, proof memory.Evidence) error {
		if proof.Ticket != consent.Ticket || proof.Access.Slot != c.Slot || proof.ConsentRef != consent.Ref {
			t.Fatal(proof)
		}
		return denied
	}
	blocked, err := e.Recall(ctx, c.Slot)
	check(t, err, denied)
	if blocked != (memory.Fact[preference]{}) {
		t.Fatal(blocked)
	}
}

func TestWithdrawalAndErasure(t *testing.T) {
	ctx, e, c := setup()
	proof, ref := approve(t, ctx, e, c)
	controls := memory.Engine[preference]{Store: e.Store, Authorize: e.Authorize}
	revoked, err := controls.Revoke(ctx, c.Slot, ref)
	check(t, err, nil)
	duplicate, err := controls.Revoke(ctx, c.Slot, ref)
	check(t, err, nil)
	if duplicate != revoked {
		t.Fatal(duplicate)
	}
	_, err = e.Recall(ctx, c.Slot)
	check(t, err, memory.ErrNotFound)
	_, err = e.Resolve(ctx, c.Slot, ref)
	check(t, err, memory.ErrNotFound)
	_, err = e.Confirm(ctx, c, proof)
	check(t, err, memory.ErrConflict)
	head, err := controls.Inspect(ctx, c.Slot)
	check(t, err, nil)
	if head.Status != memory.Revoked || head.Ref != revoked {
		t.Fatal(head)
	}
	forgotten, err := controls.Forget(ctx, c.Slot, revoked)
	check(t, err, nil)
	raw, err := e.Store.Load(ctx, ref.ID)
	check(t, err, nil)
	if raw != (memory.Record{Head: memory.Head{Ref: forgotten, Status: memory.Forgotten}}) {
		t.Fatal("retained content")
	}
	_, err = e.Confirm(ctx, c, proof)
	check(t, err, memory.ErrConflict)
	c.Expected = forgotten.Revision
	_, err = e.Confirm(ctx, c, proof)
	check(t, err, memory.ErrConsent)
	_, fresh := approve(t, ctx, e, c)
	if fresh.Revision != 4 {
		t.Fatal(fresh)
	}
	_, err = e.Resolve(ctx, c.Slot, ref)
	check(t, err, memory.ErrNotFound)
	_, err = controls.Forget(ctx, c.Slot, fresh)
	check(t, err, nil)
}

func TestConcurrentConfirmations(t *testing.T) {
	ctx, e, c := setup()
	var checks atomic.Int32
	verify := e.Verify
	e.Verify = func(ctx context.Context, p memory.Evidence) error {
		checks.Add(1)
		return verify(ctx, p)
	}
	_, ref := approve(t, ctx, e, c)
	c.Expected = ref.Revision
	proposals := make([]memory.Candidate[preference], 16)
	grants := make([]memory.Consent, len(proposals))
	for i := range proposals {
		p := c
		p.ExpiresAt = c.ExpiresAt.Add(time.Duration(i) * time.Minute)
		tk, err := e.Propose(ctx, p)
		check(t, err, nil)
		proposals[i] = p
		grants[i] = memory.Consent{Ticket: tk, Ref: "grant/1"}
	}
	start := make(chan struct{})
	results := make(chan error, len(proposals))
	for i := range proposals {
		go func() { <-start; _, err := e.Confirm(ctx, proposals[i], grants[i]); results <- err }()
	}
	close(start)
	winners := 0
	for range proposals {
		err := <-results
		if err == nil {
			winners++
		} else {
			check(t, err, memory.ErrConflict)
		}
	}
	head, err := e.Inspect(ctx, c.Slot)
	check(t, err, nil)
	if winners != 1 || head.Ref.Revision != 2 || checks.Load() != 34 {
		t.Fatal(winners, head, checks.Load())
	}
}

func TestInvalidInput(t *testing.T) {
	ctx, e, c := setup()
	for _, change := range []func(*memory.Candidate[preference]){
		func(c *memory.Candidate[preference]) { c.Slot.Scope.Temporary = true },
		func(c *memory.Candidate[preference]) { c.Slot.Scope.Thread = "" },
		func(c *memory.Candidate[preference]) { c.Slot.Scope.Tenant = " t" },
		func(c *memory.Candidate[preference]) { c.Slot.Reach = 2 },
		func(c *memory.Candidate[preference]) { c.Slot.Key = "prompt text" },
		func(c *memory.Candidate[preference]) { c.Expected = -1 },
		func(c *memory.Candidate[preference]) { c.Source.Revision = 0 },
		func(c *memory.Candidate[preference]) { c.Source.Ref = "raw text" },
		func(c *memory.Candidate[preference]) { c.Value.Format = strings.Repeat("x", memory.MaxValueBytes) },
		func(c *memory.Candidate[preference]) { c.Value.Format = "unknown" },
		func(c *memory.Candidate[preference]) { c.ExpiresAt = time.Time{} },
	} {
		bad := c
		change(&bad)
		_, err := e.Propose(ctx, bad)
		check(t, err, memory.ErrInvalid)
	}
	c.ExpiresAt = time.UnixMilli(1)
	_, err := e.Propose(ctx, c)
	check(t, err, memory.ErrExpired)
}

func TestChangesDuringRead(t *testing.T) {
	for _, scenario := range []string{"revocation", "correction", "access", "source"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, e, c := setup()
			_, ref := approve(t, ctx, e, c)
			reader := e
			revoked := false
			reader.Authorize = func(ctx context.Context, a memory.Access) error {
				if revoked {
					return denied
				}
				return e.Authorize(ctx, a)
			}
			reader.Verify = func(ctx context.Context, v memory.Evidence) error {
				if v.Access.Operation != memory.Recall {
					t.Fatal(v.Access)
				}
				switch scenario {
				case "revocation":
					_, err := e.Revoke(ctx, c.Slot, ref)
					check(t, err, nil)
				case "correction":
					c.Expected = ref.Revision
					c.Value.Format = "editor"
					approve(t, ctx, e, c)
				case "access":
					revoked = true
				case "source":
					return staleSource
				}
				return nil
			}
			got, err := reader.Resolve(ctx, c.Slot, ref)
			want := memory.ErrNotFound
			if scenario == "access" {
				want = denied
			}
			if scenario == "source" {
				want = staleSource
			}
			check(t, err, want)
			if got != (memory.Fact[preference]{}) {
				t.Fatal("partial value")
			}
		})
	}
}

type unavailable struct{ memory.Store }

func (unavailable) Load(context.Context, string) (memory.Record, error) {
	return memory.Record{}, staleSource
}

func TestChecksFailClosed(t *testing.T) {
	ctx, e, c := setup()
	consent, ref := approve(t, ctx, e, c)
	unauthorized := context.Background()
	_, err := e.Inspect(unauthorized, c.Slot)
	check(t, err, denied)
	_, err = e.Propose(unauthorized, c)
	check(t, err, denied)
	_, err = e.Confirm(unauthorized, c, consent)
	check(t, err, denied)
	_, err = e.Resolve(unauthorized, c.Slot, ref)
	check(t, err, denied)
	_, err = e.Revoke(unauthorized, c.Slot, ref)
	check(t, err, denied)
	_, err = e.Forget(unauthorized, c.Slot, ref)
	check(t, err, denied)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = e.Recall(canceled, c.Slot)
	check(t, err, context.Canceled)
	for _, breakIt := range []func(*memory.Engine[preference]){
		func(e *memory.Engine[preference]) { e.Store = nil },
		func(e *memory.Engine[preference]) { e.Authorize = nil },
		func(e *memory.Engine[preference]) { e.Verify = nil },
		func(e *memory.Engine[preference]) { e.Validate = nil },
	} {
		broken := e
		breakIt(&broken)
		_, err = broken.Recall(ctx, c.Slot)
		check(t, err, memory.ErrInvalid)
	}
	h := e
	h.Store = unavailable{e.Store}
	got, err := h.Recall(ctx, c.Slot)
	check(t, err, staleSource)
	if got != (memory.Fact[preference]{}) {
		t.Fatal("failed read exposed a value")
	}
	c.Expected = ref.Revision
	c.Source.Revision++
	_, err = e.Propose(ctx, c)
	check(t, err, staleSource)
}

func TestMutablePayloadAndSchemaDrift(t *testing.T) {
	ctx, e, c := setup()
	ref := c.Source
	p := memory.Candidate[map[string]string]{Source: ref, Slot: c.Slot, ExpiresAt: c.ExpiresAt, Value: map[string]string{"Format": "terminal"}}
	maps := memory.Engine[map[string]string]{Store: e.Store, Verify: e.Verify, Authorize: e.Authorize, Validate: func(context.Context, memory.Evidence, map[string]string) error { return nil }}
	ticket, err := maps.Propose(ctx, p)
	check(t, err, nil)
	grant := memory.Consent{Ticket: ticket, Ref: "grant/1"}
	p.Value["Format"] = "another"
	_, err = maps.Confirm(ctx, p, grant)
	check(t, err, memory.ErrConsent)
	p.Value["Format"] = "terminal"
	_, err = maps.Confirm(ctx, p, grant)
	check(t, err, nil)
	p.Value["Format"] = "another"
	got, err := maps.Recall(ctx, p.Slot)
	check(t, err, nil)
	if got.Value["Format"] != "terminal" {
		t.Fatal(got)
	}
	got.Value["Format"] = "editor"
	got, err = maps.Recall(ctx, p.Slot)
	check(t, err, nil)
	if got.Value["Format"] != "terminal" {
		t.Fatal(got)
	}
	maps.Validate = func(_ context.Context, _ memory.Evidence, v map[string]string) error {
		v["Format"] = "edited"
		return nil
	}
	_, err = maps.Recall(ctx, p.Slot)
	check(t, err, memory.ErrInvalid)
	incompatible := memory.Engine[int]{Store: e.Store, Verify: e.Verify, Authorize: e.Authorize, Validate: func(context.Context, memory.Evidence, int) error { return nil }}
	_, err = incompatible.Recall(ctx, p.Slot)
	check(t, err, memory.ErrInvalid)
}

type ambiguous struct{ memory.Store }

func (ambiguous) Load(context.Context, string) (memory.Record, error) {
	return memory.Record{}, errors.Join(memory.ErrNotFound, denied)
}

func TestAmbiguousAbsenceDoesNotIssueTicket(t *testing.T) {
	ctx, e, c := setup()
	e.Store = ambiguous{e.Store}
	tk, err := e.Propose(ctx, c)
	check(t, err, denied)
	if tk != (memory.Ticket{}) {
		t.Fatal(tk)
	}
}

func TestValueMustMatchSource(t *testing.T) {
	ctx, e, c := setup()
	source := c
	e.Validate = func(_ context.Context, v memory.Evidence, p preference) error {
		if v.Source != source.Source || v.Access.Slot != source.Slot || v.Ticket.Ref.Revision != 1 || p != source.Value {
			return denied
		}
		return nil
	}
	grant, ref := approve(t, ctx, e, c)
	source.Value.Format = "editor"
	_, err := e.Confirm(ctx, c, grant)
	check(t, err, denied)
	got, err := e.Resolve(ctx, c.Slot, ref)
	check(t, err, denied)
	if got != (memory.Fact[preference]{}) {
		t.Fatal("released disputed value")
	}
}
