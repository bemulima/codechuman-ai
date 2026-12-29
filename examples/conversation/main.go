// A learner corrects a draft and asks an unrelated question during review.
// The host supplies verified events. No course is assigned.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/conversation"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/interrupt"
)

//go:embed details.json
var details []byte

type actorKey struct{}
type plan struct{ Topic, Goal string }

var denied = errors.New("access denied")

func authorize(ctx context.Context, a conversation.Access) error {
	if a.Scope.Actor != ctx.Value(actorKey{}) || a.Scope.Subject != "learner" || a.Scope.Thread != "chat-7" {
		return denied
	}
	return nil
}

// Single-threaded stand-in for private immutable application storage.
// Each incoming ID identifies one authenticated, validated message.
type drafts map[string]plan

func (d drafts) stage(_ context.Context, e conversation.Edit) (conversation.Draft, error) {
	p, ok := d[e.Before.Ref]
	if !ok || len(e.Fields) != 1 {
		return conversation.Draft{}, conversation.ErrInvalid
	}
	switch {
	case e.Access.EventID == "m1" && e.Access.Kind == conversation.Answer && e.Fields[0] == "topic":
		p.Topic = "JavaScript"
	case e.Access.EventID == "m3" && e.Access.Kind == conversation.Correct && e.Fields[0] == "topic":
		p.Topic = "Go"
	case e.Access.EventID == "m4" && e.Access.Kind == conversation.Answer && e.Fields[0] == "goal":
		p.Goal = "write a CLI"
	default:
		return conversation.Draft{}, conversation.ErrInvalid
	}
	candidate := conversation.Draft{Ref: e.Key}
	if p.Topic == "" {
		candidate.Missing = append(candidate.Missing, "topic")
	}
	if p.Goal == "" {
		candidate.Missing = append(candidate.Missing, "goal")
	}
	d[e.Key] = p
	return candidate, nil
}

func run() error {
	ctx := context.WithValue(context.Background(), actorKey{}, "learner")
	questions, err := flow.CompileCollection(details, "goal", "topic")
	if err != nil {
		return err
	}
	scope := checkpoint.Scope{Tenant: "academy", RunID: "draft-1", Thread: "chat-7", Actor: "learner", Subject: "learner", Boundary: "plan-1", Release: 1}
	run := checkpoint.Run{Store: &checkpoint.Memory{}, Scope: scope, TTL: time.Minute}
	private := drafts{"initial": {}}
	session := conversation.Session{Run: run, Questions: questions, Authorize: authorize, Stage: private.stage}
	current, err := session.Start(ctx, conversation.Draft{Ref: "initial", Missing: []string{"topic", "goal"}})
	if err != nil {
		return err
	}
	// Each iteration simulates a separate request bound to the displayed prompt.
	for _, event := range []conversation.Turn{
		{ID: "m1", Kind: conversation.Answer, Fields: []string{"topic"}},
		{ID: "m2", Kind: conversation.Explain},
		{ID: "m3", Kind: conversation.Correct, Fields: []string{"topic"}},
		{ID: "m4", Kind: conversation.Answer, Fields: []string{"goal"}},
		{ID: "m5", Kind: conversation.Seal},
	} {
		event.Ticket = current.Ticket
		current, err = session.Respond(ctx, event)
		if err != nil {
			return err
		}
		p := private[current.Ref]
		switch current.Prompt {
		case conversation.AskField:
			fmt.Printf("What would you like to do with %s?\n", p.Topic)
		case conversation.ExplainField:
			fmt.Println("For example, build a command-line tool.")
		case conversation.Review:
			fmt.Printf("Draft: %s to %s\n", p.Topic, p.Goal)
		}
	}
	if current.Prompt != conversation.Sealed {
		return conversation.ErrTransition
	}

	// A frozen draft can now be presented for explicit approval on a distinct run.
	run.Scope.RunID = "approval-1"
	gate := interrupt.Gate[plan]{Run: run, Action: "plan.create", Authorize: func(ctx context.Context, a interrupt.Access) error {
		return authorize(ctx, conversation.Access{Scope: a.Scope})
	}}
	pending, err := gate.Open(ctx, interrupt.Proposal[plan]{Revision: 1, Payload: private[current.Ref], ExpiresAt: time.Now().Add(time.Hour), Allowed: interrupt.Approve | interrupt.Cancel})
	if err != nil {
		return err
	}
	if err := findCourses(ctx, run); err != nil {
		return err
	}
	resumed, err := gate.Inspect(ctx)
	if err != nil {
		return err
	}
	if resumed != pending {
		return errors.New("review changed during catalogue read")
	}
	fmt.Printf("Plan approval: %s\n", resumed.Status)
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
