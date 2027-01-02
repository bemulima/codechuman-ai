package flowv2_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	v2 "github.com/bemulima/codechuman-ai/flow/v2"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func compile(t *testing.T, s string) v2.Plan {
	t.Helper()
	p, e := v2.Compile([]byte(s))
	if e != nil {
		t.Fatal(e)
	}
	return p
}

func TestIdentity(t *testing.T) {
	raw := fixture(t, "order.yaml")
	a, b := compile(t, raw), compile(t, fixture(t, "order.json"))
	if a.Ref() != b.Ref() || a.Ref().Digest == "" || a.Ref().Version != 1 || a.Ref().Code != "order_status" {
		t.Fatal("identity")
	}
	if compile(t, strings.ReplaceAll(raw, "order.summary", "order.brief")).Ref() == a.Ref() {
		t.Fatal("template change ignored")
	}
}

func TestInvalid(t *testing.T) {
	s := fixture(t, "order.yaml")
	replace := func(a, b string) string { return strings.ReplaceAll(s, a, b) }
	for i, bad := range []string{
		"", strings.Repeat("x", 65537), s + "---\n" + s, s + "identity: private_marker", s + "version: 2",
		replace("flow.v2", "flow.v1"), replace("version: 1", "version: 01"), replace("max_steps: 3", "max_steps: 1"),
		replace("next: show", "next: missing"), replace("next: show", "next: lookup"),
		s + "  extra: {kind: response, template: x}", s + "  show: {kind: response, template: x}",
		replace("kind: read", "kind: exec"), replace("kind: read", "kind: read, url: private_marker"),
		replace("order.summary", "https://private_marker"), replace("lookup:", "lookup: &secret"),
		replace("kind: read", "kind: !!str read"), replace("intent:", "button: x, intent:"),
		replace("entry: lookup", "entry: null"), replace("max_steps: 3", "max_steps: 65"),
		strings.Replace(fixture(t, "order.json"), "{", "{\"entry\":\"show\",", 1),
	} {
		_, e := v2.Compile([]byte(bad))
		if !errors.Is(e, v2.ErrInvalid) || strings.Contains(e.Error(), "private_marker") {
			t.Errorf("case %d: %v", i, e)
		}
	}
}
