package manifest_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/agent/manifest"
)

const sample = "name: cafe\nversion: 1\ngateway: local\nflows:\n  - code: menu\n    version: 2\n"

func TestYAMLAndJSON(t *testing.T) {
	want := agent.Config{Name: "cafe", Version: 1, Gateway: "local", Flows: []agent.FlowRef{{Code: "menu", Version: 2}}}
	for _, input := range []string{sample, `{"gateway":"local","name":"cafe","version":1,"flows":[{"code":"menu","version":2}]}`} {
		got, err := manifest.Parse([]byte(input))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v %v", got, err)
		}
	}
}

func TestRejectInvalid(t *testing.T) {
	for _, raw := range []string{
		"", ": [", "\xff", strings.Repeat("x", 16<<10+1), sample + "---\n" + sample,
		sample + "api_key: private\n", sample + "name: reset\n", sample + "    raw: secret\n",
		strings.Replace(sample, "gateway: local", "name: other", 1),
		strings.Replace(sample, "gateway: local", "gateway: null", 1),
		strings.Replace(sample, "gateway: local", "gateway: http://example.invalid", 1),
		strings.Replace(sample, "local", "!!str local", 1),
		strings.Replace(sample, "cafe", "&name cafe", 1),
		strings.Replace(sample, "local", "*name", 1),
		strings.Replace(sample, "version: 1", "version: true", 1),
		strings.Replace(sample, "version: 1", "version: 0x1", 1),
		strings.Replace(sample, "version: 1", "version: 00", 1),
		strings.Replace(sample, "version: 2", "version: '2'", 1),
		strings.Replace(sample, "version: 2", "version: 2147483648", 1),
		strings.Replace(sample, "version: 2", "version: -1", 1),
		strings.Replace(sample, "code: menu", "code: [menu]", 1),
		"name: cafe\nversion: 1\ngateway: test\nflows: []",
		sample + strings.Repeat("  - code: menu\n    version: 2\n", agent.MaxFlows),
	} {
		if got, err := manifest.Parse([]byte(raw)); err != agent.ErrConfig || got.Name != "" {
			t.Errorf("accepted %q: %+v %v", raw, got, err)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(sample))
	f.Add([]byte("---\nname: &loop [*loop]"))
	f.Fuzz(func(t *testing.T, b []byte) {
		cfg, err := manifest.Parse(b)
		if err == nil && (cfg.Version < 1 || len(cfg.Flows) < 1 || len(cfg.Flows) > agent.MaxFlows) {
			t.Fatal(cfg)
		}
	})
}
