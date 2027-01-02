package flowv2

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/bemulima/codechuman-ai/flow"
)

// State belongs to the release, independent of the document version.
type State string

const (
	Draft     State = "draft"
	Published State = "published"
	Disabled  State = "disabled"
	Archived  State = "archived"
	MaxRoutes       = 64
)

var (
	ErrNoRoute  = errors.New("no applicable flow")
	ErrDisabled = errors.New("flow explicitly disabled")
	ErrConflict = errors.New("catalog publication conflict")
	ErrHistory  = errors.New("pinned flow unavailable")
)

// Binding is supplied by the host, never by a model. Revision identifies
// trusted implementations (including callbacks and gateway) outside the plan.
type Binding struct {
	Document []byte
	Config   Config
	Revision string
}

// Route contains public metadata only.
type Route struct {
	Ref             Ref
	Kind, Key       string
	State           State
	Priority        int64
	Standalone      bool
	BindingRevision string
	AssetVersion    int64
	Locale          string
}

type Release struct {
	Number int64
	Digest string
}

// Snapshot is immutable. Copies share the same private data.
type Snapshot struct{ data *catalogData }
type catalogData struct {
	release Release
	routes  []Route
	engines map[string]*Engine
}

func (s Snapshot) Release() Release {
	if s.data == nil {
		return Release{}
	}
	return s.data.release
}

// List includes drafts and archived slots, in descending priority order.
func (s Snapshot) List() []Route {
	if s.data == nil {
		return nil
	}
	return slices.Clone(s.data.routes)
}

// BuildCatalog compiles an entire manifest without calling application code.
// Unreferenced bindings cannot be selected. A bad entry rejects the whole set.
func BuildCatalog(raw []byte, bindings map[string]Binding) (Snapshot, error) {
	doc, err := document(raw)
	if err != nil {
		return Snapshot{}, err
	}
	number, _ := doc["release"].(int64)
	rows, ok := doc["routes"].([]any)
	if !exact(doc, "format", "release", "routes") || doc["format"] != "catalog.v2" || number < 1 || !ok || len(rows) > MaxRoutes {
		return Snapshot{}, invalid("catalog", "expected catalog.v2, positive release and up to 64 routes")
	}
	d := &catalogData{engines: map[string]*Engine{}}
	for i, item := range rows {
		path := fmt.Sprintf("routes[%d]", i)
		row, _ := item.(object)
		code := str(row["code"])
		binding, found := bindings[code]
		if !found || !name.MatchString(code) || !flow.ValidIntent(binding.Revision) || d.engines[code] != nil {
			return Snapshot{}, invalid(path, "unknown binding, invalid revision or duplicate code")
		}
		route, engine, err := prepareRoute(row, binding)
		if err != nil {
			return Snapshot{}, fmt.Errorf("%s: %w", path, err)
		}
		for _, other := range d.routes {
			if route.State != Draft && other.State != Draft && route.Kind == other.Kind && route.Key == other.Key && route.Priority == other.Priority {
				return Snapshot{}, invalid(path, "overlapping trigger and priority")
			}
		}
		d.routes = append(d.routes, route)
		d.engines[code] = engine
	}
	sort.Slice(d.routes, func(i, j int) bool {
		a, b := d.routes[i], d.routes[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		return a.Ref.Code < b.Ref.Code
	})
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if encoder.Encode(number) != nil || encoder.Encode(d.routes) != nil {
		return Snapshot{}, invalid("catalog", "identity")
	}
	for _, route := range d.routes {
		if err := encodeBindings(encoder, d.engines[route.Ref.Code]); err != nil {
			return Snapshot{}, invalid("catalog", "invalid binding identity")
		}
	}
	d.release = Release{number, fmt.Sprintf("%x", hash.Sum(nil))}
	return Snapshot{d}, nil
}

func prepareRoute(row object, b Binding) (Route, *Engine, error) {
	priority, ok := row["priority"].(int64)
	standalone, flag := row["standalone"].(bool)
	state := State(str(row["state"]))
	if !exact(row, "code", "version", "priority", "standalone", "state") || !ok || !flag || priority < 0 || priority > 1000000 ||
		(state != Published && state != Disabled && state != Draft && state != Archived) {
		return Route{}, nil, invalid("route", "invalid fields, state or priority")
	}
	p, err := Compile(b.Document)
	if err != nil {
		return Route{}, nil, err
	}
	if p.ref.Code != row["code"] || p.ref.Version != row["version"] {
		return Route{}, nil, invalid("route", "document mismatch")
	}
	e, err := p.Prepare(b.Config)
	if err != nil {
		return Route{}, nil, err
	}
	if !validText(e.locale) || strings.TrimSpace(e.locale) != e.locale {
		return Route{}, nil, invalid("route", "invalid locale")
	}
	return Route{Ref: p.ref, Kind: p.triggerKind, Key: p.trigger, Priority: priority, Standalone: standalone,
		State: state, BindingRevision: b.Revision, AssetVersion: e.version, Locale: e.locale}, e, nil
}

// Include effective data bindings as well as the host's immutable code
// revision. Never expose template text or instructions in the listing.
func encodeBindings(enc *json.Encoder, e *Engine) error {
	if err := enc.Encode([]int64{int64(e.limit), int64(e.timeout), int64(e.policy.AttemptTimeout)}); err != nil {
		return err
	}
	if err := enc.Encode(e.bound.schemas); err != nil {
		return err
	}
	for _, id := range e.bound.plan.order {
		r, ok := e.responses[id]
		if !ok {
			continue
		}
		var text strings.Builder
		for _, part := range r.parts {
			if part.key != "" {
				text.WriteString("{" + part.key + "}")
			} else {
				text.WriteString(part.text)
			}
		}
		if err := enc.Encode([]string{id, text.String()}); err != nil {
			return err
		}
		if p := r.prompt; p != nil {
			if err := enc.Encode([]any{p.System, p.Fields, p.Tokens, e.gateway != nil}); err != nil {
				return err
			}
		}
	}
	return nil
}

// Catalog is a single process's current snapshot. Do not copy after use.
// The host persists releases and coordinates publication across processes.
type Catalog struct{ current atomic.Pointer[catalogData] }

func (c *Catalog) Current() Snapshot { return Snapshot{c.current.Load()} }

// Publish swaps one complete release if expected is still current.
// Initial publication expects Release{}. Restore archived routes disabled.
func (c *Catalog) Publish(expected Release, next Snapshot) error {
	old := c.Current()
	if old.Release() != expected || next.Release().Number <= expected.Number {
		return ErrConflict
	}
	if old.data != nil && !old.compatible(next) {
		return ErrConflict
	}
	if !c.current.CompareAndSwap(old.data, next.data) {
		return ErrConflict
	}
	return nil
}

// Keep explicit stop rules across releases. A change to priority or
// applicability while disabling a winner must not expose another handler.
func (s Snapshot) compatible(next Snapshot) bool {
	byCode := make(map[string]Route, len(next.data.routes))
	for _, r := range next.data.routes {
		byCode[r.Ref.Code] = r
	}
	for _, before := range s.data.routes {
		if before.State == Draft {
			continue
		}
		after, ok := byCode[before.Ref.Code]
		if !ok || after.State == Draft || before.Kind != after.Kind || before.Key != after.Key {
			return false
		}
		if before.Ref.Version == after.Ref.Version && before.Ref != after.Ref {
			return false
		}
		if after.State == Published {
			if before.State == Archived {
				return false
			}
			continue
		}
		for _, mixed := range []bool{false, true} {
			event := Event{Kind: before.Kind, Key: before.Key, Mixed: mixed}
			if winner, matched := s.match(event); matched && winner.Ref.Code == before.Ref.Code {
				replacement, found := next.match(event)
				if !found || replacement.State == Published {
					return false
				}
			}
		}
	}
	return true
}
