package manticore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/memory"
	"github.com/bemulima/codechuman-ai/search"
	"github.com/bemulima/codechuman-ai/search/manticore"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

var first = memory.Ref{ID: strings.Repeat("a", 64), Revision: 2}
var text = search.Query{Text: "coffee", Limit: 2}

func TestClientValidation(t *testing.T) {
	for _, endpoint := range []string{"", "http://example.org", "https://u:p@host", "https://example.org/path", "https://host?key=test", "https://host#fragment", "ftp://127.0.0.1"} {
		if _, err := manticore.New(endpoint, "facts", 3, nil); err != search.ErrInvalid {
			t.Fatal(endpoint, err)
		}
	}
	for _, table := range []string{"", "a.b", "test;drop", "a b", "a/b", "1abc", strings.Repeat("a", 64)} {
		if _, err := manticore.New("https://index", table, 0, nil); err != search.ErrInvalid {
			t.Fatal(table, err)
		}
	}
	for _, dims := range []int{-1, search.MaxDimensions + 1} {
		if _, err := manticore.New("http://[::1]:9308", "facts", dims, nil); err != search.ErrInvalid {
			t.Fatal(dims, err)
		}
	}
	ctx := context.Background()
	c, err := manticore.New("http://127.0.0.1:9308", "facts", 0, roundTrip(func(*http.Request) (*http.Response, error) { t.Fatal("request sent"); return nil, nil }))
	if err != nil || strings.Contains(c.Schema(), "embedding") {
		t.Fatal(c, err)
	}
	if err := c.Put(ctx, search.Document{Ref: first, Projection: search.Projection{ID: 1, Vector: []float32{1}}, ExpiresAt: time.Now()}); err != search.ErrInvalid {
		t.Fatal(err)
	}
	if err := c.Remove(ctx, memory.Ref{}); err != search.ErrInvalid {
		t.Fatal(err)
	}
	for _, allowed := range [][]memory.Ref{nil, {{}}, {first, first}, make([]memory.Ref, search.MaxSlots+1)} {
		if _, err := c.Rank(ctx, text, allowed); err != search.ErrInvalid {
			t.Fatal(err)
		}
	}
	if _, err := c.Rank(ctx, search.Query{Vector: []float32{1}, Limit: 1}, []memory.Ref{first}); err != search.ErrInvalid {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.PurgeExpired(ctx); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestProtocol(t *testing.T) {
	ctx := context.Background()
	vector := []float32{0, 1, 0}
	doc := search.Document{Ref: first, Projection: search.Projection{ID: 42, Text: "coffee", Vector: vector}, ExpiresAt: time.Now().Add(time.Hour)}
	var path, reply string
	var sent map[string]any
	c, err := manticore.New("https://index/", "facts", 3, roundTrip(func(r *http.Request) (*http.Response, error) {
		sent = nil
		if r.Method != "POST" || r.URL.String() != "https://index"+path || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&sent) != nil || sent["table"] != "facts" {
			t.Fatal(r.URL, sent)
		}
		return response(200, reply), nil
	}))
	if err != nil || !strings.Contains(c.Schema(), "knn_dims='3'") {
		t.Fatal(c, err)
	}
	path, reply = "/replace", `{"table":"facts","id":42,"result":"created"}`
	if err := c.Put(ctx, doc); err != nil {
		t.Fatal(err)
	}
	data := sent["doc"].(map[string]any)
	if sent["id"] != float64(42) || len(data) != 6 || data["ref_tag"] != first.ID+"/2" || data["expires_ms"] != float64(doc.ExpiresAt.UnixMilli()) || data["content"] != "coffee" {
		t.Fatal(sent)
	}
	reply = `{"table":"facts","id":43,"result":"created"}`
	if err := c.Put(ctx, doc); err != search.ErrResponse {
		t.Fatal(err)
	}
	path, reply = "/search", fmt.Sprintf(`{"hits":{"hits":[{"_source":{"slot_id":"%s","rev":2,"content":"untrusted"}}]}}`, first.ID)
	for _, q := range []search.Query{text, {Vector: vector, Limit: 1}, {Vector: vector, Text: "coffee", Limit: 2}} {
		got, err := c.Rank(ctx, q, []memory.Ref{first})
		if err != nil || !slices.Equal(got, []memory.Ref{first}) {
			t.Fatal(got, err)
		}
		raw, _ := json.Marshal(sent)
		body := string(raw)
		for _, expected := range []string{first.ID + "/2", `"expires_ms":{"gt":`, `"_source":["slot_id","rev"]`} {
			if !strings.Contains(body, expected) {
				t.Fatal(body)
			}
		}
		if (sent["knn"] != nil) != (len(q.Vector) > 0) || strings.Contains(body, `"match":`) != (q.Text != "") || strings.Contains(body, `"fusion_method":"rrf"`) != (q.Text != "" && len(q.Vector) > 0) {
			t.Fatal(body)
		}
	}
	path, reply = "/delete", `{"table":"facts","deleted":0}`
	if err := c.Remove(ctx, first); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sent)
	if !strings.Contains(string(raw), `"rev":{"lte":2}`) || !strings.Contains(string(raw), first.ID) {
		t.Fatal(sent)
	}
	if err := c.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(sent)
	if !strings.Contains(string(raw), `"expires_ms":{"lte":`) {
		t.Fatal(sent)
	}
	reply = `{"table":"facts"}`
	if err := c.Remove(ctx, first); err != search.ErrResponse {
		t.Fatal(err)
	}
}

func TestUntrustedResponses(t *testing.T) {
	hit := fmt.Sprintf(`{"_source":{"slot_id":"%s","rev":2}}`, first.ID)
	for _, tc := range []struct {
		code int
		body string
		want error
	}{
		{0, "", search.ErrUnavailable},
		{400, "private query", search.ErrResponse},
		{503, "", search.ErrUnavailable},
		{429, "", search.ErrUnavailable},
		{302, "", search.ErrResponse},
		{200, `{"timed_out":true}`, search.ErrUnavailable},
		{200, `{"error":"private text"}`, search.ErrResponse},
		{200, strings.Repeat(" ", 256<<10) + `{"hits":{"hits":[]}}`, search.ErrResponse},
		{200, `{"hits":{}}`, search.ErrResponse},
		{200, `{"hits":{"hits":[]}}{}`, search.ErrResponse},
		{200, `{"hits":{"hits":[` + strings.Replace(hit, `"rev":2`, `"rev":1`, 1) + `]}}`, search.ErrResponse},
		{200, `{"hits":{"hits":[` + hit + "," + hit + `]}}`, search.ErrResponse},
		{200, `{"hits":{"hits":[]}}`, nil},
	} {
		calls := 0
		c, err := manticore.New("https://index", "facts", 0, roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if tc.code == 0 {
				return nil, errors.New("private credentials")
			}
			res := response(tc.code, tc.body)
			if tc.code == 302 {
				res.Header.Set("Location", "https://other.invalid/search")
			}
			return res, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Rank(context.Background(), text, []memory.Ref{first})
		if len(got) != 0 || err != tc.want || calls != 1 {
			t.Fatal(tc.code, len(tc.body), got, err, calls)
		}
	}
}
