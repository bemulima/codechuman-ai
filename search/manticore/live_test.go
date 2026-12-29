//go:build manticore

package manticore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/events"
	"github.com/bemulima/codechuman-ai/memory"
	"github.com/bemulima/codechuman-ai/search"
	"github.com/bemulima/codechuman-ai/search/manticore"
)

const endpoint = "http://127.0.0.1:9308"

func migration(t *testing.T, sql string) {
	t.Helper()
	client := http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Post(endpoint+"/sql?mode=raw", "application/x-www-form-urlencoded", strings.NewReader(sql))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var reply []struct{ Error string }
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&reply) != nil || len(reply) != 1 || reply[0].Error != "" {
		t.Fatalf("migration failed: %d %v", res.StatusCode, reply)
	}
}

func TestLive(t *testing.T) {
	if os.Getenv("CAI_MANTICORE_TEST") != "1" {
		t.Skip("requires a disposable Manticore instance on loopback")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	table := fmt.Sprintf("cai_test_%d", time.Now().UnixNano())
	client, err := manticore.New(endpoint, table, 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	migration(t, client.Schema())
	defer migration(t, "DROP TABLE "+table)

	coffee := memory.Ref{ID: strings.Repeat("a", 64), Revision: 1}
	tea := memory.Ref{ID: strings.Repeat("b", 64), Revision: 2}
	other := memory.Ref{ID: strings.Repeat("c", 64), Revision: 1}
	expired := memory.Ref{ID: strings.Repeat("d", 64), Revision: 1}
	newer := memory.Ref{ID: coffee.ID, Revision: 2}
	fresh := time.Now().Add(time.Hour)
	put := func(id int64, ref memory.Ref, content string, vector []float32, expires time.Time) {
		t.Helper()
		d := search.Document{Ref: ref, ExpiresAt: expires, Projection: search.Projection{ID: id, Text: content, Vector: vector}}
		if err := client.Put(ctx, d); err != nil {
			t.Fatalf("put %d: %v", id, err)
		}
	}
	x, y := []float32{1, 0, 0}, []float32{0, 1, 0}
	put(1, coffee, "black coffee", x, fresh)
	put(1, coffee, "black coffee", x, fresh)
	put(2, tea, "green tea", y, fresh)
	put(3, other, "coffee", y, fresh)
	put(4, expired, "coffee", y, time.Now().Add(-time.Hour))
	put(5, newer, "coffee with milk", y, fresh)
	refs := []memory.Ref{coffee, tea, expired}
	check := func(q search.Query, want ...memory.Ref) {
		t.Helper()
		got, err := client.Rank(ctx, q, refs)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("query %+v: %v %v, want %v", q, got, err, want)
		}
	}
	text := search.Query{Text: "coffee", Limit: 5}
	check(text, coffee)
	check(search.Query{Vector: y, Limit: 1}, tea)
	check(search.Query{Text: "coffee", Vector: y, Limit: 5}, coffee, tea)
	if err := client.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := client.Remove(ctx, coffee); err != nil {
			t.Fatal(err)
		}
	}
	check(text)
	refs = append(refs, newer)
	check(text, newer)
	check(search.Query{Text: "tea", Limit: 1}, tea)

	plain, err := manticore.New(endpoint, table+"_text", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	migration(t, plain.Schema())
	defer migration(t, "DROP TABLE "+table+"_text")
	client = plain
	put(1, coffee, "black coffee", nil, fresh)
	check(text, coffee)
	testLiveWithdrawal(t, ctx, plain)
}

// Withdraw after Manticore found the hit but before the SDK processes it.
type duringRank struct {
	*manticore.Client
	after func()
}

func (i duringRank) Rank(ctx context.Context, q search.Query, allowed []memory.Ref) ([]memory.Ref, error) {
	hits, err := i.Client.Rank(ctx, q, allowed)
	if err == nil && len(hits) == 1 {
		i.after()
	}
	return hits, err
}

func testLiveWithdrawal(t *testing.T, ctx context.Context, client *manticore.Client) {
	t.Helper()
	engine := memory.Engine[string]{
		Store:     &memory.InMemory{},
		Authorize: func(context.Context, memory.Access) error { return nil },
		Verify:    func(context.Context, memory.Evidence) error { return nil },
		Validate:  func(context.Context, memory.Evidence, string) error { return nil },
	}
	slot := memory.Slot{Scope: memory.Scope{Tenant: "shop", Agent: "service", Subject: "customer", Boundary: "menu", Purpose: "order", Thread: "test"}, Key: "drink"}
	candidate := memory.Candidate[string]{Slot: slot, Value: "private choice", Source: memory.Source{Ref: "order/1", Revision: 1}, ExpiresAt: time.Now().Add(time.Hour)}
	ticket, err := engine.Propose(ctx, candidate)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := engine.Confirm(ctx, candidate, memory.Consent{Ticket: ticket, Ref: "decision"})
	if err != nil {
		t.Fatal(err)
	}
	allow := func(context.Context, memory.Slot, memory.Ref) (bool, error) { return true, nil }
	projector := search.Projector[string]{Engine: engine, Index: client, Allow: allow,
		Slot: func(context.Context, string) (memory.Slot, error) { return slot, nil },
		Project: func(context.Context, memory.Slot, memory.Fact[string]) (search.Projection, error) {
			return search.Projection{ID: 2, Text: "coffee"}, nil
		},
	}
	deliver := func(c events.Change) {
		t.Helper()
		data, err := c.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := events.Consume(ctx, data, projector.Publish); err != nil {
			t.Fatal(err)
		}
	}
	created := events.Change{Ref: ref, Status: memory.Confirmed}
	deliver(created)
	q := search.Query{Text: "coffee", Limit: 1}
	f := search.Finder[string]{Engine: engine, Index: client, Allow: allow, Authorize: func(context.Context, memory.Scope, search.Query) error { return nil }}
	slots := []memory.Slot{slot}
	if got, err := f.Find(ctx, q, slots); err != nil || len(got) != 1 || got[0].Value != candidate.Value {
		t.Fatal(got, err)
	}
	var revoked memory.Ref
	f.Index = duringRank{client, func() {
		revoked, err = engine.Revoke(ctx, slot, ref)
		if err != nil {
			t.Fatal(err)
		}
	}}
	if got, err := f.Find(ctx, q, slots); err != nil || len(got) != 0 || !revoked.Valid() {
		t.Fatal(got, err, revoked)
	}
	// The index still has a match. Only authorized structured reads are safe.
	if got, err := client.Rank(ctx, q, []memory.Ref{ref}); err != nil || !slices.Equal(got, []memory.Ref{ref}) {
		t.Fatal(got, err)
	}
	deliver(events.Change{Ref: revoked, Status: memory.Revoked})
	deliver(created)
	if got, err := client.Rank(ctx, q, []memory.Ref{ref}); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}
