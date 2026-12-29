// Package manifest decodes a bounded YAML or JSON agent configuration.
// Apps assembling agent.Config in Go do not import a YAML parser.
package manifest

import (
	"bytes"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/bemulima/codechuman-ai/agent"
	"github.com/bemulima/codechuman-ai/flow"
	"go.yaml.in/yaml/v3"
)

// Parse accepts a single document with explicit names and positive versions.
// Registered programs, handlers and the gateway are resolved by agent.New.
func Parse(data []byte) (agent.Config, error) {
	if len(data) == 0 || len(data) > 16<<10 || !utf8.Valid(data) {
		return agent.Config{}, agent.ErrConfig
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(new(yaml.Node)) != io.EOF {
		return agent.Config{}, agent.ErrConfig
	}
	root := fields(doc.Content[0], 4)
	cfg := agent.Config{Name: name(root["name"]), Version: version(root["version"]), Gateway: name(root["gateway"])}
	flows := root["flows"]
	if cfg.Name == "" || cfg.Version == 0 || cfg.Gateway == "" || !plain(flows, yaml.SequenceNode, "!!seq") ||
		len(flows.Content) == 0 || len(flows.Content) > agent.MaxFlows {
		return agent.Config{}, agent.ErrConfig
	}
	for _, node := range flows.Content {
		item := fields(node, 2)
		ref := agent.FlowRef{Code: name(item["code"]), Version: version(item["version"])}
		if ref.Code == "" || ref.Version == 0 {
			return agent.Config{}, agent.ErrConfig
		}
		cfg.Flows = append(cfg.Flows, ref)
	}
	return cfg, nil
}

func plain(n *yaml.Node, kind yaml.Kind, tag string) bool {
	return n != nil && n.Kind == kind && n.Tag == tag && n.Anchor == "" && n.Style&yaml.TaggedStyle == 0
}

// Exact arity and mandatory field lookups reject unknown keys. Never expand
// an alias or merge. Parser diagnostics can include private document values.
func fields(n *yaml.Node, count int) map[string]*yaml.Node {
	if !plain(n, yaml.MappingNode, "!!map") || len(n.Content) != 2*count {
		return nil
	}
	out := make(map[string]*yaml.Node, count)
	for i := 0; i < len(n.Content); i += 2 {
		key := n.Content[i]
		if !plain(key, yaml.ScalarNode, "!!str") || out[key.Value] != nil {
			return nil
		}
		out[key.Value] = n.Content[i+1]
	}
	return out
}

func name(n *yaml.Node) string {
	if !plain(n, yaml.ScalarNode, "!!str") || !flow.ValidIntent(n.Value) {
		return ""
	}
	return n.Value
}

func version(n *yaml.Node) int {
	if !plain(n, yaml.ScalarNode, "!!int") {
		return 0
	}
	v, err := strconv.ParseInt(n.Value, 10, 32)
	if err != nil || v <= 0 || strconv.FormatInt(v, 10) != n.Value {
		return 0
	}
	return int(v)
}
