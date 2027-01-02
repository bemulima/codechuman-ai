package flowv2

import (
	"cmp"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Type names the exact Go scalar accepted for an application field.
type Type string

const (
	Bool   Type = "bool"
	Int    Type = "int64"
	String Type = "string"
)

func typeOf(v any) Type {
	switch x := v.(type) {
	case bool:
		return Bool
	case int64:
		return Int
	case string:
		if utf8.ValidString(x) {
			return String
		}
	}
	return ""
}

type rule struct {
	test   expression
	target string
}
type expression struct {
	path, op, alias, field string
	value                  any
	children               []expression
}

func parseExpr(raw any, path string, depth int) (expression, error) {
	m, _ := raw.(object)
	if depth > 8 {
		return expression{}, invalid(path, "expression too deep")
	}
	x := expression{path: path}
	for _, op := range []string{"all", "any", "not"} {
		if !exact(m, op) {
			continue
		}
		x.op = op
		children, _ := m[op].([]any)
		if op == "not" {
			children = []any{m[op]}
		}
		if len(children) == 0 || len(children) > 16 {
			return expression{}, invalid(path, "expected 1..16 operands")
		}
		for i, v := range children {
			child, err := parseExpr(v, fmt.Sprintf("%s.%s[%d]", path, op, i), depth+1)
			if err != nil {
				return expression{}, err
			}
			x.children = append(x.children, child)
		}
		return x, nil
	}
	x.alias, x.field, _ = strings.Cut(str(m["field"]), ".")
	if !name.MatchString(x.alias) || !name.MatchString(x.field) {
		return expression{}, invalid(path, "expected variable.field")
	}
	x.op, x.value = str(m["op"]), m["value"]
	if x.op == "exists" && exact(m, "field", "op") {
		return x, nil
	}
	if exact(m, "field", "op", "value") {
		switch x.op {
		case "eq", "ne":
			if typeOf(x.value) != "" {
				return x, nil
			}
		case "lt", "le", "gt", "ge":
			if typeOf(x.value) == Int {
				return x, nil
			}
		}
	}
	return expression{}, invalid(path, "invalid comparison or literal")
}

func (x expression) check(available map[string]Fields) error {
	if len(x.children) > 0 {
		for _, child := range x.children {
			if e := child.check(available); e != nil {
				return e
			}
		}
		return nil
	}
	t, ok := available[x.alias][x.field]
	if !ok {
		return invalid(x.path, "field unknown or not available on every path")
	}
	if x.op != "exists" && typeOf(x.value) != t {
		return invalid(x.path, "field type mismatch")
	}
	return nil
}

// Unknown stays unknown under negation. Only a proven true result matches.
type truth uint8

const (
	unknown truth = iota
	no
	yes
)

func known(b bool) truth {
	if b {
		return yes
	}
	return no
}
func (x expression) eval(vars map[string]Values) truth {
	switch x.op {
	case "not":
		t := x.children[0].eval(vars)
		if t == unknown {
			return unknown
		}
		return known(t == no)
	case "all", "any":
		decisive := known(x.op == "any")
		result := known(x.op == "all")
		for _, child := range x.children {
			t := child.eval(vars)
			if t == decisive {
				return t
			}
			if t == unknown {
				result = unknown
			}
		}
		return result
	}
	a, ok := vars[x.alias][x.field]
	if x.op == "exists" {
		return known(ok)
	}
	if !ok {
		return unknown
	}
	switch x.op {
	case "eq":
		return known(a == x.value)
	case "ne":
		return known(a != x.value)
	}
	order := cmp.Compare(a.(int64), x.value.(int64))
	switch x.op {
	case "lt":
		return known(order < 0)
	case "le":
		return known(order <= 0)
	case "gt":
		return known(order > 0)
	case "ge":
		return known(order >= 0)
	}
	return unknown
}
