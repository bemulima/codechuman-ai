package flowv2_test

import (
	"fmt"
	"strings"
	"testing"

	v2 "github.com/bemulima/codechuman-ai/flow/v2"
)

func schema() map[string]v2.Fields {
	return map[string]v2.Fields{"order.status": {"items": v2.Int, "ready": v2.Bool, "label": v2.String}}
}

func TestDecisions(t *testing.T) {
	raw := fixture(t, "branch.yaml")
	reg := schema()
	b, e := compile(t, raw).Bind(reg)
	if e != nil {
		t.Fatal(e)
	}
	reg["order.status"]["items"] = v2.String
	for i := 0; i < 60; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			v := v2.Values{"items": int64(10), "ready": true}
			want, branch := "bulk", 1
			switch i % 6 {
			case 1:
				v["items"] = int64(9)
				want, branch = "show", 2
			case 2:
				v["items"] = int64(0)
				want, branch = "show", 2
			case 3:
				delete(v, "items")
				want, branch = "pending", 0
			case 4:
				v["ready"] = false
				want, branch = "show", 2
			case 5:
				v["items"] = int64(11)
			}
			r := b.Start()
			if r.Current().Action != "order.status" {
				t.Fatal("read")
			}
			if _, err := r.Decide(); err == nil {
				t.Fatal("early decision")
			}
			for _, bad := range []v2.Values{{"items": 1}, {"items": "10"}, {"ready": nil}, {"unknown": true}, {"label": []string{}}} {
				if _, err := r.Supply(bad); err == nil {
					t.Fatal("invalid field")
				}
			}
			if _, err := r.Supply(v); err != nil {
				t.Fatal(err)
			}
			v["items"] = int64(-1)
			moved, err := r.Decide()
			if err != nil || moved.From != "choose" || moved.To != want || moved.Branch != branch || r.Current().Template != "order."+map[string]string{"bulk": "bulk", "show": "summary", "pending": "pending"}[want] {
				t.Fatal(moved, err)
			}
			if _, e := r.Decide(); e == nil {
				t.Fatal("terminal")
			}
		})
	}
}

const simple = `format: flow.v2
code: sample
version: 1
trigger: {intent: order.status}
entry: load
max_steps: 6
steps:
  load: {kind: read, action: order.status, save_as: order, next: check}
  check:
    kind: condition
    branches:
      - if: CONDITION
        then: matched
    else: other
  matched: {kind: response, template: order.good}
  other: {kind: response, template: order.other}
`

func TestOperators(t *testing.T) {
	for _, c := range []struct {
		expr string
		want bool
	}{
		{"{field: order.items, op: gt, value: 9}", true},
		{"{field: order.items, op: gt, value: 10}", false},
		{"{field: order.items, op: le, value: 10}", true},
		{"{field: order.items, op: lt, value: 10}", false},
		{"{field: order.label, op: ne, value: test}", true},
		{"{field: order.label, op: exists}", true},
		{"{not: {field: order.ready, op: eq, value: true}}", false},
		{"{not: {field: order.ready, op: exists}}", true},
		{"{any: [{field: order.ready, op: eq, value: true}, {field: order.label, op: eq, value: ''}]}", true},
	} {
		b, e := compile(t, strings.Replace(simple, "CONDITION", c.expr, 1)).Bind(schema())
		if e != nil {
			t.Fatal(e)
		}
		r := b.Start()
		if _, err := r.Supply(v2.Values{"items": int64(10), "label": ""}); err != nil {
			t.Fatal(err)
		}
		tr, e := r.Decide()
		if e != nil || (tr.To == "matched") != c.want {
			t.Fatal(c.expr, tr, e)
		}
	}
}

func TestInvalidConditions(t *testing.T) {
	for _, expr := range []string{"{field: order.items, op: eq, value: '10'}", "{field: order.items, op: gt, value: true}", "{field: order.unknown, op: exists}", "{field: caller.role, op: exists}", "{field: order.items, op: eval, value: 10}", "{all: []}", "{not: null}", "{any: abc}", "{field: order.items, op: exists, value: 1}", "order.items == 1"} {
		p, e := v2.Compile([]byte(strings.Replace(simple, "CONDITION", expr, 1)))
		if e == nil {
			_, e = p.Bind(schema())
		}
		if e == nil {
			t.Fatal(expr)
		}
	}
}

func TestJoin(t *testing.T) {
	doc := strings.Replace(simple, "CONDITION", "{field: order.items, op: exists}", 1)
	doc = strings.Replace(doc, "then: matched", "then: extra", 1)
	doc = strings.Replace(doc, "else: other", `else: join
  extra: {kind: read, action: order.status, save_as: details, next: join}
  join:
    kind: condition
    branches:
      - if: {field: details.ready, op: exists}
        then: matched
    else: other`, 1)
	if _, e := compile(t, doc).Bind(schema()); e == nil {
		t.Fatal("branch variable escaped")
	}
	if _, e := compile(t, strings.Replace(doc, "details.ready", "order.ready", 1)).Bind(schema()); e != nil {
		t.Fatal(e)
	}
}

func FuzzCompile(f *testing.F) {
	f.Add([]byte(strings.Replace(simple, "CONDITION", "{field: order.ready, op: exists}", 1)))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, e := v2.Compile(data)
		if e != nil {
			return
		}
		b, e := p.Bind(schema())
		if e != nil {
			return
		}
		r := b.Start()
		for range 64 {
			switch r.Current().Kind {
			case "response":
				return
			case "read":
				_, e = r.Supply(v2.Values{})
			case "condition":
				_, e = r.Decide()
			default:
				t.Fatal("unknown step")
			}
			if e != nil {
				t.Fatal(e)
			}
		}
		t.Fatal("limit")
	})
}
