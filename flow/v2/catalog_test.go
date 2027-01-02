package flowv2_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/bemulima/codechuman-ai/budget"
	v2 "github.com/bemulima/codechuman-ai/flow/v2"
)

var parcelEvent = v2.Event{Kind: "button", Key: "order.details"}

func bundle(t *testing.T) v2.Binding {
	t.Helper()
	return v2.Binding{Revision: "host.v1", Document: []byte(fixture(t, "parcel.yaml")), Config: parcelConfig()}
}
func manifest(t *testing.T, n int, state v2.State) string {
	t.Helper()
	s := strings.Replace(fixture(t, "catalog.yaml"), "release: 1", fmt.Sprintf("release: %d", n), 1)
	return strings.Replace(s, "state: published", "state: "+string(state), 1)
}
func build(t *testing.T, doc string, bindings map[string]v2.Binding) v2.Snapshot {
	t.Helper()
	s, err := v2.BuildCatalog([]byte(doc), bindings)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func snapshot(t *testing.T, n int, state v2.State) v2.Snapshot {
	t.Helper()
	return build(t, manifest(t, n, state), map[string]v2.Binding{"parcel": bundle(t)})
}
func mustSelect(t *testing.T, s v2.Snapshot) v2.Selection {
	t.Helper()
	m, err := s.Select(parcelEvent)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func publish(t *testing.T, c *v2.Catalog, s v2.Snapshot) {
	t.Helper()
	if err := c.Publish(c.Current().Release(), s); err != nil {
		t.Fatal(err)
	}
}
func TestCatalogLifecycle(t *testing.T) {
	var c v2.Catalog
	if _, e := c.Current().Select(parcelEvent); !errors.Is(e, v2.ErrNoRoute) {
		t.Fatal(e)
	}
	for i, state := range []v2.State{v2.Draft, v2.Published, v2.Disabled, v2.Archived, v2.Disabled, v2.Published} {
		n := i + 1
		s := snapshot(t, n, state)
		publish(t, &c, s)
		list := c.Current().List()
		if len(list) != 1 || list[0].State != state || list[0].Ref.Code != "parcel" || list[0].Ref.Version != 1 || list[0].Key != parcelEvent.Key {
			t.Fatal(list)
		}
		list[0].State = v2.Draft
		m, e := c.Current().Select(parcelEvent)
		var want error
		switch state {
		case v2.Draft:
			want = v2.ErrNoRoute
		case v2.Archived, v2.Disabled:
			want = v2.ErrDisabled
		}
		if !errors.Is(e, want) {
			t.Fatal(state, e)
		}
		if want != nil {
			if _, e = m.Execute(context.Background(), budget.Attempt{}); !errors.Is(e, v2.ErrNoRoute) {
				t.Fatal(e)
			}
		}
		if state == v2.Archived {
			if e := c.Publish(s.Release(), snapshot(t, n+1, v2.Published)); !errors.Is(e, v2.ErrConflict) {
				t.Fatal("automatic restore", e)
			}
		}
	}
	old := c.Current()
	for _, s := range []v2.Snapshot{old, snapshot(t, 7, v2.Draft), build(t, "format: catalog.v2\nrelease: 7\nroutes: []", nil)} {
		if e := c.Publish(old.Release(), s); !errors.Is(e, v2.ErrConflict) {
			t.Fatal(e)
		}
	}
	if c.Current().Release() != old.Release() {
		t.Fatal("release changed")
	}
}

func TestCatalogPriority(t *testing.T) {
	doc := manifest(t, 1, v2.Published)
	doc += "  - {code: welcome, version: 1, priority: 20, state: published, standalone: true}\n"
	a, b := bundle(t), bundle(t)
	a.Document = []byte(strings.Replace(string(a.Document), "button: order.details", "intent: order.details", 1))
	b.Document = []byte(strings.Replace(string(a.Document), "code: parcel", "code: welcome", 1))
	bindings := map[string]v2.Binding{"parcel": a, "welcome": b}
	s := build(t, doc, bindings)
	event := v2.Event{Kind: "intent", Key: "order.details"}
	for _, mixed := range []bool{false, true} {
		event.Mixed = mixed
		match, e := s.Select(event)
		if e != nil || match.Pin().Flow.Code != map[bool]string{true: "parcel", false: "welcome"}[mixed] {
			t.Fatal(match, e)
		}
	}
	event.Mixed = false
	if _, err := s.Select(parcelEvent); err != v2.ErrNoRoute {
		t.Fatal("trigger kinds mixed")
	}
	for state, want := range map[string]error{"disabled": v2.ErrDisabled, "archived": v2.ErrDisabled, "draft": nil} {
		changed := strings.Replace(doc, "20, state: published", "20, state: "+state, 1)
		m, err := build(t, changed, bindings).Select(event)
		if err != want || want == nil && m.Pin().Flow.Code != "parcel" {
			t.Fatal(state, m, err)
		}
	}
	for _, bad := range []string{
		strings.Replace(doc, "priority: 20", "priority: 10", 1),
		strings.Replace(doc, "code: welcome", "code: parcel", 1),
		strings.Replace(doc, "code: welcome", "code: missing", 1),
		strings.Replace(doc, "version: 1", "version: 2", 1),
		strings.Replace(doc, "state: published", "state: unknown", 1),
		doc + "extra: private_marker",
	} {
		if _, err := v2.BuildCatalog([]byte(bad), bindings); !errors.Is(err, v2.ErrInvalid) || strings.Contains(err.Error(), "private_marker") {
			t.Fatal(err)
		}
	}
	var catalog v2.Catalog
	publish(t, &catalog, s)
	bypass := strings.Replace(doc, "release: 1", "release: 2", 1)
	bypass = strings.Replace(bypass, "20, state: published", "5, state: disabled", 1)
	if err := catalog.Publish(s.Release(), build(t, bypass, bindings)); err != v2.ErrConflict {
		t.Fatal("disabled route exposed second handler", err)
	}
	delete(b.Config.Reads, "parcel.status")
	if _, err := v2.BuildCatalog([]byte(doc), bindings); !errors.Is(err, v2.ErrInvalid) {
		t.Fatal("bad dependency", err)
	}
	m, err := s.Select(event)
	if err != nil {
		t.Fatal(err)
	}
	if result, e := m.Execute(context.Background(), budget.Attempt{}); e != nil || result.Reads != 2 {
		t.Fatal(result, e)
	}
}

type historyFunc func(context.Context, v2.Release) (v2.Snapshot, error)

func (f historyFunc) Load(ctx context.Context, r v2.Release) (v2.Snapshot, error) { return f(ctx, r) }

func TestCatalogReplay(t *testing.T) {
	var c v2.Catalog
	a := bundle(t)
	doc := manifest(t, 1, v2.Published)
	first := build(t, doc, map[string]v2.Binding{"parcel": a})
	publish(t, &c, first)
	m := mustSelect(t, c.Current())
	pin := m.Pin()
	ctx := context.Background()
	if _, err := c.Resolve(ctx, pin, nil); err != nil {
		t.Fatal(err)
	}
	changed := bundle(t)
	full := changed.Config.Assets.Templates["order.full"]
	full.Text = "New {status}"
	changed.Config.Assets.Templates["order.full"] = full
	wrong := build(t, doc, map[string]v2.Binding{"parcel": changed})
	if wrong.Release() == first.Release() {
		t.Fatal("changed template not detected")
	}
	changed.Document = []byte(strings.Replace(string(changed.Document), "max_steps: 4", "max_steps: 5", 1))
	second := build(t, manifest(t, 2, v2.Published), map[string]v2.Binding{"parcel": changed})
	if err := c.Publish(first.Release(), second); err != v2.ErrConflict {
		t.Fatal("changed immutable version", err)
	}
	changed.Document = []byte(strings.Replace(string(changed.Document), "version: 1", "version: 2", 1))
	second = build(t, strings.Replace(manifest(t, 2, v2.Published), "version: 1", "version: 2", 1), map[string]v2.Binding{"parcel": changed})
	publish(t, &c, second)
	for _, store := range []v2.History{nil, historyFunc(func(context.Context, v2.Release) (v2.Snapshot, error) { return wrong, nil }), historyFunc(func(context.Context, v2.Release) (v2.Snapshot, error) { return first, errors.New("lost") })} {
		if _, err := c.Resolve(ctx, pin, store); !errors.Is(err, v2.ErrHistory) {
			t.Fatal(err)
		}
	}
	store := historyFunc(func(_ context.Context, r v2.Release) (v2.Snapshot, error) {
		if r != pin.Release {
			t.Fatal(r)
		}
		return snapshot(t, 1, v2.Published), nil
	})
	restored, err := c.Resolve(ctx, pin, store)
	if err != nil {
		t.Fatal(err)
	}
	bad := pin
	bad.Flow.Version++
	if _, err := c.Resolve(ctx, bad, store); err != v2.ErrHistory {
		t.Fatal(err)
	}
	for i, sel := range []v2.Selection{m, restored, mustSelect(t, c.Current())} {
		out, err := sel.Execute(ctx, budget.Attempt{})
		if err != nil || out.Body != []string{"Order paid. Delivery Friday", "Order paid. Delivery Friday", "New paid"}[i] {
			t.Fatal(i, out, err)
		}
	}
	publish(t, &c, snapshot(t, 3, v2.Published))
	if m := mustSelect(t, c.Current()); m.Pin().Release.Number != 3 || m.Pin().Flow != pin.Flow {
		t.Fatal("rollback")
	}
}

func TestCatalogConcurrentSwitch(t *testing.T) {
	var c v2.Catalog
	entered, release := make(chan struct{}), make(chan struct{})
	a := bundle(t)
	op := a.Config.Reads["order.status"]
	read := op.Execute
	op.Execute = func(ctx context.Context, v v2.Values) (v2.Values, error) {
		close(entered)
		select {
		case <-release:
			return read(ctx, v)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	a.Config.Reads["order.status"] = op
	before := build(t, manifest(t, 1, v2.Published), map[string]v2.Binding{"parcel": a})
	publish(t, &c, before)
	admitted := mustSelect(t, c.Current())
	done := make(chan error, 1)
	go func() {
		out, err := admitted.Execute(context.Background(), budget.Attempt{})
		if err == nil && out.Body != "Order paid. Delivery Friday" {
			err = errors.New("changed in flight")
		}
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("unexpected early completion %v", err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 300 {
				s := c.Current()
				m, e := s.Select(parcelEvent)
				if s.Release() == before.Release() {
					if e != nil || m.Pin().Release != before.Release() {
						t.Error("torn old release")
						return
					}
				} else if e != v2.ErrDisabled || s.List()[0].State == v2.Published {
					t.Error("torn new release")
					return
				}
			}
		}()
	}
	results := make(chan error, 2)
	for _, s := range []v2.Snapshot{snapshot(t, 2, v2.Disabled), snapshot(t, 3, v2.Archived)} {
		go func() { <-start; results <- c.Publish(before.Release(), s) }()
	}
	close(start)
	x, y := <-results, <-results
	close(release)
	if !(x == nil && y == v2.ErrConflict || y == nil && x == v2.ErrConflict) {
		t.Error(x, y)
	}
	wg.Wait()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := c.Current().Select(parcelEvent); err != v2.ErrDisabled {
		t.Fatal(err)
	}
}
