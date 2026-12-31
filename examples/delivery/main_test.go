package main

import (
	"context"
	"errors"
	"github.com/bemulima/codechuman-ai/capability"
	"testing"
)

func TestDelivery(t *testing.T) {
	for _, tc := range []struct{ gateway, status, hours string }{{"", "Where is my parcel?", "Opening hours?"}, {"spanish", "¿Dónde está mi paquete?", "¿Horario?"}} {
		t.Run(tc.gateway+"-routes", func(t *testing.T) {
			ctx := context.Background()
			calls := 0
			a, e := build(tc.gateway, func(context.Context, request) error { calls++; return capability.ErrUnavailable }, online)
			if e != nil {
				t.Fatal(e)
			}
			for _, q := range []request{{"bob", "parcel-42"}, {"alice", "other"}, {}} {
				if r, err := a.Ask(ctx, tc.status, q, nil); !errors.Is(err, denied) || r.Body != "" {
					t.Fatal(r, err)
				}
			}
			if calls != 0 {
				t.Fatal("checked private source before authorization")
			}
			own := request{"alice", "parcel-42"}
			for range 2 {
				if _, err := a.Ask(ctx, tc.status, own, nil); !errors.Is(err, capability.ErrUnavailable) {
					t.Fatal(err)
				}
				if r, err := a.Ask(ctx, tc.hours, request{}, nil); err != nil || r.Body != "09:00-18:00" {
					t.Fatal(r, err)
				}
			}
			if calls != 1 {
				t.Fatal(calls)
			}
			b, err := build(tc.gateway, online, func(context.Context, request) error { return capability.ErrUnavailable })
			if err != nil {
				t.Fatal(err)
			}
			if _, err = b.Ask(ctx, tc.hours, request{}, nil); !errors.Is(err, capability.ErrUnavailable) {
				t.Fatal(err)
			}
			if r, err := b.Ask(ctx, tc.status, own, nil); err != nil || r.Body != "Ready for pickup" {
				t.Fatal(r, err)
			}
		})
	}
	if _, err := build("unknown", online, online); err == nil {
		t.Fatal("unknown gateway")
	}
}
