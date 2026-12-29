// Package agent assembles a read-only agent from trusted registrations.
// A model may suggest an intent. Only the host supplies the typed input.
package agent

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/bemulima/codechuman-ai/capability"
	"github.com/bemulima/codechuman-ai/flow"
	"github.com/bemulima/codechuman-ai/model"
)

var (
	ErrConfig  = errors.New("invalid agent configuration")
	ErrNoRoute = errors.New("no allowed read selected")
)

const MaxFlows = 64

type FlowRef struct {
	Code    string
	Version int
}

type Config struct {
	Name    string
	Version int
	Gateway string
	Flows   []FlowRef
}

// Components is the trust boundary. Pass only registrations that this
// configuration is allowed to reference. Keep versioned programs immutable.
type Components[Q any] struct {
	Gateways map[string]model.Gateway
	Programs []flow.Program
	Reads    *capability.Registry[Q]
}

type Agent[Q any] struct {
	name         string
	version      int
	gateway      model.Gateway
	gatewayName  string
	instructions string
	programs     map[string]flow.Program
	reads        *capability.Registry[Q]
}

func (a *Agent[Q]) Name() string { return a.name }
func (a *Agent[Q]) Version() int { return a.version }

// New snapshots the selected gateway and programs. There is no "latest"
// lookup. A route must identify exactly one compiled version and operation.
func New[Q any](cfg Config, components Components[Q]) (*Agent[Q], error) {
	gateway := components.Gateways[cfg.Gateway]
	if !flow.ValidIntent(cfg.Name) || cfg.Version < 1 || cfg.Version > 2147483647 {
		return nil, fmt.Errorf("%w: agent name or version", ErrConfig)
	}
	if !flow.ValidIntent(cfg.Gateway) || nilGateway(gateway) {
		return nil, fmt.Errorf("%w: missing or invalid gateway", ErrConfig)
	}
	if len(cfg.Flows) == 0 || len(cfg.Flows) > MaxFlows {
		return nil, fmt.Errorf("%w: flow count", ErrConfig)
	}
	index := make(map[FlowRef]flow.Program, len(components.Programs))
	for _, p := range components.Programs {
		key := FlowRef{Code: p.Ref().Code, Version: p.Ref().Version}
		if _, exists := index[key]; exists || p.Intent() == "" {
			return nil, fmt.Errorf("%w: empty program or duplicate version", ErrConfig)
		}
		index[key] = p
	}
	a := &Agent[Q]{
		name: cfg.Name, version: cfg.Version, gateway: gateway, gatewayName: cfg.Gateway,
		programs: make(map[string]flow.Program), reads: components.Reads,
	}
	intents := make([]string, 0, len(cfg.Flows))
	for i, ref := range cfg.Flows {
		p, ok := index[ref]
		if !ok || !a.reads.Has(p.Intent()) {
			return nil, fmt.Errorf("%w: flows[%d] has no matching program or handler", ErrConfig, i)
		}
		if _, exists := a.programs[p.Intent()]; exists {
			return nil, fmt.Errorf("%w: flows[%d] repeats an intent", ErrConfig, i)
		}
		a.programs[p.Intent()] = p
		intents = append(intents, p.Intent())
	}
	sort.Strings(intents)
	a.instructions = "Select one read for the user request. Return only its exact name, or ? if unclear or unsupported. Allowed reads:\n" + strings.Join(intents, "\n")
	return a, nil
}

// An interface holding a typed nil must not pass startup validation.
func nilGateway(g model.Gateway) bool {
	v := reflect.ValueOf(g)
	switch v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Pointer, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// Ask sends only the question and allowed intent names to the gateway. The
// host must approve this disclosure and supply a separately authenticated input.
func (a *Agent[Q]) Ask(ctx context.Context, question string, input Q, trace func(flow.Transition)) (flow.Reply, error) {
	if a == nil || a.gateway == nil {
		return flow.Reply{}, ErrConfig
	}
	if err := ctx.Err(); err != nil {
		return flow.Reply{}, err
	}
	req := model.Request{System: a.instructions, Input: question}
	if !req.Valid() {
		return flow.Reply{}, model.ErrInvalid
	}
	selected, err := a.selectRead(ctx, req)
	if err != nil {
		return flow.Reply{}, err
	}
	return a.Run(ctx, selected, input, trace)
}

func (a *Agent[Q]) selectRead(ctx context.Context, req model.Request) (string, error) {
	selected, err := a.gateway.Generate(ctx, req)
	if err != nil {
		return "", err
	}
	if len(selected) > 256 {
		return "", ErrNoRoute
	}
	selected = strings.TrimSpace(selected)
	if _, ok := a.programs[selected]; !ok {
		return "", ErrNoRoute
	}
	return selected, nil
}

// Run bypasses model selection, for example when the user chose a menu item.
// Both entry points enforce the same allowlist and capability authorization.
func (a *Agent[Q]) Run(ctx context.Context, intent string, input Q, trace func(flow.Transition)) (flow.Reply, error) {
	if a == nil || a.reads == nil {
		return flow.Reply{}, ErrConfig
	}
	if err := ctx.Err(); err != nil {
		return flow.Reply{}, err
	}
	p, ok := a.programs[intent]
	if !ok {
		return flow.Reply{}, ErrNoRoute
	}
	return a.reads.Run(ctx, p, input, trace)
}
