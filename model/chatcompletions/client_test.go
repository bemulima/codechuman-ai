package chatcompletions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bemulima/codechuman-ai/model"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const (
	endpoint = "https://gateway.invalid/v1/chat/completions"
	success  = `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"menu.read","refusal":null}}],"usage":{"total_tokens":12}}`
)

var question = model.Request{System: "Select one.", Input: "Show me the menu"}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestGenerate(t *testing.T) {
	for _, token := range []string{"", "private-test-token"} {
		var calls int
		transport := roundTrip(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.Method != "POST" || req.URL.String() != endpoint || req.Header.Get("Content-Type") != "application/json" {
				t.Fatal("invalid request")
			}
			auth := ""
			if token != "" {
				auth = "Bearer " + token
			}
			if req.Header.Get("Authorization") != auth {
				t.Fatal("unexpected auth")
			}
			var payload request
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if payload.Model != "test-model" || len(payload.Messages) != 2 ||
				payload.Messages[0] != (message{"system", question.System}) || payload.Messages[1] != (message{"user", question.Input}) {
				t.Fatalf("unexpected messages %+v", payload)
			}
			return reply(200, success), nil
		})
		g, err := New(endpoint, "test-model", token, transport)
		if err != nil {
			t.Fatal(err)
		}
		got, err := g.Generate(context.Background(), question)
		if err != nil || got != "menu.read" || calls != 1 {
			t.Fatal(got, err, calls)
		}
	}
}

func TestInvalidConfig(t *testing.T) {
	for _, url := range []string{"", "://", "http://gateway.invalid", "https://user:pass@gateway.invalid", "https://gateway.invalid/path?secret=1", "https://gateway.invalid/#secret"} {
		if _, err := New(url, "demo", "", nil); err != model.ErrInvalid {
			t.Fatal(url, err)
		}
	}
	if _, err := New("http://127.0.0.1:8080/v1/chat/completions", "demo", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := New(endpoint, " ", "", nil); err != model.ErrInvalid {
		t.Fatal(err)
	}
	if _, err := New(endpoint, "demo", "token\r\nOther: header", nil); err != model.ErrInvalid {
		t.Fatal(err)
	}
}

func TestProviderFailuresDoNotLeakOrRetry(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{0, model.ErrUnavailable}, {401, model.ErrRejected}, {429, model.ErrUnavailable},
		{503, model.ErrUnavailable}, {307, model.ErrRejected}, {200, model.ErrResponse},
	} {
		calls := 0
		transport := roundTrip(func(req *http.Request) (*http.Response, error) {
			calls++
			if tc.status == 0 {
				return nil, errors.New("private transport details")
			}
			resp := reply(tc.status, "private server details")
			resp.Header.Set("Location", "https://other.invalid/")
			return resp, nil
		})
		g, err := New(endpoint, "demo", "token", transport)
		if err != nil {
			t.Fatal(err)
		}
		got, err := g.Generate(context.Background(), question)
		if got != "" || err != tc.want || calls != 1 {
			t.Errorf("status %d: %q, %v, %d calls", tc.status, got, err, calls)
		}
	}
}

func TestRejectAmbiguousAndPartialContent(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"choices":[{},{}]}`, success + success, success + strings.Repeat(" ", maxResponse),
		strings.Replace(success, `"stop"`, `"length"`, 1),
		strings.Replace(success, `"assistant"`, `"user"`, 1),
		strings.Replace(success, `"menu.read"`, `" "`, 1),
		strings.Replace(success, `"refusal":null`, `"refusal":"denied"`, 1),
		strings.Replace(success, `"refusal":null`, `"tool_calls":[{}]`, 1),
		strings.Replace(success, `"refusal":null`, `"function_call":{}`, 1),
	} {
		if got, err := decode([]byte(raw)); got != "" || err != model.ErrResponse {
			t.Fatal(got, err)
		}
	}
}

func TestInFlightCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g, err := New(endpoint, "demo", "", roundTrip(func(req *http.Request) (*http.Response, error) {
		cancel()
		return nil, req.Context().Err()
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := g.Generate(ctx, question); got != "" || err != context.Canceled {
		t.Fatal(got, err)
	}
}
