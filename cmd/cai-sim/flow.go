package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/bemulima/codechuman-ai/budget"
	"github.com/bemulima/codechuman-ai/capability"
	v2 "github.com/bemulima/codechuman-ai/flow/v2"
)

//go:embed scenarios/*.yaml
var examples embed.FS

var cases = []string{"success", "empty", "denied", "down", "outage", "limit", "model-down", "model-limit", "invalid-release"}
var errDenied = errors.New("access denied")

// Only fixed labels and numeric observations leave the simulator.
// Plan IDs, application fields, reply text and provider errors stay private.
type observation struct {
	Scenario string `json:"scenario"`
	Case     string `json:"case"`
	Outcome  string `json:"outcome"`
	Release  int64  `json:"release"`
	Branches []int  `json:"branches"`
	Reads    int    `json:"reads"`
	Calls    int64  `json:"model_calls"`
	Bytes    int64  `json:"input_bytes"`
	Tokens   int64  `json:"reserved_tokens"`
}

func planBytes(scenario, path string) ([]byte, error) {
	if path == "" {
		return examples.ReadFile("scenarios/" + scenario + ".yaml")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, (64<<10)+1))
}

func runScenario(ctx context.Context, scenario, path, dataset string, asJSON bool, out, diag io.Writer) int {
	data, err := planBytes(scenario, path)
	if err != nil {
		fmt.Fprintln(diag, "cannot read flow document")
		return 2
	}
	report, code := observe(ctx, scenario, dataset, data)
	if asJSON {
		err = json.NewEncoder(out).Encode(report)
	} else {
		_, err = fmt.Fprintf(out, "%s %s: %s release=%d branches=%v reads=%d model_calls=%d input_bytes=%d reserved_tokens=%d\n",
			report.Scenario, report.Case, report.Outcome, report.Release, report.Branches, report.Reads, report.Calls, report.Bytes, report.Tokens)
	}
	if err != nil {
		return 1
	}
	return code
}

func observe(ctx context.Context, scenario, dataset string, data []byte) (observation, int) {
	o := observation{Scenario: scenario, Case: dataset, Outcome: "invalid_flow", Branches: []int{}}
	p, err := v2.Compile(data)
	if err != nil || p.Ref().Code != scenario {
		return o, 2
	}
	cfg, event := fixtures(scenario, dataset)
	bindings := map[string]v2.Binding{scenario: {Document: data, Config: cfg, Revision: "sim.v1"}}
	manifest := fmt.Sprintf("format: catalog.v2\nrelease: 1\nroutes:\n  - {code: %s, version: %d, priority: 1, standalone: false, state: published}\n", scenario, p.Ref().Version)
	s, err := v2.BuildCatalog([]byte(manifest), bindings)
	if err != nil {
		return o, 2
	}
	var catalog v2.Catalog
	if catalog.Publish(v2.Release{}, s) != nil {
		return o, 2
	}
	o.Release = s.Release().Number
	selected, err := catalog.Current().Select(event)
	if err != nil {
		return o, 2
	}
	if dataset == "invalid-release" {
		// Exercise a real rejected publication before any handler can run.
		if !errors.Is(catalog.Publish(s.Release(), s), v2.ErrConflict) || catalog.Current().Release() != s.Release() {
			o.Outcome = "catalog_error"
			return o, 1
		}
		o.Outcome = "release_rejected"
		return o, 2
	}
	ledger, err := simulationBudget(dataset)
	if err != nil {
		o.Outcome = "budget_error"
		return o, 1
	}
	result, err := selected.Execute(ctx, ledger)
	usage := ledger.Snapshot()
	o.Reads, o.Calls, o.Bytes, o.Tokens = result.Reads, usage.Calls, usage.Bytes, usage.Reserved
	for _, edge := range result.Transitions {
		o.Branches = append(o.Branches, edge.Branch)
	}
	switch {
	case err == nil:
		o.Outcome = result.Outcome
		return o, 0
	case errors.Is(err, errDenied):
		o.Outcome = "denied"
	case errors.Is(err, capability.ErrUnavailable):
		o.Outcome = "unavailable"
	case errors.Is(err, budget.ErrLimit):
		o.Outcome = "limit"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		o.Outcome = "canceled"
	default:
		o.Outcome = "execution_error"
	}
	return o, 1
}

func simulationBudget(dataset string) (budget.Attempt, error) {
	tokens := int64(100)
	if dataset == "model-limit" {
		tokens = 99
	}
	return budget.New(budget.Limits{Calls: 1, Bytes: 4096, Tokens: tokens})
}
