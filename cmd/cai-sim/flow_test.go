package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v2 "github.com/bemulima/codechuman-ai/flow/v2"
)

func TestScenarioMatrix(t *testing.T) {
	for _, domain := range []string{"parcel", "consultation"} {
		for _, tc := range []struct {
			dataset, outcome, path string
			code, reads, calls     int
		}{
			{"success", "generated", "[0 1 0]", 0, 2, 1},
			{"empty", "local", "[0 0]", 0, 1, 0},
			{"denied", "denied", "[0 1]", 1, 1, 0},
			{"down", "local", "[0 1 0]", 0, 2, 0},
			{"outage", "unavailable", "[]", 1, 1, 0},
			{"limit", "limit", "[0 1]", 1, 1, 0},
			{"model-down", "fallback", "[0 1 0]", 0, 2, 1},
			{"model-limit", "fallback", "[0 1 0]", 0, 2, 0},
			{"invalid-release", "release_rejected", "[]", 2, 0, 0},
		} {
			t.Run(domain+"/"+tc.dataset, func(t *testing.T) {
				var buf, diag bytes.Buffer
				code := run(context.Background(), []string{"-scenario", domain, "-case", tc.dataset, "-json"}, &buf, &diag)
				var o observation
				if err := json.Unmarshal(buf.Bytes(), &o); err != nil {
					t.Fatal(err, diag.String())
				}
				size := int64(len("Greet briefly{}"))
				if domain == "parcel" {
					size = int64(len(`Greet briefly{"status":"paid"}`))
				}
				if code != tc.code || o.Release != 1 || o.Outcome != tc.outcome || fmt.Sprint(o.Branches) != tc.path || o.Reads != tc.reads || o.Calls != int64(tc.calls) || o.Tokens != 100*o.Calls || o.Bytes != size*o.Calls || diag.Len() != 0 {
					t.Fatal(code, buf.String(), diag.String())
				}
				for _, s := range []string{"paid", "Friday", "42", "10:30", "Welcome", "Appointment", "Greet briefly"} {
					if strings.Contains(buf.String(), s) {
						t.Fatal("content leak")
					}
				}
			})
		}
	}
}
func TestScenarioDocument(t *testing.T) {
	file := filepath.Join(t.TempDir(), "private_marker.yaml")
	raw, err := examples.ReadFile("scenarios/parcel.yaml")
	if err != nil {
		t.Fatal(err)
	}
	local := strings.Replace(string(raw), "    prompt: order.welcome", "", 1)
	for _, tc := range []struct {
		doc  string
		args []string
		code int
	}{
		{local, []string{"-scenario", "parcel", "-flow", file}, 0},
		{strings.Replace(local, "order.basic", "private_marker", 1), []string{"-scenario", "parcel", "-flow", file}, 2},
		{strings.Repeat("x", 65537), []string{"-scenario", "parcel", "-flow", file}, 2},
		{local, []string{"-scenario", "parcel", "-profile", "up"}, 2},
		{local, []string{"-case", "private_marker"}, 2},
		{local, []string{"-scenario", "parcel", "-flow="}, 2},
		{local, []string{"-scenario", "parcel", "-json=private_marker"}, 2},
		{local, []string{"-scenario", "consultation", "-flow", file}, 2},
		{local, []string{"-scenario", "parcel", "-flow", file + ".missing"}, 2},
	} {
		if err := os.WriteFile(file, []byte(tc.doc), 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := run(context.Background(), tc.args, &out, &out)
		if code != tc.code || strings.Contains(out.String(), "private_marker") || code == 0 && !strings.Contains(out.String(), "model_calls=0") {
			t.Fatal(code, out.String())
		}
	}
}

// Assert the actual answer independently of the public, content-free report.
func TestFixtureAnswers(t *testing.T) {
	for scenario, answers := range map[string]map[string]string{
		"parcel": {
			"success":     "Welcome!\n\nOrder paid. Delivery Friday",
			"empty":       "Order paid",
			"down":        "Order paid",
			"model-down":  "Order paid. Delivery Friday",
			"model-limit": "Order paid. Delivery Friday",
		},
		"consultation": {
			"success":     "Welcome!\n\nAppointment at 10:30",
			"empty":       "No appointment",
			"down":        "Appointment confirmed",
			"model-down":  "Appointment at 10:30",
			"model-limit": "Appointment at 10:30",
		},
	} {
		raw, err := planBytes(scenario, "")
		if err != nil {
			t.Fatal(err)
		}
		plan, err := v2.Compile(raw)
		if err != nil {
			t.Fatal(err)
		}
		for dataset, want := range answers {
			t.Run(scenario+"/"+dataset, func(t *testing.T) {
				cfg, _ := fixtures(scenario, dataset)
				engine, err := plan.Prepare(cfg)
				if err != nil {
					t.Fatal(err)
				}
				ledger, err := simulationBudget(dataset)
				if err != nil {
					t.Fatal(err)
				}
				got, err := engine.Execute(context.Background(), ledger)
				if err != nil || got.Body != want {
					t.Fatal("unexpected synthetic answer")
				}
			})
		}
	}
}
