package flowv2

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bemulima/codechuman-ai/budget"
	"github.com/bemulima/codechuman-ai/model"
)

// Assets is one trusted, versioned language bundle. Pin it with the plan.
type Assets struct {
	Version   int64
	Locale    string
	Templates map[string]Template
	Prompts   map[string]Prompt
}

// Template is plain text with {argument} slots. No expressions or recursion.
type Template struct {
	Text   string
	Inputs Inputs
}

// Prompt can add an optional introduction only to its designated template.
// Approve must check the proposed wording against application policy.
// Tokens is the host estimate for request framing, input and expected output.
type Prompt struct {
	Template, System string
	Fields           []string
	Tokens           int64
	Approve          func(string) bool
}

type part struct{ text, key string }
type response struct {
	parts  []part
	prompt *Prompt
}

func validText(text string) bool {
	return len(text) <= 16<<10 && utf8.ValidString(text) && strings.TrimSpace(text) != ""
}

func prepareResponse(s step, t Template, a Assets) (response, error) {
	var r response
	if !validText(t.Text) {
		return r, invalid(s.path, "invalid template")
	}
	for rest := t.Text; rest != ""; {
		prefix, tail, found := strings.Cut(rest, "{")
		if strings.Contains(prefix, "}") {
			return r, invalid(s.path, "unmatched brace")
		}
		r.parts = append(r.parts, part{text: prefix})
		if !found {
			break
		}
		key, remaining, closed := strings.Cut(tail, "}")
		if _, ok := t.Inputs[key]; !ok || !closed || !name.MatchString(key) {
			return r, invalid(s.path, "invalid placeholder")
		}
		r.parts = append(r.parts, part{key: key})
		rest = remaining
	}
	if s.prompt != "" {
		p, ok := a.Prompts[s.prompt]
		if !ok || p.Template != s.template || !validText(p.System) || p.Tokens < 1 || p.Approve == nil {
			return r, invalid(s.path, "invalid prompt")
		}
		seen := map[string]bool{}
		for _, k := range p.Fields {
			if _, ok := t.Inputs[k]; !ok || seen[k] {
				return r, invalid(s.path, "invalid prompt projection")
			}
			seen[k] = true
		}
		p.Fields = slices.Clone(p.Fields)
		r.prompt = &p
	}
	return r, nil
}

func (r response) render(args Values) (string, error) {
	var b strings.Builder
	for _, p := range r.parts {
		text := p.text
		if p.key != "" {
			value, ok := args[p.key]
			if !ok {
				return "", ErrMissing
			}
			text = fmt.Sprint(value)
		}
		if b.Len()+len(text) > 16<<10 {
			return "", invalid("response", "size limit")
		}
		b.WriteString(text)
	}
	if !validText(b.String()) {
		return "", invalid("response", "empty body")
	}
	return b.String(), nil
}

// Keep caller identity and application-specific values out of the gateway.
// Deadline, cancellation and Err are still inherited from the attempt.
type providerContext struct{ context.Context }

func (providerContext) Value(any) any { return nil }

// Render facts before reserving a model call. No provider failure can
// discard a valid local response or cause a second delivery.
func (e *Engine) respond(ctx context.Context, r response, args Values, ledger budget.Attempt, out *Result) (string, error) {
	local, err := r.render(args)
	if err != nil {
		return "", err
	}
	out.Outcome = "local"
	p := r.prompt
	if p == nil {
		return local, nil
	}
	out.Outcome = "fallback"
	if e.gateway == nil {
		return local, nil
	}
	input := Values{}
	for _, k := range p.Fields {
		v, ok := args[k]
		if !ok {
			return local, nil
		}
		if text, ok := v.(string); ok && len(text) > 16<<10 {
			return local, nil
		}
		input[k] = v
	}
	raw, err := json.Marshal(input)
	req := model.Request{System: p.System, Input: string(raw)}
	if err != nil || !req.Valid() {
		return local, nil
	}
	var intro string
	err = e.policy.Attempt(ctx, func(call context.Context) error {
		ticket, err := ledger.Reserve(int64(len(req.System)+len(req.Input)), p.Tokens)
		if err != nil {
			return err
		}
		out.ModelCalls++
		intro, err = e.gateway.Generate(providerContext{call}, req)
		if settle := ledger.Report(ticket, nil); settle != nil {
			return settle
		}
		return err
	})
	if err != nil || !validText(intro) || len(intro)+2+len(local) > 16<<10 || !p.Approve(intro) {
		return local, nil
	}
	out.Outcome = "generated"
	return intro + "\n\n" + local, nil
}
