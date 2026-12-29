package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/model"
	"github.com/bemulima/codechuman-ai/model/chatcompletions"
)

func Example() {
	main()
	// Output:
	// Show my progress: temporarily unavailable (profile checks: 1)
	// Find Go courses: Go basics, Go concurrency (profile checks: 0)
}

type simulatedProvider struct {
	t     *testing.T
	calls int
}

func (s *simulatedProvider) RoundTrip(req *http.Request) (*http.Response, error) {
	s.calls++
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	_ = req.Body.Close()
	if bytes.Contains(body, []byte("private-session")) || !bytes.Contains(body, []byte("Find a Go class")) {
		s.t.Fatal("unexpected context sent to gateway")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
		`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"course.search"}}]}`))}, nil
}

func TestGatewayReplacement(t *testing.T) {
	transport := &simulatedProvider{t: t}
	gateway, err := chatcompletions.New("https://gateway.invalid/v1/chat/completions", "demo", "", transport)
	if err != nil {
		t.Fatal(err)
	}
	profile := capability.Source[session]{Name: "profile", Check: func(context.Context, session) error {
		t.Fatal("an unrelated read touched the profile")
		return nil
	}}
	a, err := build(profile, map[string]model.Gateway{"demo": gateway})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Ask(context.Background(), "Find a Go class", session{user: "private-session"}, nil)
	if err != nil || got.Reason != "catalogue" || transport.calls != 1 {
		t.Fatal(got, err, transport.calls)
	}
}
