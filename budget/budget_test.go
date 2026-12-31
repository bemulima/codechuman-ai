package budget

import (
	"math"
	"sync"
	"testing"
)

func TestAccounting(t *testing.T) {
	a, _ := New(Limits{3, 90, 100})
	other, _ := New(Limits{1, 1, 1})
	p, e := a.Reserve(30, 80)
	if e != nil {
		t.Fatal(e)
	}
	if other.CacheHit(p) != ErrForeign {
		t.Fatal("foreign")
	}
	if _, e = a.Reserve(30, 21); e != ErrLimit {
		t.Fatal(e)
	}
	if a.Report(p, &Usage{1, 2, 0}) != ErrInvalid || a.Snapshot().Reserved != 80 {
		t.Fatal("invalid usage")
	}
	if e = a.Report(p, &Usage{20, 10, 5}); e != nil {
		t.Fatal(e)
	}
	q, _ := a.Reserve(30, 75)
	if a.CacheHit(q) != nil || a.Report(q, nil) != ErrSettled {
		t.Fatal("duplicate")
	}
	r, _ := a.Reserve(30, 75)
	if a.Report(r, nil) != nil || a.CacheHit(r) != ErrSettled {
		t.Fatal("unknown")
	}
	a.Replay()
	s := a.Snapshot()
	if s != (Snapshot{Calls: 3, Bytes: 90, Usage: Usage{20, 10, 5}, Reserved: 75, Reported: 1, CacheHits: 1, Unknown: 1, Replays: 1}) {
		t.Fatal(s)
	}
}
func TestConcurrentReports(t *testing.T) {
	a, _ := New(Limits{10, 100, 100})
	p, _ := a.Reserve(10, 10)
	var wg sync.WaitGroup
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := a.Report(p, &Usage{4, 1, 2}); e != nil && e != ErrSettled {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if s := a.Snapshot(); s.Reported != 1 || s.Input != 4 || s.Reserved != 0 {
		t.Fatal(s)
	}
}
func TestOverflow(t *testing.T) {
	a, _ := New(Limits{4, math.MaxInt64, math.MaxInt64})
	p, _ := a.Reserve(10, 10)
	q, _ := a.Reserve(10, 10)
	if _, e := a.Reserve(math.MaxInt64, 1); e != ErrLimit {
		t.Fatal(e)
	}
	if _, e := a.Reserve(1, math.MaxInt64); e != ErrLimit {
		t.Fatal(e)
	}
	if a.Report(p, &Usage{math.MaxInt64, 0, 1}) != nil || a.Report(q, &Usage{10, 0, 1}) != nil {
		t.Fatal("report")
	}
	if s := a.Snapshot(); !s.Exceeded || s.Input != math.MaxInt64 {
		t.Fatal(s)
	}
	if _, e := a.Reserve(1, 1); e != ErrLimit {
		t.Fatal(e)
	}
}

func TestConcurrentReservations(t *testing.T) {
	for _, limits := range []Limits{{1, 100, 100}, {100, 1, 100}, {100, 100, 1}} {
		a, err := New(limits)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 64 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, e := a.Reserve(1, 1); e != nil && e != ErrLimit {
					t.Error(e)
				}
			}()
		}
		wg.Wait()
		if s := a.Snapshot(); s.Calls != 1 || s.Bytes != 1 || s.Reserved != 1 {
			t.Fatal(s)
		}
	}
}

func TestInvalidBudget(t *testing.T) {
	if _, err := New(Limits{}); err != ErrInvalid {
		t.Fatal(err)
	}
	a, _ := New(Limits{1, 1, 1})
	if _, err := a.Reserve(-1, 1); err != ErrInvalid {
		t.Fatal(err)
	}
	if _, err := a.Reserve(1, 0); err != ErrInvalid {
		t.Fatal(err)
	}
	if a.CacheHit(Ticket{}) != ErrInvalid || a.Snapshot() != (Snapshot{}) {
		t.Fatal("invalid input charged")
	}
}

func TestPendingEstimateCanBeReleased(t *testing.T) {
	for _, mode := range []string{"cache", "lower", "missing", "overrun"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := New(Limits{Calls: 3, Bytes: 30, Tokens: 100})
			p, _ := a.Reserve(10, 40)
			q, _ := a.Reserve(10, 50)
			if err := a.Report(p, &Usage{Input: 70}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Reserve(10, 1); err != ErrLimit || a.Snapshot().Exceeded {
				t.Fatal("temporary shortage", err, a.Snapshot())
			}
			var err error
			switch mode {
			case "cache":
				err = a.CacheHit(q)
			case "lower":
				err = a.Report(q, &Usage{Output: 10})
			case "missing":
				err = a.Report(q, nil)
			case "overrun":
				err = a.Report(q, &Usage{Input: 31})
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Reserve(10, 20)
			if (err == nil) != (mode == "cache" || mode == "lower") || a.Snapshot().Exceeded != (mode == "overrun") {
				t.Fatal(mode, err, a.Snapshot())
			}
		})
	}
}
