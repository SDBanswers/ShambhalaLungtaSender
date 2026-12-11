package denmamonthly

// The monthly limit's count.

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// counters returns counters without a database, at the time *now.
func counters(now *time.Time) *Counters {
	cs := NewCounters(nil)
	cs.now = func() time.Time { return *now }
	return cs
}

// The count is of the calendar month: it starts again at midnight in the billing time zone.
func TestMonthlyRolls(t *testing.T) {
	loc, _ := time.LoadLocation("America/Halifax")
	now := time.Date(2026, 12, 31, 23, 59, 0, 0, loc)
	cs := counters(&now)
	cs.SetLocation(loc)
	c := cs.Get("a")
	c.SetLimit(10)
	got, m := c.Claim(4)
	if got != 4 {
		t.Fatalf("claimed %d, want 4", got)
	}
	c.Settle(m, got, got)
	if s := c.Status(); s.Sent != 4 || s.Left != 6 || !s.Resets.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("status %+v", s)
	}
	now = time.Date(2027, 1, 1, 0, 0, 1, 0, loc)
	if s := c.Status(); s.Sent != 0 || s.Left != 10 || s.Month.Month() != time.January {
		t.Fatalf("after midnight: %+v, want a new month", s)
	}
	// The pending counts stay with their own months.
	if cs.pending[monthKey{"a", "2026-12-01"}] != 4 {
		t.Fatalf("pending %v", cs.pending)
	}
}

// Claims get only the room left; they're held, not counted, until settled with what was sent.
func TestMonthlyClaim(t *testing.T) {
	now := time.Now()
	cs := counters(&now)
	var told atomic.Int32
	cs.OnCross = func(string, time.Time, int, int, int) { told.Add(1) }
	c := cs.Get("a")
	got, m := c.Claim(1000)
	if got != 1000 {
		t.Fatalf("without a limit claimed %d, want all", got)
	}
	c.Settle(m, got, 1000)
	c.SetLimit(1600)
	got, m = c.Claim(500)
	if got != 500 {
		t.Fatalf("claimed %d, want 500", got)
	}
	// Held, it takes room but isn't counted, shown or reported.
	if s := c.Status(); s.Sent != 1000 || s.Left != 600 {
		t.Fatalf("while held: %+v", s)
	}
	if got2, _ := c.Claim(500); got2 != 100 {
		t.Fatalf("a second claim got %d, want the 100 not held", got2)
	}
	c.Settle(m, 100, 0)
	time.Sleep(50 * time.Millisecond)
	if told.Load() != 0 {
		t.Fatal("a held claim reported a threshold")
	}
	c.Settle(m, 500, 3)
	if s := c.Status(); s.Sent != 1003 || s.Left != 597 {
		t.Fatalf("after settling: %+v", s)
	}
	if got, _ := c.Claim(1000); got != 597 {
		t.Fatalf("after settling claimed %d, want the 597 left", got)
	}
	// A release for a past month doesn't change this one's count.
	c.Release(m.AddDate(0, -1, 0), 2)
	if c.Status().Sent != 1003 {
		t.Fatal("a past month's release changed this month")
	}
	// The same month in another *time.Location is the same month.
	utc, _ := time.LoadLocation("UTC")
	c.Release(time.Date(m.Year(), m.Month(), 1, 0, 0, 0, 0, utc), 3)
	if c.Status().Sent != 1000 {
		t.Fatal("a release for this month in another Location wasn't taken off")
	}
	if len(cs.pending) != 2 {
		t.Fatalf("pending %v, want this month and last", cs.pending)
	}
}

// A later month's status starts with nothing sent; this month's is the counter's own.
func TestMonthlyStatusAt(t *testing.T) {
	now := time.Now()
	c := counters(&now).Get("a")
	c.SetLimit(10)
	got, m := c.Claim(8)
	c.Settle(m, got, got)
	if s := c.StatusAt(now); s.Left != 2 {
		t.Fatalf("this month: %+v", s)
	}
	next := now.AddDate(0, 1, 0)
	if s := c.StatusAt(next); s.Sent != 0 || s.Left != 10 || !s.Month.Equal(MonthOf(next, time.UTC)) {
		t.Fatalf("next month: %+v", s)
	}
}

// At the limit a campaign message waits; it goes when the limit is raised, and stops when its campaign does.
func TestMonthlyWait(t *testing.T) {
	now := time.Now()
	c := counters(&now).Get("a")
	c.SetLimit(1)
	ok, back := c.Wait(func() bool { return false })
	if !ok || c.Status().Left != 0 {
		t.Fatal("the first should go")
	}
	var stop atomic.Bool
	done := make(chan bool)
	go func() {
		ok, _ := c.Wait(stop.Load)
		done <- ok
	}()
	select {
	case <-done:
		t.Fatal("went over the limit")
	case <-time.After(1500 * time.Millisecond):
	}
	c.SetLimit(2)
	if !<-done {
		t.Fatal("didn't go once the limit was raised")
	}
	go func() {
		ok, _ := c.Wait(stop.Load)
		done <- ok
	}()
	stop.Store(true)
	if <-done {
		t.Fatal("a stopped campaign's message went")
	}
	back()
	if s := c.Status(); s.Sent != 1 {
		t.Fatalf("after giving one back: sent %d, want 1", s.Sent)
	}
}

// Messages waiting together never take more than the room.
func TestMonthlyWaitTakesRoom(t *testing.T) {
	now := time.Now()
	c := counters(&now).Get("a")
	c.SetLimit(10)
	var went atomic.Int32
	var wg sync.WaitGroup
	stop := atomic.Bool{}
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := c.Wait(stop.Load); ok {
				went.Add(1)
			}
		}()
	}
	time.Sleep(1200 * time.Millisecond)
	stop.Store(true)
	wg.Wait()
	if went.Load() != 10 || c.Status().Sent != 10 {
		t.Fatalf("%d went, %d counted; want 10", went.Load(), c.Status().Sent)
	}
}

// Reaching 80% and 100% of the limit is reported once each, and on a lower limit set later.
func TestMonthlyThresholds(t *testing.T) {
	now := time.Now()
	cs := counters(&now)
	var mu sync.Mutex
	got := []int{}
	cs.OnCross = func(_ string, _ time.Time, pct, _, _ int) {
		mu.Lock()
		got = append(got, pct)
		mu.Unlock()
	}
	c := cs.Get("a")
	c.SetLimit(10)
	for _, n := range []int{7, 1, 1, 5} { // 8: 80%; 10: 100%
		got, m := c.Claim(n)
		c.Settle(m, got, got)
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	slices.Sort(got)
	if len(got) != 2 || got[0] != 80 || got[1] != 100 {
		t.Fatalf("reported %v, want [80 100]", got)
	}
	got = got[:0]
	mu.Unlock()
	c.SetLimit(100) // 10 of 100
	c.SetLimit(12)  // 10 of 12: 80% already reached
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != 80 {
		t.Fatalf("on a lower limit reported %v, want [80]", got)
	}
}

// A plan of no e-mails gives no room: claims get none and campaign messages wait.
func TestMonthlyZero(t *testing.T) {
	now := time.Now()
	c := counters(&now).Get("a")
	c.SetLimit(0)
	if got, _ := c.Claim(5); got != 0 {
		t.Fatalf("claimed %d, want 0", got)
	}
	if s := c.Status(); s.Left != 0 || s.Limit != 0 {
		t.Fatalf("status %+v, want none left", s)
	}
	if s := c.StatusAt(now.AddDate(0, 1, 0)); s.Left != 0 {
		t.Fatalf("next month %+v, want none left", s)
	}
	var stop atomic.Bool
	done := make(chan bool)
	go func() {
		ok, _ := c.Wait(stop.Load)
		done <- ok
	}()
	time.Sleep(1200 * time.Millisecond)
	stop.Store(true)
	if <-done {
		t.Fatal("a campaign message went on a plan of no e-mails")
	}
}

// SetLimits gives centers not listed no limit.
func TestMonthlySetLimits(t *testing.T) {
	now := time.Now()
	cs := counters(&now)
	cs.Get("a").SetLimit(5)
	cs.SetLimits(map[string]int{"b": 7})
	if cs.Get("a").Status().Left != -1 || cs.Get("b").Status().Limit != 7 {
		t.Fatal("limits not set as listed")
	}
}
