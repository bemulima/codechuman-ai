//go:build integration && unix

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/checkpoint"
	"github.com/bemulima/codechuman-ai/checkpoint/postgres"
	"github.com/bemulima/codechuman-ai/conversation"
	"github.com/bemulima/codechuman-ai/flow"
)

const conversationForm = `{"code":"order","version":1,"intent":"order.next","entry":"size","steps":[
 {"id":"size","kind":"guard","action":"size","next":{"true":"which","false":"pickup"}},
 {"id":"which","kind":"collect","action":"size"},
 {"id":"pickup","kind":"guard","action":"pickup","next":{"true":"when","false":"done"}},
 {"id":"when","kind":"collect","action":"pickup"},
 {"id":"done","kind":"end"}
]}`

func conversationSession(t *testing.T, db *sql.DB) conversation.Session {
	t.Helper()
	fields, err := flow.CompileCollection([]byte(conversationForm), "size", "pickup")
	if err != nil {
		t.Fatal(err)
	}
	return conversation.Session{
		Run:       checkpoint.Run{Store: postgres.Store{DB: db}, Scope: testScope("conversation"), TTL: time.Second},
		Questions: fields,
		Authorize: func(ctx context.Context, a conversation.Access) error {
			if ctx.Value(actorKey{}) != a.Scope.Actor {
				return accessDenied
			}
			return nil
		},
	}
}

func sizeAnswer(s conversation.Snapshot) conversation.Turn {
	return conversation.Turn{ID: "private-event", Kind: conversation.Answer, Ticket: s.Ticket, Fields: []string{"size"}}
}

func conversationWorker(t *testing.T, db *sql.DB, mode string) {
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), actorKey{}, "actor"), 10*time.Second)
	defer cancel()
	session := conversationSession(t, db)
	session.Stage = func(ctx context.Context, e conversation.Edit) (conversation.Draft, error) {
		if e.Before.Ref != "draft/1" || e.Before.Field != "size" || e.Access.EventID != "private-event" {
			t.Fatal(e)
		}
		// The host can safely prepare the same private version after losing a
		// response. The checkpoint remains the sole pointer to the visible draft.
		if _, err := db.ExecContext(ctx, "INSERT INTO draft_versions(edit_key,answer) VALUES ($1,'private-size') ON CONFLICT DO NOTHING", e.Key); err != nil {
			t.Fatal(err)
		}
		if mode == "conversation-stage" {
			os.Exit(crashExit)
		}
		var answer string
		if err := db.QueryRowContext(ctx, "SELECT answer FROM draft_versions WHERE edit_key=$1", e.Key).Scan(&answer); err != nil || answer != "private-size" {
			t.Fatal(err)
		}
		return conversation.Draft{Ref: "draft/2", Missing: []string{"pickup"}}, nil
	}
	var current conversation.Snapshot
	var err error
	for {
		current, err = session.Resume(ctx)
		if !errors.Is(err, checkpoint.ErrBusy) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || current.Prompt != conversation.Rephrase || current.Field != "size" {
		t.Fatal(current, err)
	}
	after, err := session.Respond(ctx, sizeAnswer(current))
	if err != nil || after.Field != "pickup" {
		t.Fatal(after, err)
	}
	os.Exit(crashExit)
}

func testConversation(t *testing.T, dir string, db, other *sql.DB) {
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), actorKey{}, "actor"), 20*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, "CREATE TABLE draft_versions(edit_key text PRIMARY KEY, answer text NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	session := conversationSession(t, db)
	first, err := session.Start(ctx, conversation.Draft{Ref: "draft/1", Missing: []string{"size", "pickup"}})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := session.Respond(ctx, conversation.Turn{ID: "uncertain", Ticket: first.Ticket, Kind: conversation.Clarify})
	if err != nil || pending.Prompt != conversation.Rephrase {
		t.Fatal(pending, err)
	}
	for _, mode := range []string{"conversation-stage", "conversation-saved"} {
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPostgres$", "--", mode, dir)
		out, err := child.CombinedOutput()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != crashExit {
			t.Fatalf("%s worker: %v %s", mode, err, out)
		}
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM draft_versions").Scan(&count); err != nil || count != 1 {
			t.Fatal(err, count)
		}
	}
	rebuilt := conversationSession(t, other)
	if got, err := rebuilt.Resume(context.WithValue(ctx, actorKey{}, "other")); !errors.Is(err, accessDenied) || got != (conversation.Snapshot{}) {
		t.Fatal(got, err)
	}
	resumed, err := rebuilt.Resume(ctx)
	if err != nil || resumed.Ref != "draft/2" || resumed.Field != "pickup" || resumed.Ticket.Revision != 3 {
		t.Fatal(resumed, err)
	}
	if _, err := rebuilt.Respond(ctx, sizeAnswer(pending)); !errors.Is(err, conversation.ErrDuplicate) {
		t.Fatal(err)
	}
	var row string
	if err := db.QueryRowContext(ctx, "SELECT row_to_json(c)::text FROM codechuman_ai_checkpoint_v1 c WHERE step='conv1.ask' AND lease_until IS NULL").Scan(&row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, "private-") {
		t.Fatal("checkpoint retained private data")
	}
	// A new turn can correct size without losing the outstanding pickup question.
	rebuilt.Stage = func(_ context.Context, e conversation.Edit) (conversation.Draft, error) {
		if e.Before != resumed {
			t.Fatal(e)
		}
		return conversation.Draft{Ref: "draft/3", Missing: []string{"pickup"}}, nil
	}
	next, err := rebuilt.Respond(ctx, conversation.Turn{ID: "edit", Kind: conversation.Correct, Ticket: resumed.Ticket, Fields: []string{"size"}})
	if err != nil || next.Field != "pickup" || next.Ref != "draft/3" {
		t.Fatal(next, err)
	}
	if _, err := rebuilt.Respond(ctx, sizeAnswer(pending)); !errors.Is(err, conversation.ErrStale) {
		t.Fatal(err)
	}
	got, err := session.Resume(ctx)
	if err != nil || got != next {
		t.Fatal(got, err)
	}
	t.Log("two process exits, one staged version for the answer, duplicate refused, correction preserved the pending question")
}
