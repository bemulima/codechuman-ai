// Command cai-sim runs local failure scenarios through the SDK. It has no
// external dependencies, credentials or side effects outside this process.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"text/tabwriter"
)

type settings struct {
	Profile   string `json:"profile"`
	Catalogue string `json:"catalogue"`
	Loyalty   string `json:"loyalty"`
	Ack       string `json:"ack"`
}

type report struct {
	Settings settings       `json:"settings"`
	Reads    []readResult   `json:"reads"`
	Delivery deliveryResult `json:"delivery"`
}

func (r report) print(w io.Writer) error {
	cfg := r.Settings
	if _, err := fmt.Fprintf(w, "profile=%s catalogue=%s loyalty=%s ack=%s\n\n", cfg.Profile, cfg.Catalogue, cfg.Loyalty, cfg.Ack); err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "Read\tOutcome\tProfile\tCatalogue\tLoyalty\tHandler")
	for _, row := range r.Reads {
		fmt.Fprintf(table, "%s\t%s\t%d\t%d\t%d\t%d\n", row.Intent, row.Outcome, row.Profile, row.Catalogue, row.Loyalty, row.Handler)
	}
	if err := table.Flush(); err != nil {
		return err
	}
	d := r.Delivery
	_, err := fmt.Fprintf(w, "\nOrder status: %s, replay: %s\nModel calls: %d, reply submissions: %d, receipt checks: %d\n", d.First, d.Replay, d.ModelCalls, d.Submissions, d.Lookups)
	return err
}

func run(ctx context.Context, args []string, out, diagnostics io.Writer) int {
	var cfg settings
	flags := flag.NewFlagSet("cai-sim", flag.ContinueOnError)
	// Flag parsing errors can echo paths or arbitrary values. Only print
	// the static help and sanitized diagnostics.
	flags.SetOutput(io.Discard)
	flags.Usage = func() {
		flags.SetOutput(diagnostics)
		flags.PrintDefaults()
		flags.SetOutput(io.Discard)
	}
	const modes = "up, down, slow, flaky, denied"
	flags.StringVar(&cfg.Profile, "profile", "down", "required by progress: "+modes)
	flags.StringVar(&cfg.Catalogue, "catalogue", "up", "required by course search: "+modes)
	flags.StringVar(&cfg.Loyalty, "loyalty", "down", "optional for menu: "+modes)
	flags.StringVar(&cfg.Ack, "ack", "both", "lost acknowledgements: none, model, reply, both, late, unknown")
	jsonOutput := flags.Bool("json", false, "emit the report as JSON")
	scenario := flags.String("scenario", "", "Flow v2 fixture: parcel or consultation")
	document := flags.String("flow", "", "optional local YAML or JSON plan for the selected fixture")
	dataset := flags.String("case", "success", "success, empty, denied, down, outage, limit, model-down, model-limit, invalid-release")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(diagnostics, "invalid arguments, see -help")
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(diagnostics, "unexpected positional argument")
		return 2
	}
	var legacy, modern, explicitFile bool
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "flow":
			explicitFile = true
			modern = true
		case "scenario", "case":
			modern = true
		case "json":
		default:
			legacy = true
		}
	})
	if modern {
		if legacy || (explicitFile && *document == "") || (*scenario != "parcel" && *scenario != "consultation") || !slices.Contains(cases, *dataset) {
			fmt.Fprintln(diagnostics, "select one Flow v2 scenario and a supported case, see -help")
			return 2
		}
		return runScenario(ctx, *scenario, *document, *dataset, *jsonOutput, out, diagnostics)
	}
	for _, v := range []string{cfg.Profile, cfg.Catalogue, cfg.Loyalty} {
		if !slices.Contains([]string{"up", "down", "slow", "flaky", "denied"}, v) {
			fmt.Fprintln(diagnostics, "expected a source mode of", modes)
			return 2
		}
	}
	if !slices.Contains([]string{"none", "model", "reply", "both", "late", "unknown"}, cfg.Ack) {
		fmt.Fprintln(diagnostics, "invalid -ack mode, see -help")
		return 2
	}
	result, err := simulate(ctx, cfg)
	if err == nil {
		if *jsonOutput {
			err = json.NewEncoder(out).Encode(result)
		} else {
			err = result.print(out)
		}
	}
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
