package flowv2_test

import (
	"encoding/json"
	"strings"
	"testing"

	v2 "github.com/bemulima/codechuman-ai/flow/v2"
	"go.yaml.in/yaml/v3"
)

func TestUnicodeIdentity(t *testing.T) {
	raw := strings.Replace(simple, "CONDITION", "{field: order.label, op: eq, value: '📦'}", 1)
	var d map[string]any
	if err := yaml.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	escaped := strings.Replace(string(b), "📦", `\ud83d\udce6`, 1)
	for _, bad := range []string{"\\ud83d", "\\udce6", "\\udce6\\ud83d"} {
		if _, e := v2.Compile([]byte(strings.Replace(string(b), "📦", bad, 1))); e == nil {
			t.Fatal("unpaired surrogate")
		}
	}
	if compile(t, raw).Ref() != compile(t, escaped).Ref() {
		t.Fatal("different identity")
	}
}

func TestThreshold(t *testing.T) {
	raw := fixture(t, "branch.yaml")
	for _, tc := range []struct{ threshold, want string }{{"10", "bulk"}, {"11", "show"}} {
		p := compile(t, strings.Replace(raw, "value: 10", "value: "+tc.threshold, 1))
		kind, key := p.Trigger()
		if kind != "button" || key != "order.details" {
			t.Fatal("trigger")
		}
		b, err := p.Bind(schema())
		if err != nil {
			t.Fatal(err)
		}
		r := b.Start()
		if _, err = r.Supply(v2.Values{"items": int64(10), "ready": true}); err != nil {
			t.Fatal(err)
		}
		tr, err := r.Decide()
		if err != nil || tr.To != tc.want {
			t.Fatal(tr, err)
		}
	}
}

func TestBindingFailures(t *testing.T) {
	p := compile(t, fixture(t, "order.yaml"))
	for _, reg := range []map[string]v2.Fields{nil, {"order.status": {"foo.bar": v2.Bool}}, {"order.status": {"foo": "exec"}}} {
		if _, err := p.Bind(reg); err == nil {
			t.Fatal("bad registry")
		}
	}
	if _, err := (v2.Plan{}).Bind(schema()); err == nil {
		t.Fatal("zero plan")
	}
}
