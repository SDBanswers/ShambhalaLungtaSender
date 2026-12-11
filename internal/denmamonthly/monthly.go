// Package denmamonthly counts each center's campaign and automation e-mails in the billing month, against its plan.
package denmamonthly

import (
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// flushEvery is how often the counts are saved.
const flushEvery = 10 * time.Second

// pollEvery is how often a waiting campaign message looks again.
const pollEvery = time.Second

// Thresholds are the shares of the limit (percent) that OnCross reports.
var Thresholds = []int{80, 100}

// Status is a center's count this month against its limit.
type Status struct {
	Month  time.Time `json:"month"` // its first day, in the billing time zone
	Sent   int       `json:"sent"`
	Limit  int       `json:"monthly_limit"` // 0 with a plan of none, or without a limit
	Left   int       `json:"left"`          // -1 without a limit
	Resets time.Time `json:"resets_at"`     // when the next month begins
}

// Counter is one center's count.
type Counter struct {
	mu     sync.Mutex
	cs     *Counters
	center string
	month  time.Time
	sent   int
	held   int  // claimed by automations, not settled yet
	stale  bool // the saved count couldn't be read: no room until it is
	limit  int  // -1: none
}

// monthKey is a center's month (its first day, 2006-01-02), for the counts not saved yet.
type monthKey struct {
	center string
	month  string
}

// day is a month's key.
func day(t time.Time) string { return t.Format("2006-01-02") }

// Counters is every center's Counter, with one saver for them all.
type Counters struct {
	mu       sync.Mutex
	byCenter map[string]*Counter

	pmu     sync.Mutex
	pending map[monthKey]int // counted since the last save

	loc atomic.Pointer[time.Location]
	db  *sqlx.DB
	log *log.Logger

	// OnCross, if set, is called in a goroutine when a center's count reaches a threshold of its limit.
	OnCross func(center string, month time.Time, pct, sent, limit int)

	now func() time.Time
}

// NewCounters returns the centers' counters, in UTC until SetLocation.
func NewCounters(lg *log.Logger) *Counters {
	cs := &Counters{byCenter: map[string]*Counter{}, pending: map[monthKey]int{}, log: lg, now: time.Now}
	cs.loc.Store(time.UTC)
	return cs
}

// MonthOf is the first day of t's month in loc.
func MonthOf(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
}

// SetLocation sets the billing time zone; counters move to its month as they're next used.
func (cs *Counters) SetLocation(loc *time.Location) {
	if loc != nil {
		cs.loc.Store(loc)
	}
}

// Location is the billing time zone.
func (cs *Counters) Location() *time.Location { return cs.loc.Load() }

// Month is the current month's first day.
func (cs *Counters) Month() time.Time { return MonthOf(cs.now(), cs.loc.Load()) }

// Init loads this month's counts and saves new ones every flushEvery. Call it once.
func (cs *Counters) Init(db *sqlx.DB) error {
	cs.db = db
	if _, err := db.Exec(`
		CREATE SCHEMA IF NOT EXISTS denma;
		CREATE TABLE IF NOT EXISTS denma.center_months (
			center        TEXT NOT NULL,
			month         DATE NOT NULL,
			sent          INTEGER NOT NULL DEFAULT 0,
			plan_id       INTEGER,
			plan_name     TEXT NOT NULL DEFAULT '',
			monthly_limit INTEGER NOT NULL DEFAULT 0,
			price_cents   INTEGER NOT NULL DEFAULT 0,
			waived        BOOLEAN NOT NULL DEFAULT false,
			told          INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (center, month)
		);
		ALTER TABLE denma.center_months ADD COLUMN IF NOT EXISTS gifted INTEGER NOT NULL DEFAULT 0;`); err != nil {
		return err
	}
	go func() {
		for range time.Tick(flushEvery) {
			cs.Save()
		}
	}()
	return nil
}

// Get returns a center's counter, loading its month's count on first use.
func (cs *Counters) Get(center string) *Counter {
	cs.mu.Lock()
	c, ok := cs.byCenter[center]
	if !ok {
		c = &Counter{cs: cs, center: center, limit: -1}
		cs.byCenter[center] = c
	}
	cs.mu.Unlock()
	c.mu.Lock()
	c.roll(cs.now())
	c.mu.Unlock()
	return c
}

// SetLimits sets each center's limit; centers not in limits have none.
func (cs *Counters) SetLimits(limits map[string]int) {
	cs.mu.Lock()
	list := make([]*Counter, 0, len(cs.byCenter))
	for _, c := range cs.byCenter {
		list = append(list, c)
	}
	cs.mu.Unlock()
	seen := map[string]bool{}
	for _, c := range list {
		n, ok := limits[c.center]
		if !ok {
			n = -1
		}
		c.SetLimit(n)
		seen[c.center] = true
	}
	for center, n := range limits {
		if !seen[center] {
			cs.Get(center).SetLimit(n)
		}
	}
}

// saved reads a center's saved count for a month, with what's pending.
func (cs *Counters) saved(center string, month time.Time) (int, error) {
	n := 0
	if cs.db != nil {
		if err := cs.db.Get(&n, `SELECT COALESCE((SELECT sent FROM denma.center_months WHERE center = $1 AND month = $2), 0)`,
			center, day(month)); err != nil {
			if cs.log != nil {
				cs.log.Printf("denma: error reading center %s's monthly count: %v", center, err)
			}
			return 0, err
		}
	}
	cs.pmu.Lock()
	n += cs.pending[monthKey{center, day(month)}]
	cs.pmu.Unlock()
	return n, nil
}

// add records n more (or fewer) e-mails for a center's month, to save.
func (cs *Counters) add(center string, month time.Time, n int) {
	cs.pmu.Lock()
	cs.pending[monthKey{center, day(month)}] += n
	cs.pmu.Unlock()
}

// Save writes the counts made since the last save.
func (cs *Counters) Save() {
	cs.pmu.Lock()
	pending := cs.pending
	cs.pending = map[monthKey]int{}
	cs.pmu.Unlock()
	if len(pending) == 0 || cs.db == nil {
		return
	}
	keys := make([]monthKey, 0, len(pending))
	for k, n := range pending {
		if n != 0 {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b monthKey) int {
		if a.center != b.center {
			return strings.Compare(a.center, b.center)
		}
		return strings.Compare(a.month, b.month)
	})
	var centers, months []string
	var ns []int64
	for _, k := range keys {
		centers = append(centers, k.center)
		months = append(months, k.month)
		ns = append(ns, int64(pending[k]))
	}
	if len(centers) == 0 {
		return
	}
	if _, err := cs.db.Exec(`INSERT INTO denma.center_months (center, month, sent)
		SELECT c, m::DATE, n FROM UNNEST($1::TEXT[], $2::TEXT[], $3::INT[]) AS x(c, m, n)
		ON CONFLICT (center, month) DO UPDATE SET sent = GREATEST(denma.center_months.sent + EXCLUDED.sent, 0)`,
		pq.Array(centers), pq.Array(months), pq.Array(ns)); err != nil {
		if cs.log != nil {
			cs.log.Printf("denma: error saving the monthly counts: %v", err)
		}
		cs.pmu.Lock()
		for k, n := range pending {
			cs.pending[k] += n
		}
		cs.pmu.Unlock()
	}
}

// roll moves the counter to the current month, reading its saved count. Call with mu held.
func (c *Counter) roll(now time.Time) {
	m := MonthOf(now, c.cs.loc.Load())
	if day(m) == day(c.month) && !c.stale {
		return
	}
	if day(m) != day(c.month) {
		c.held = 0
	}
	c.month = m
	n, err := c.cs.saved(c.center, m)
	c.sent, c.stale = n, err != nil
}

// room is how many more may be counted this month (-1 without a limit). Call with mu held.
func (c *Counter) room() int {
	if c.limit < 0 {
		return -1
	}
	if c.stale {
		return 0
	}
	return max(c.limit-c.sent-c.held, 0)
}

// count adds n to this month's count and reports thresholds crossed. Call with mu held.
func (c *Counter) count(n int) {
	before := c.sent
	c.sent += n
	c.cs.add(c.center, c.month, n)
	c.crossed(before)
}

// crossed calls OnCross for each threshold the count reached since before. Call with mu held.
func (c *Counter) crossed(before int) {
	if c.limit <= 0 || c.cs.OnCross == nil {
		return
	}
	for _, pct := range Thresholds {
		at := (c.limit*pct + 99) / 100
		if before < at && c.sent >= at {
			go c.cs.OnCross(c.center, c.month, pct, c.sent, c.limit)
		}
	}
}

// SetLimit sets the monthly limit (-1 for none, 0 for no e-mails), reporting thresholds already reached.
func (c *Counter) SetLimit(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.roll(c.cs.now())
	if n == c.limit {
		return
	}
	c.limit = n
	c.crossed(0)
}

// Status returns the count this month against the limit.
func (c *Counter) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.roll(c.cs.now())
	s := Status{Month: c.month, Sent: max(c.sent, 0), Limit: max(c.limit, 0), Left: -1, Resets: c.month.AddDate(0, 1, 0)}
	if c.limit >= 0 {
		s.Left = max(c.limit-max(c.sent, 0), 0)
		if c.stale {
			s.Left = 0
		}
	}
	return s
}

// StatusAt is the status of the month t falls in: a later month starts with nothing sent.
func (c *Counter) StatusAt(t time.Time) Status {
	s := c.Status()
	if m := MonthOf(t, c.cs.loc.Load()); m.After(s.Month) {
		left := -1
		if s.Left >= 0 {
			left = s.Limit
		}
		s = Status{Month: m, Limit: s.Limit, Left: left, Resets: m.AddDate(0, 1, 0)}
	}
	return s
}

// Left is how many more campaign and automation e-mails may go this month (-1 without a limit).
func (c *Counter) Left() int { return c.Status().Left }

// Wait counts a campaign message once the month has room, with a give-back; false once stopped().
func (c *Counter) Wait(stopped func() bool) (bool, func()) {
	for {
		c.mu.Lock()
		c.roll(c.cs.now())
		if c.room() != 0 {
			c.count(1)
			month := c.month
			c.mu.Unlock()
			return true, func() { c.Release(month, 1) }
		}
		c.mu.Unlock()
		if stopped() {
			return false, nil
		}
		time.Sleep(pollEvery)
	}
}

// Claim holds up to n of the month's room (all n without a limit) until Settle; it returns how many, and the month.
func (c *Counter) Claim(n int) (int, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.roll(c.cs.now())
	got := n
	if r := c.room(); r >= 0 {
		got = min(n, r)
	}
	c.held += max(got, 0)
	return got, c.month
}

// Settle ends a claim of claimed in month, counting the sent of them.
func (c *Counter) Settle(month time.Time, claimed, sent int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.roll(c.cs.now())
	if day(month) != day(c.month) {
		if sent > 0 {
			c.cs.add(c.center, month, sent)
		}
		return
	}
	c.held = max(c.held-claimed, 0)
	if sent > 0 {
		c.count(sent)
	}
}

// Release gives back n counted in month that weren't sent.
func (c *Counter) Release(month time.Time, n int) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if day(month) == day(c.month) {
		c.sent -= n
	}
	c.cs.add(c.center, month, -n)
}
