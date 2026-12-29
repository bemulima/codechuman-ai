// Package chatcompletions implements the text-only, non-streaming subset
// of the OpenAI-compatible Chat Completions protocol.
package chatcompletions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bemulima/codechuman-ai/model"
)

const maxResponse = 1 << 20

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type request struct {
	Model    string    `json:"model"`
	Messages []message `json:"messages"`
}

type response struct {
	Choices []struct {
		Finish  string `json:"finish_reason"`
		Message struct {
			message
			Refusal      string            `json:"refusal"`
			ToolCalls    []json.RawMessage `json:"tool_calls"`
			FunctionCall *json.RawMessage  `json:"function_call"`
		} `json:"message"`
	} `json:"choices"`
}

// New takes a trusted full endpoint URL, model name, optional bearer token
// and optional transport. Pass nil for the standard Go transport. Remote
// endpoints require HTTPS. Redirects are never followed.
func New(endpoint, modelName, token string, transport http.RoundTripper) (model.Gateway, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) ||
		!utf8.ValidString(modelName) || strings.TrimSpace(modelName) == "" || len(modelName) > 256 ||
		strings.ContainsAny(token, "\r\n\t ") {
		return nil, model.ErrInvalid
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return model.Func(func(ctx context.Context, in model.Request) (string, error) {
		payload, err := json.Marshal(request{Model: modelName, Messages: []message{
			{Role: "system", Content: in.System}, {Role: "user", Content: in.Input},
		}})
		if err != nil {
			return "", model.ErrInvalid
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return "", model.ErrInvalid
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", transportError(ctx, err)
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			return "", model.ErrUnavailable
		case resp.StatusCode != http.StatusOK:
			return "", model.ErrRejected
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
		if err != nil {
			return "", transportError(ctx, err)
		}
		return decode(raw)
	}), nil
}

func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return model.ErrUnavailable
}

func decode(raw []byte) (string, error) {
	var result response
	if len(raw) > maxResponse || !utf8.Valid(raw) || json.Unmarshal(raw, &result) != nil || len(result.Choices) != 1 {
		return "", model.ErrResponse
	}
	c := result.Choices[0]
	m := c.Message
	if c.Finish != "stop" || m.Role != "assistant" || strings.TrimSpace(m.Content) == "" ||
		m.Refusal != "" || len(m.ToolCalls) != 0 || m.FunctionCall != nil {
		return "", model.ErrResponse
	}
	return m.Content, nil
}
