package model_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bemulima/codechuman-ai/model"
)

func TestFunc(t *testing.T) {
	valid := model.Request{System: "Choose one.", Input: "hello"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stub model.Func
	if _, err := stub.Generate(ctx, valid); !errors.Is(err, model.ErrInvalid) {
		t.Fatal(err)
	}
	calls := 0
	stub = func(context.Context, model.Request) (string, error) {
		calls++
		cancel()
		return "partial", nil
	}
	for _, req := range []model.Request{{}, {System: "a", Input: " "}, {System: "a", Input: strings.Repeat("x", 16385)}, {System: "a", Input: string([]byte{0xff})}} {
		if _, err := stub.Generate(ctx, req); !errors.Is(err, model.ErrInvalid) {
			t.Fatal(err)
		}
	}
	for range 2 {
		if got, err := stub.Generate(ctx, valid); got != "" || err != context.Canceled {
			t.Fatal(got, err)
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	stub = func(context.Context, model.Request) (string, error) { return "partial", model.ErrRejected }
	if got, err := stub.Generate(context.Background(), valid); got != "" || err != model.ErrRejected {
		t.Fatal(got, err)
	}
}
