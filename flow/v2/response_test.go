package flowv2_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bemulima/codechuman-ai/budget"
	v2 "github.com/bemulima/codechuman-ai/flow/v2"
	"github.com/bemulima/codechuman-ai/model"
)

func TestGeneration(t *testing.T) {
	for _, mode := range []string{"success", "zero", "limit", "reject", "timeout", "invalid", "unavailable", "local", "cancel", "missing"} {
		t.Run(mode, func(t *testing.T) {
			c := parcelConfig()
			doc := fixture(t, "parcel.yaml")
			if mode == "local" {
				doc = strings.Replace(doc, "    prompt: order.welcome", "", 1)
			}
			if mode == "timeout" {
				c.AttemptTimeout = 25 * time.Millisecond
			}
			if mode == "missing" {
				op := c.Reads["parcel.status"]
				op.Execute = func(context.Context, v2.Values) (v2.Values, error) { return nil, nil }
				c.Reads["parcel.status"] = op
			}
			type privateKey struct{}
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), privateKey{}, "private"))
			defer cancel()
			calls := 0
			c.Gateway = model.Func(func(call context.Context, req model.Request) (string, error) {
				calls++
				if call.Value(privateKey{}) != nil {
					t.Fatal("caller context leaked")
				}
				if req.Input != `{"status":"paid"}` || req.System != "Greet briefly" {
					t.Fatalf("incorrect projection")
				}
				switch mode {
				case "timeout":
					<-call.Done()
					return "", call.Err()
				case "unavailable":
					return "discard", model.ErrUnavailable
				case "reject":
					return "", model.ErrRejected
				case "invalid":
					return "Arrives Thursday", nil
				case "cancel":
					cancel()
				}
				return "Welcome!", nil
			})
			plan := compile(t, doc)
			e, err := plan.Prepare(c)
			if err != nil {
				t.Fatal(err)
			}
			c.Assets.Prompts["order.welcome"].Fields[0] = "eta"
			delete(c.Assets.Templates, "order.full")
			delete(c.Reads, "parcel.status")
			tokens := int64(1000)
			if mode == "limit" {
				tokens = 99
			}
			ledger, err := budget.New(budget.Limits{Calls: 3, Tokens: tokens, Bytes: 2048})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "zero" {
				ledger = budget.Attempt{}
			}
			out, err := e.Execute(ctx, ledger)
			wantBody, wantMode, wantCalls := "Order paid. Delivery Friday", "fallback", 1
			var wantErr error
			switch mode {
			case "success":
				wantBody = "Welcome!\n\n" + wantBody
				wantMode = "generated"
			case "local":
				wantMode = "local"
				wantCalls = 0
			case "limit", "zero":
				wantCalls = 0
			case "cancel":
				wantErr = context.Canceled
				wantBody = ""
			case "missing":
				wantErr = v2.ErrMissing
				wantBody = ""
				wantCalls = 0
			}
			if !errors.Is(err, wantErr) || out.Body != wantBody || calls != wantCalls || out.ModelCalls != calls || err == nil && out.Outcome != wantMode {
				t.Fatal(out, calls, err)
			}
			if mode != "zero" && ledger.Snapshot().Calls != int64(calls) {
				t.Fatal(ledger.Snapshot())
			}
			for _, secret := range []string{"Friday", "paid", "Welcome!", "Greet briefly", "42"} {
				if strings.Contains(fmt.Sprint(out.Transitions), secret) {
					t.Fatal("trace leak")
				}
			}
		})
	}
}

func TestIndependentTurns(t *testing.T) {
	type key struct{}
	c := parcelConfig()
	op := c.Reads["order.status"]
	op.Execute = func(ctx context.Context, _ v2.Values) (v2.Values, error) {
		return v2.Values{"status": ctx.Value(key{})}, nil
	}
	c.Reads["order.status"] = op
	c.Assets.Locale = "ru"
	basic := c.Assets.Templates["order.basic"]
	basic.Text = "Заказ {status}"
	c.Assets.Templates["order.basic"] = basic
	e := engine(t, c)
	for i := range 32 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			label := fmt.Sprintf("№%d {other}", i)
			ctx := context.WithValue(context.Background(), key{}, label)
			out, err := e.Execute(ctx, budget.Attempt{})
			if err != nil || out.Locale != "ru" || out.AssetVersion != 3 || out.Body != "Заказ "+label {
				t.Fatal(out, err)
			}
		})
	}
}
