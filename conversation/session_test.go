package conversation_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/conversation"
	"github.com/bemulima/codechuman-ai/flow"
)

const form = `{"code":"study","version":1,"intent":"plan.next","entry":"topic","steps":[
 {"id":"topic","kind":"guard","action":"topic","next":{"true":"which","false":"goal"}},
 {"id":"which","kind":"collect","action":"topic"},
 {"id":"goal","kind":"guard","action":"goal","next":{"true":"why","false":"done"}},
 {"id":"why","kind":"collect","action":"goal"},
 {"id":"done","kind":"end"}
]}`

type principal struct{}

var denied = errors.New("access denied")

func authorize(ctx context.Context, a conversation.Access) error {
	if ctx.Value(principal{}) != a.Scope.Actor {
		return denied
	}
	return nil
}

func setup(t *testing.T) (context.Context, conversation.Session, conversation.Draft) {
	t.Helper()
	c, err := flow.CompileCollection([]byte(form), "topic", "goal")
	if err != nil {
		t.Fatal(err)
	}
	scope := checkpoint.Scope{Tenant: "t", RunID: "task", Thread: "chat", Actor: "user", Subject: "account", Boundary: "plan", Release: 4}
	ctx := context.WithValue(context.Background(), principal{}, scope.Actor)
	s := conversation.Session{Run: checkpoint.Run{Store: &checkpoint.Memory{}, Scope: scope, TTL: time.Minute}, Questions: c, Authorize: authorize}
	return ctx, s, conversation.Draft{Ref: "v1", Missing: []string{"topic", "goal"}}
}

func check(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func respond(t *testing.T, ctx context.Context, s conversation.Session, before conversation.Snapshot, kind conversation.Kind, fields ...string) conversation.Snapshot {
	t.Helper()
	got, err := s.Respond(ctx, conversation.Turn{ID: fmt.Sprint("e", before.Ticket.Revision), Ticket: before.Ticket, Kind: kind, Fields: fields})
	check(t, err, nil)
	if got.Ticket.Revision != before.Ticket.Revision+1 || got.Ticket.Digest == before.Ticket.Digest {
		t.Fatal(got)
	}
	return got
}

func TestClarifyExplainRepeatAndResume(t *testing.T) {
	ctx, s, d := setup(t)
	s.Stage = func(context.Context, conversation.Edit) (conversation.Draft, error) {
		t.Fatal("repair edited a draft")
		return conversation.Draft{}, nil
	}
	before, err := s.Start(ctx, d)
	check(t, err, nil)
	again, err := s.Start(ctx, d)
	check(t, err, nil)
	if before != again || before.Field != "topic" || before.Prompt != conversation.AskField {
		t.Fatal(before, again)
	}
	for _, step := range []struct {
		k conversation.Kind
		p conversation.Prompt
	}{
		{conversation.Explain, conversation.ExplainField}, {conversation.Repeat, conversation.ExplainField},
		{conversation.Clarify, conversation.Rephrase}, {conversation.Clarify, conversation.OfferHelp}, {conversation.Repeat, conversation.OfferHelp},
	} {
		after := respond(t, ctx, s, before, step.k)
		if after.Prompt != step.p || after.Field != "topic" || after.Ref != d.Ref {
			t.Fatal(after)
		}
		restored, err := s.Resume(ctx)
		check(t, err, nil)
		if restored != after {
			t.Fatal(restored)
		}
		before = after
	}
	_, err = s.Start(ctx, d)
	check(t, err, conversation.ErrStale)
	final := respond(t, ctx, s, before, conversation.Cancel)
	if final.Prompt != conversation.Cancelled || final.Field != "" {
		t.Fatal(final)
	}
	got, err := s.Resume(ctx)
	check(t, err, nil)
	if got != final {
		t.Fatal(got)
	}
	_, err = s.Respond(ctx, conversation.Turn{ID: "later", Ticket: final.Ticket, Kind: conversation.Answer, Fields: []string{"topic"}})
	check(t, err, checkpoint.ErrCompleted)
	_, err = s.Resume(context.Background())
	check(t, err, denied)
}

func TestEditsAndHandoff(t *testing.T) {
	ctx, s, d := setup(t)
	start, err := s.Start(ctx, d)
	check(t, err, nil)
	var edits []conversation.Edit
	s.Stage = func(_ context.Context, e conversation.Edit) (conversation.Draft, error) {
		edits = append(edits, e)
		if e.Access.Scope != s.Run.Scope || len(e.Key) != 64 || e.Access.EventID == "" {
			t.Fatal(e)
		}
		switch len(edits) {
		case 1:
			return conversation.Draft{Ref: "v2", Missing: []string{"topic"}}, nil
		case 2:
			return conversation.Draft{Ref: "v3"}, nil
		case 3:
			return conversation.Draft{Ref: "v4", Missing: []string{"goal"}}, nil
		default:
			return conversation.Draft{Ref: "v5"}, nil
		}
	}
	// The user answered a different outstanding question first.
	goal := respond(t, ctx, s, start, conversation.Answer, "goal")
	if goal.Field != "topic" || goal.Ref != "v2" || edits[0].Before != start {
		t.Fatal(goal)
	}
	ready := respond(t, ctx, s, goal, conversation.Answer, "topic")
	if ready.Prompt != conversation.Review || ready.Field != "" {
		t.Fatal(ready)
	}
	corrected := respond(t, ctx, s, ready, conversation.Correct, "topic")
	if corrected.Field != "goal" || corrected.Ref != "v4" || edits[2].Before != ready {
		t.Fatal(corrected)
	}
	ready = respond(t, ctx, s, corrected, conversation.Answer, "goal")
	frozen := respond(t, ctx, s, ready, conversation.Seal)
	if frozen.Prompt != conversation.Sealed || frozen.Ref != "v5" || len(edits) != 4 {
		t.Fatal(frozen)
	}
	_, err = s.Respond(ctx, conversation.Turn{ID: "new", Ticket: frozen.Ticket, Kind: conversation.Correct, Fields: []string{"topic"}})
	check(t, err, checkpoint.ErrCompleted)
	got, err := s.Resume(ctx)
	check(t, err, nil)
	if got != frozen || len(edits) != 4 {
		t.Fatal(got)
	}
}

func TestOneMessageSeveralFieldsAndReplay(t *testing.T) {
	ctx, s, d := setup(t)
	start, err := s.Start(ctx, d)
	check(t, err, nil)
	stages := 0
	s.Stage = func(_ context.Context, e conversation.Edit) (conversation.Draft, error) {
		stages++
		if !slices.Equal(e.Fields, []string{"goal", "topic"}) {
			t.Fatal(e)
		}
		return conversation.Draft{Ref: "v2"}, nil
	}
	turn := conversation.Turn{ID: "msg", Ticket: start.Ticket, Kind: conversation.Answer, Fields: []string{"topic", "goal"}}
	got, err := s.Respond(ctx, turn)
	check(t, err, nil)
	if got.Prompt != conversation.Review || turn.Fields[0] != "topic" {
		t.Fatal(got, turn)
	}
	slices.Reverse(turn.Fields)
	_, err = s.Respond(ctx, turn)
	check(t, err, conversation.ErrDuplicate)
	turn.Kind = conversation.Cancel
	turn.Fields = nil
	_, err = s.Respond(ctx, turn)
	check(t, err, checkpoint.ErrConflict)
	turn.ID = "late"
	_, err = s.Respond(ctx, turn)
	check(t, err, conversation.ErrStale)
	turn.Ticket = got.Ticket
	turn.Ticket.Digest = strings.Repeat("0", 64)
	_, err = s.Respond(ctx, turn)
	check(t, err, conversation.ErrStale)
	after, err := s.Resume(ctx)
	check(t, err, nil)
	if stages != 1 || after != got {
		t.Fatal(stages, after)
	}
}

func TestConcurrentTurns(t *testing.T) {
	ctx, s, d := setup(t)
	first, err := s.Start(ctx, d)
	check(t, err, nil)
	var staged atomic.Int32
	s.Stage = func(context.Context, conversation.Edit) (conversation.Draft, error) {
		staged.Add(1)
		return conversation.Draft{Ref: "v2", Missing: []string{"goal"}}, nil
	}
	results := make(chan error, 16)
	start := make(chan struct{})
	for i := range cap(results) {
		go func() {
			<-start
			_, err := s.Respond(ctx, conversation.Turn{ID: fmt.Sprint(i), Kind: conversation.Answer, Ticket: first.Ticket, Fields: []string{"topic"}})
			results <- err
		}()
	}
	close(start)
	winners := 0
	for range cap(results) {
		err := <-results
		if err == nil {
			winners++
		} else if !errors.Is(err, checkpoint.ErrBusy) && !errors.Is(err, conversation.ErrStale) {
			t.Fatal(err)
		}
	}
	if winners != 1 || staged.Load() != 1 {
		t.Fatal(winners, staged.Load())
	}
}

func TestTwoChatsAndScopeDrift(t *testing.T) {
	ctx, s, d := setup(t)
	_, err := s.Resume(ctx)
	check(t, err, checkpoint.ErrNotFound)
	_, err = s.Start(context.Background(), d)
	check(t, err, denied)
	one, err := s.Start(ctx, d)
	check(t, err, nil)
	for _, change := range []func(*checkpoint.Scope){
		func(scope *checkpoint.Scope) { scope.Actor = "other" },
		func(scope *checkpoint.Scope) { scope.Subject = "other" },
		func(scope *checkpoint.Scope) { scope.Thread = "other" },
		func(scope *checkpoint.Scope) { scope.Boundary = "other" },
		func(scope *checkpoint.Scope) { scope.Release++ },
	} {
		other := s
		change(&other.Run.Scope)
		snap, err := other.Resume(context.WithValue(ctx, principal{}, other.Run.Scope.Actor))
		check(t, err, checkpoint.ErrConflict)
		if snap != (conversation.Snapshot{}) {
			t.Fatal(snap)
		}
	}
	h := s
	h.Run.Scope.Tenant = "other"
	_, err = h.Resume(ctx)
	check(t, err, checkpoint.ErrNotFound)
	h = s
	h.Questions, err = flow.CompileCollection([]byte(strings.Replace(form, `"version":1`, `"version":2`, 1)), "goal", "topic")
	check(t, err, nil)
	_, err = h.Resume(ctx)
	check(t, err, checkpoint.ErrConflict)
	h.Questions, err = flow.CompileCollection([]byte(form), "goal", "topic")
	check(t, err, nil)
	names := h.Questions.Fields()
	names[0] = "tampered"
	restored, err := h.Resume(ctx)
	check(t, err, nil)
	if restored != one {
		t.Fatal(restored)
	}
	h.Run.Scope.Thread = "other"
	h.Run.Scope.RunID = "other-task"
	two, err := h.Start(ctx, d)
	check(t, err, nil)
	_, err = h.Respond(ctx, conversation.Turn{ID: "mix", Ticket: one.Ticket, Kind: conversation.Cancel})
	check(t, err, conversation.ErrStale)
	respond(t, ctx, h, two, conversation.Cancel)
	got, err := s.Resume(ctx)
	check(t, err, nil)
	if got != one {
		t.Fatal(got)
	}
}

func TestValidationAndPermissionChange(t *testing.T) {
	ctx, s, d := setup(t)
	bad := s
	bad.Authorize = nil
	_, err := bad.Start(ctx, d)
	check(t, err, conversation.ErrInvalid)
	bad = s
	bad.Run.Store = struct{ checkpoint.Store }{s.Run.Store}
	_, err = bad.Start(ctx, d)
	check(t, err, checkpoint.ErrInvalid)
	for _, invalid := range []conversation.Draft{{Ref: "message content"}, {Ref: "v1", Missing: []string{"invalid"}}, {Ref: "v1", Missing: []string{"topic", "topic"}}} {
		_, err = s.Start(ctx, invalid)
		check(t, err, conversation.ErrInvalid)
	}
	snap, err := s.Start(ctx, d)
	check(t, err, nil)
	for _, invalid := range []conversation.Turn{
		{Kind: conversation.Question}, {Kind: conversation.Start}, {Kind: conversation.Kind("approve")},
		{Kind: conversation.Cancel, Fields: []string{"goal"}}, {Kind: conversation.Answer}, {Kind: conversation.Correct, Fields: []string{"topic", "topic"}}, {Kind: conversation.Answer, Fields: []string{"unknown"}},
	} {
		invalid.Ticket = snap.Ticket
		invalid.ID = "invalid"
		_, err = s.Respond(ctx, invalid)
		check(t, err, conversation.ErrInvalid)
	}
	turn := conversation.Turn{ID: "message-1", Kind: conversation.Answer, Ticket: snap.Ticket, Fields: []string{"topic"}}
	_, err = s.Respond(ctx, turn)
	check(t, err, conversation.ErrInvalid)
	s.Stage = func(context.Context, conversation.Edit) (conversation.Draft, error) {
		t.Fatal("unexpected staging")
		return d, nil
	}
	_, err = s.Respond(context.Background(), turn)
	check(t, err, denied)
	_, err = s.Respond(ctx, conversation.Turn{ID: "early", Kind: conversation.Seal, Ticket: snap.Ticket})
	check(t, err, conversation.ErrTransition)
	_, err = s.Respond(ctx, conversation.Turn{ID: "guess", Kind: conversation.Correct, Ticket: snap.Ticket, Fields: turn.Fields})
	check(t, err, conversation.ErrTransition)
	for _, draft := range []conversation.Draft{d, {Ref: "new"}, {Ref: "new", Missing: []string{"topic"}}, {Ref: "new", Missing: []string{"undefined"}}} {
		s.Stage = func(context.Context, conversation.Edit) (conversation.Draft, error) { return draft, nil }
		_, err = s.Respond(ctx, turn)
		check(t, err, conversation.ErrInvalid)
	}
	rejected := errors.New("no supporting evidence")
	s.Stage = func(context.Context, conversation.Edit) (conversation.Draft, error) { return d, rejected }
	_, err = s.Respond(ctx, turn)
	check(t, err, rejected)
	revoked := false
	s.Authorize = func(ctx context.Context, a conversation.Access) error {
		if revoked {
			return denied
		}
		return authorize(ctx, a)
	}
	s.Stage = func(context.Context, conversation.Edit) (conversation.Draft, error) {
		revoked = true
		return conversation.Draft{Ref: "new", Missing: []string{"goal"}}, nil
	}
	got, err := s.Respond(ctx, turn)
	check(t, err, denied)
	if got != (conversation.Snapshot{}) {
		t.Fatal(got)
	}
	revoked = false
	got, err = s.Resume(ctx)
	check(t, err, nil)
	if got != snap {
		t.Fatal(got)
	}
}
