package main

import (
	"context"
	"errors"
	"time"

	"github.com/bemulima/codechuman-ai/capability"
	v2 "github.com/bemulima/codechuman-ai/flow/v2"
	"github.com/bemulima/codechuman-ai/model"
)

// Each fixture exposes a closed set of pure, synthetic operations.
func fixtures(scenario, dataset string) (v2.Config, v2.Event) {
	event := v2.Event{Kind: "button", Key: "order.details"}
	primary, extra := "order.status", "parcel.status"
	lookup := "tracking"
	record := v2.Values{"tracking": int64(42), "status": "paid"}
	fields := v2.Fields{"tracking": v2.Int, "status": v2.String}
	detail, value := "eta", "Friday"
	status := v2.Input{Action: primary, Field: "status", Type: v2.String}
	templates := map[string]v2.Template{
		"order.basic": {Text: "Order {status}", Inputs: v2.Inputs{"status": status}},
		"order.full":  {Text: "Order {status}. Delivery {eta}", Inputs: v2.Inputs{"status": status, "eta": {Action: extra, Field: detail, Type: v2.String}}},
	}
	prompt, template, allowed := "order.welcome", "order.full", []string{"status"}
	if dataset == "empty" {
		delete(record, lookup)
	}
	if scenario == "consultation" {
		event = v2.Event{Kind: "intent", Key: "consultation.check"}
		primary, extra = "booking.find", "calendar.slot"
		lookup = "slot"
		record = v2.Values{"confirmed": true, "slot": int64(42)}
		if dataset == "empty" {
			record = v2.Values{"confirmed": false}
		}
		fields = v2.Fields{"confirmed": v2.Bool, "slot": v2.Int}
		detail, value = "time", "10:30"
		templates = map[string]v2.Template{
			"booking.empty":     {Text: "No appointment"},
			"booking.confirmed": {Text: "Appointment confirmed"},
			"booking.details":   {Text: "Appointment at {time}", Inputs: v2.Inputs{"time": {Action: extra, Field: detail, Type: v2.String}}},
		}
		prompt, template, allowed = "booking.welcome", "booking.details", nil
	}
	reads := map[string]v2.Read{
		primary: {
			Output:    fields,
			Authorize: func(context.Context, v2.Values) error { return nil },
			Execute: func(context.Context, v2.Values) (v2.Values, error) {
				if dataset == "outage" {
					return nil, capability.ErrUnavailable
				}
				return record, nil
			}},
		extra: {
			Optional: true,
			Inputs:   v2.Inputs{"number": {Action: primary, Field: lookup, Type: v2.Int}},
			Output:   v2.Fields{detail: v2.String},
			Authorize: func(_ context.Context, args v2.Values) error {
				if dataset == "denied" || args["number"] != int64(42) {
					return errDenied
				}
				return nil
			},
			Execute: func(context.Context, v2.Values) (v2.Values, error) {
				if dataset == "down" {
					return nil, capability.ErrUnavailable
				}
				return v2.Values{detail: value}, nil
			}},
	}
	gateway := model.Func(func(_ context.Context, req model.Request) (string, error) {
		if dataset == "model-down" {
			return "", model.ErrUnavailable
		}
		if req.Input != "{}" && req.Input != `{"status":"paid"}` {
			return "", errors.New("unexpected projection")
		}
		return "Welcome!", nil
	})
	cfg := v2.Config{
		Timeout: time.Second, AttemptTimeout: 500 * time.Millisecond, MaxReads: 2, Reads: reads, Gateway: gateway,
		Assets: v2.Assets{Version: 1, Locale: "en", Templates: templates,
			Prompts: map[string]v2.Prompt{prompt: {
				Template: template, Fields: allowed, System: "Greet briefly", Tokens: 100,
				Approve: func(text string) bool { return text == "Welcome!" },
			}}},
	}
	if dataset == "limit" {
		cfg.MaxReads = 1
	}
	return cfg, event
}
