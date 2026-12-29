// Package model defines a minimal text gateway. Providers and credentials
// belong to the embedding application.
package model

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalid     = errors.New("invalid model request or configuration")
	ErrRejected    = errors.New("model request rejected")
	ErrUnavailable = errors.New("model unavailable")
	ErrResponse    = errors.New("invalid model response")
)

// Request separates trusted instructions from untrusted input.
type Request struct {
	System string
	Input  string
}

// Valid bounds each part in bytes before any model call.
func (r Request) Valid() bool {
	for _, part := range []string{r.System, r.Input} {
		if len(part) > 16<<10 || !utf8.ValidString(part) || strings.TrimSpace(part) == "" {
			return false
		}
	}
	return true
}

// Gateway implementations must respect ctx, support concurrent calls and
// avoid including secrets, input or raw provider output in errors.
type Gateway interface {
	Generate(context.Context, Request) (string, error)
}

// Func adapts a host gateway or deterministic test function.
type Func func(context.Context, Request) (string, error)

func (f Func) Generate(ctx context.Context, req Request) (string, error) {
	if f == nil || !req.Valid() {
		return "", ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	out, err := f(ctx, req)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return out, nil
}
