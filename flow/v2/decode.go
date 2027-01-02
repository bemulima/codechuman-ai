package flowv2

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

type object = map[string]any

// Decode both syntaxes into the same restricted set of values. Never expose
// parser diagnostics, user-defined keys or scalar contents in errors.
func document(raw []byte) (object, error) {
	b := bytes.TrimSpace(raw)
	if len(raw) > 64<<10 || len(b) == 0 || !utf8.Valid(raw) {
		return nil, invalid("document", "size or encoding")
	}
	if b[0] == '{' {
		return jsonDocument(raw)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(new(yaml.Node)) != io.EOF {
		return nil, invalid("document", "expected one document")
	}
	v, err := decode(doc.Content[0], 0)
	if err != nil {
		return nil, err
	}
	obj, ok := v.(object)
	if !ok {
		return nil, invalid("document", "expected mapping")
	}
	return obj, nil
}

func decode(n *yaml.Node, depth int) (any, error) {
	fail := func(reason string) (any, error) { return nil, invalid(fmt.Sprintf("line %d", n.Line), reason) }
	if depth > 32 || n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 {
		return fail("depth, anchor or tag")
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := object{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Anchor != "" || k.Style&yaml.TaggedStyle != 0 {
				return fail("invalid key")
			}
			if _, ok := m[k.Value]; ok {
				return fail("duplicate key")
			}
			val, e := decode(n.Content[i+1], depth+1)
			if e != nil {
				return nil, e
			}
			m[k.Value] = val
		}
		return m, nil
	case yaml.SequenceNode:
		list := make([]any, len(n.Content))
		for i, x := range n.Content {
			val, e := decode(x, depth+1)
			if e != nil {
				return nil, e
			}
			list[i] = val
		}
		return list, nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str":
			return n.Value, nil
		case "!!bool":
			if n.Value == "true" || n.Value == "false" {
				return n.Value == "true", nil
			}
		case "!!int":
			i, err := strconv.ParseInt(n.Value, 10, 64)
			if err == nil && strconv.FormatInt(i, 10) == n.Value {
				return i, nil
			}
		}
	}
	return fail("expected string, boolean or decimal int64")
}

func exact(o object, keys ...string) bool {
	if len(o) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := o[k]; !ok {
			return false
		}
	}
	return true
}

func str(v any) string { s, _ := v.(string); return s }
