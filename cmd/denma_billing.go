package main

// denma: plans and each center's monthly limit (the hub's Billing page); usage counted by internal/denmamonthly.

import (
	"bytes"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/koanf/v2"
	"github.com/knadh/listmonk/internal/denmamonthly"
	"github.com/knadh/listmonk/internal/manager"
	"github.com/knadh/listmonk/internal/notifs"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v4"
	null "gopkg.in/volatiletech/null.v6"
)

// denmaMonthly is each center's count this month, against its plan's limit.
var denmaMonthly = denmamonthly.NewCounters(lo)

// denmaBillingDB is the hub's database, for the plans.
var denmaBillingDB *sqlx.DB

// Plans' bounds.
const (
	denmaPlanMaxLimit = 100_000_000
	denmaPlanMaxCents = 100_000_000
)

// denmaBillingDefaultTZ is the billing time zone until a superadmin sets one.
const denmaBillingDefaultTZ = "America/Halifax"

// denmaMonthClaimHeader marks an automation's e-mail with the month its claim counted it in.
const denmaMonthClaimHeader = "X-Denma-Month-Claim"

// denmaInitBilling makes the billing tables, loads the counts and keeps the plans applied.
func denmaInitBilling(db *sqlx.DB) error {
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS denma.plans (
			id            SERIAL PRIMARY KEY,
			name          TEXT NOT NULL UNIQUE,
			monthly_limit INTEGER NOT NULL CHECK (monthly_limit >= 0),
			price_cents   INTEGER NOT NULL DEFAULT 0 CHECK (price_cents >= 0),
			offered       BOOLEAN NOT NULL DEFAULT true,
			created_at    TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
			updated_at    TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
		);
		CREATE TABLE IF NOT EXISTS denma.center_plans (
			center_id    INTEGER PRIMARY KEY REFERENCES denma.centers(id) ON DELETE CASCADE,
			plan_id      INTEGER NOT NULL REFERENCES denma.plans(id),
			next_plan_id INTEGER REFERENCES denma.plans(id),
			next_from    DATE,
			waived_until DATE,
			updated_at   TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
		);
		CREATE TABLE IF NOT EXISTS denma.billing_config (
			id        BOOLEAN PRIMARY KEY DEFAULT true CHECK (id),
			currency  TEXT NOT NULL DEFAULT 'CAD',
			time_zone TEXT NOT NULL DEFAULT '` + denmaBillingDefaultTZ + `'
		);
		INSERT INTO denma.billing_config (id) VALUES (true) ON CONFLICT DO NOTHING;
		ALTER TABLE denma.billing_config ADD COLUMN IF NOT EXISTS default_plan_id INTEGER REFERENCES denma.plans(id);
		ALTER TABLE denma.center_plans ALTER COLUMN plan_id DROP NOT NULL;
		ALTER TABLE denma.plans DROP CONSTRAINT IF EXISTS plans_monthly_limit_check;
		ALTER TABLE denma.plans ADD CONSTRAINT plans_monthly_limit_check CHECK (monthly_limit >= 0);`); err != nil {
		return err
	}
	denmaBillingDB = db
	cfg, err := denmaGetBillingConfig(db)
	if err != nil {
		return err
	}
	if loc, err := time.LoadLocation(cfg.TimeZone); err == nil {
		denmaMonthly.SetLocation(loc)
	}
	denmaMonthly.OnCross = denmaMonthCrossed
	if err := denmaMonthly.Init(db); err != nil {
		return err
	}
	if err := denmaBillingSync(db); err != nil {
		return err
	}
	go func() {
		for range time.Tick(time.Minute) {
			if err := denmaBillingSync(db); err != nil {
				lo.Printf("denma: error applying the plans: %v", err)
			}
		}
	}()
	return nil
}

// denmaBillingConfig is the billing's currency, time zone and default plan.
type denmaBillingConfig struct {
	Currency      string `db:"currency" json:"currency"`
	TimeZone      string `db:"time_zone" json:"time_zone"`
	DefaultPlanID int    `db:"default_plan_id" json:"default_plan_id"` // 0: none
}

func denmaGetBillingConfig(db *sqlx.DB) (denmaBillingConfig, error) {
	var c denmaBillingConfig
	err := db.Get(&c, `SELECT currency, time_zone, COALESCE(default_plan_id, 0) AS default_plan_id FROM denma.billing_config`)
	return c, err
}

// denmaEffectivePlanSQL joins each center (c) to its plan (p): its own (cp), or the default if it's enabled.
const denmaEffectivePlanSQL = `FROM denma.centers c LEFT JOIN denma.center_plans cp ON cp.center_id = c.id
	JOIN denma.plans p ON p.id = COALESCE(cp.plan_id, CASE WHEN c.status = 'enabled' THEN (SELECT default_plan_id FROM denma.billing_config) END)`

// denmaSyncMu runs one sync at a time.
var denmaSyncMu sync.Mutex

// denmaBillingSync applies plan changes due, records this month's plan for each center, and sets the limits.
func denmaBillingSync(db *sqlx.DB) error {
	denmaSyncMu.Lock()
	defer denmaSyncMu.Unlock()
	month := denmaMonthly.Month().Format("2006-01-02")
	tx, err := db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE denma.center_plans SET plan_id = next_plan_id, next_plan_id = NULL, next_from = NULL, updated_at = NOW()
		WHERE next_plan_id IS NOT NULL AND next_from <= $1`, month); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO denma.center_months AS m (center, month, plan_id, plan_name, monthly_limit, price_cents, waived)
		SELECT c.slug, $1, p.id, p.name, p.monthly_limit, p.price_cents, COALESCE(cp.waived_until >= $1::DATE, false)
		`+denmaEffectivePlanSQL+`
		ORDER BY c.slug
		ON CONFLICT (center, month) DO UPDATE SET plan_id = EXCLUDED.plan_id, plan_name = EXCLUDED.plan_name,
			monthly_limit = EXCLUDED.monthly_limit, price_cents = EXCLUDED.price_cents, waived = EXCLUDED.waived,
			told = CASE WHEN EXCLUDED.monthly_limit > m.monthly_limit THEN 0 ELSE m.told END
		WHERE (m.plan_id, m.plan_name, m.monthly_limit, m.price_cents, m.waived)
			IS DISTINCT FROM (EXCLUDED.plan_id, EXCLUDED.plan_name, EXCLUDED.monthly_limit, EXCLUDED.price_cents, EXCLUDED.waived)`, month); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE denma.center_months m SET plan_id = NULL, plan_name = '', monthly_limit = 0, price_cents = 0, waived = false, told = 0
		WHERE m.month = $1 AND m.plan_id IS NOT NULL AND NOT EXISTS (
			SELECT 1 `+denmaEffectivePlanSQL+` WHERE c.slug = m.center)
			AND NOT EXISTS (SELECT 1 FROM denma.centers c WHERE c.slug = m.center AND c.status = 'disabled')`, month); err != nil {
		return err
	}
	var rows []struct {
		Slug  string `db:"slug"`
		Limit int    `db:"monthly_limit"`
	}
	if err := tx.Select(&rows, `SELECT c.slug, p.monthly_limit + COALESCE((SELECT m.gifted FROM denma.center_months m
		WHERE m.center = c.slug AND m.month = $1), 0) AS monthly_limit `+denmaEffectivePlanSQL, month); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	limits := make(map[string]int, len(rows))
	for _, r := range rows {
		limits[r.Slug] = r.Limit
	}
	denmaMonthly.SetLimits(limits)
	return nil
}

// denmaLoadMonthLimit sets a center's monthly limit as it loads, as an enabled center's.
func denmaLoadMonthLimit(slug string) {
	if denmaBillingDB == nil {
		return
	}
	var n int
	err := denmaBillingDB.Get(&n, `SELECT p.monthly_limit + COALESCE((SELECT m.gifted FROM denma.center_months m
			WHERE m.center = c.slug AND m.month = $2), 0)
		FROM denma.centers c LEFT JOIN denma.center_plans cp ON cp.center_id = c.id
		JOIN denma.plans p ON p.id = COALESCE(cp.plan_id, (SELECT default_plan_id FROM denma.billing_config))
		WHERE c.slug = $1`, slug, denmaMonthly.Month().Format("2006-01-02"))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		denmaMonthly.Get(slug).SetLimit(-1)
	case err != nil:
		lo.Printf("denma: error reading center %s's plan: %v", slug, err)
	default:
		denmaMonthly.Get(slug).SetLimit(n)
	}
}

// ---- Counting a center's sending ----

// denmaMonthCounter is a center's monthly count; nil for the hub or a single install.
func denmaMonthCounter(ko *koanf.Koanf) *denmamonthly.Counter {
	center := ko.String("denma.center")
	if !ko.Bool("denma.multi_center") || center == "" || denmaBillingDB == nil {
		return nil
	}
	return denmaMonthly.Get(center)
}

// denmaMonthWait makes a center's campaign messages wait for its monthly limit.
func denmaMonthWait(mgr *manager.Manager, ko *koanf.Koanf) {
	if c := denmaMonthCounter(ko); c != nil {
		mgr.DenmaSetMonthWait(c.Wait)
	}
}

// denmaMonthStatus is a center's count this month (Left -1 without a limit).
func (a *App) denmaMonthStatus() denmamonthly.Status {
	if c := denmaMonthCounter(a.ko); c != nil {
		return c.Status()
	}
	return denmamonthly.Status{Left: -1}
}

// denmaMonthStatusAt is the center's status for the month t falls in, with a smaller plan due by then.
func (a *App) denmaMonthStatusAt(t time.Time) denmamonthly.Status {
	c := denmaMonthCounter(a.ko)
	if c == nil {
		return denmamonthly.Status{Left: -1}
	}
	s := c.StatusAt(t)
	if s.Month.After(denmaMonthly.Month()) && s.Left >= 0 {
		var n int
		if err := denmaBillingDB.Get(&n, `SELECT COALESCE(np.monthly_limit, p.monthly_limit) `+denmaEffectivePlanSQL+`
			LEFT JOIN denma.plans np ON np.id = cp.next_plan_id AND cp.next_from <= $2::DATE
			WHERE c.slug = $1`, a.ko.String("denma.center"), s.Month.Format("2006-01-02")); err == nil {
			s.Limit, s.Left = n, n
		}
	}
	return s
}

// denmaMonthClaim holds up to n of the month's room for an automation; settle counts what was sent.
func (a *App) denmaMonthClaim(n int) (got int, month time.Time, settle func(sent int)) {
	c := denmaMonthCounter(a.ko)
	if c == nil {
		return n, time.Time{}, func(int) {}
	}
	got, month = c.Claim(n)
	return got, month, func(sent int) { c.Settle(month, got, sent) }
}

// denmaMarkMonth marks an automation's e-mail with its claim's month.
func denmaMarkMonth(m *models.Message, month time.Time) {
	if month.IsZero() {
		return
	}
	if m.Headers == nil {
		m.Headers = map[string][]string{}
	}
	m.Headers.Set(denmaMonthClaimHeader, month.Format("2006-01-02"))
}

// denmaMonthOf takes an e-mail's month mark off it.
func denmaMonthOf(m models.Message) (time.Time, bool) {
	if m.Headers == nil {
		return time.Time{}, false
	}
	v := m.Headers.Get(denmaMonthClaimHeader)
	if v == "" {
		return time.Time{}, false
	}
	m.Headers.Del(denmaMonthClaimHeader)
	t, err := time.ParseInLocation("2006-01-02", v, denmaMonthly.Location())
	return t, err == nil
}

// ---- Notices ----

// denmaMonthCrossed tells a center's admins (and, at the limit, the superadmins) how much of the month is sent.
func denmaMonthCrossed(center string, month time.Time, pct, sent, limit int) {
	if denmaBillingDB == nil || denmaHub == nil {
		return
	}
	// A center still loading is waited for, a minute at most.
	ctr := denmaHub.get(center)
	for i := 0; i < 60 && (ctr == nil || ctr.app == nil); i++ {
		time.Sleep(time.Second)
		ctr = denmaHub.get(center)
	}
	if ctr == nil || ctr.app == nil {
		return
	}
	var n int
	if err := denmaBillingDB.Get(&n, `INSERT INTO denma.center_months AS m (center, month, told) VALUES ($1, $2, $3)
		ON CONFLICT (center, month) DO UPDATE SET told = $3 WHERE m.told < $3 RETURNING 1`,
		center, month.Format("2006-01-02"), pct); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			lo.Printf("denma: error recording center %s's monthly notice: %v", center, err)
		}
		return
	}
	a := ctr.app
	name := a.ko.String("app.site_name")
	resets := month.AddDate(0, 1, 0).Format("January 2")
	what := fmt.Sprintf("has sent %s of its %s e-mails this month (%d%%)", denmaThousands(sent), denmaThousands(limit), pct)
	subject := fmt.Sprintf("%d%% of this month's e-mails sent: %s", pct, name)
	if pct >= 100 {
		what = fmt.Sprintf("has sent all %s of its e-mails this month", denmaThousands(limit))
		subject = "This month's e-mails are all sent: " + name
	}
	data := map[string]any{
		"Center": name, "What": what, "Resets": resets, "Full": pct >= 100,
		"URL": strings.TrimSuffix(a.urlCfg.RootURL, "/") + "/admin/center",
	}
	lo.Printf("denma: center %s %s", center, what)
	if err := a.notifs.NotifySystem(subject, "denma-month-alert", data, nil); err != nil {
		lo.Printf("denma: error telling center %s's admins of its monthly limit: %v", center, err)
	}
	if pct >= 100 {
		if hub := denmaHub.current(); hub != nil && hub.notifs != nil {
			data["URL"] = strings.TrimSuffix(hub.urlCfg.RootURL, "/") + "/admin/billing"
			if err := hub.notifs.NotifySystem(subject, "denma-month-alert", data, nil); err != nil {
				lo.Printf("denma: error telling the superadmins of center %s's monthly limit: %v", center, err)
			}
		}
	}
}

// denmaThousands writes n with thousands separators.
func denmaThousands(n int) string {
	s := strconv.Itoa(n)
	if n < 0 {
		return "-" + denmaThousands(-n)
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// denmaAddBillingTpls adds the monthly limit's notice to a notifier's templates.
func denmaAddBillingTpls(n *notifs.Notifs) error {
	_, err := n.Tpls.New("denma-month-alert").Parse(`{{ template "header" . }}
<h2>This month's e-mails</h2>
<p>{{ index . "Center" }} {{ index . "What" }}.</p>
{{ if index . "Full" }}<p>Its campaigns and automations wait until {{ index . "Resets" }}, unless it moves to a larger plan. Receipts, password resets and confirmations still go.</p>
{{ else }}<p>At the limit, campaigns and automations wait until {{ index . "Resets" }}. Receipts, password resets and confirmations still go.</p>{{ end }}
<p>A larger plan can be chosen on the center's Config page, and applies at once.</p>
<p><a href="{{ index . "URL" }}" class="button">See the plan</a></p>
{{ template "footer" }}`)
	if err != nil {
		return err
	}
	_, err = n.Tpls.New("denma-plan-chosen").Parse(`{{ template "header" . }}
<h2>A center chose a plan</h2>
<p>{{ index . "Center" }} chose {{ index . "Plan" }}: up to {{ index . "Limit" }} e-mails a month, {{ index . "Price" }} a month. It applies {{ index . "When" }}.</p>
<p><a href="{{ index . "URL" }}" class="button">See billing</a></p>
{{ template "footer" }}`)
	return err
}

// ---- The center's plan, for its own pages ----

// denmaPlan is a plan as centers see it.
type denmaPlan struct {
	ID           int    `db:"id" json:"id"`
	Name         string `db:"name" json:"name"`
	MonthlyLimit int    `db:"monthly_limit" json:"monthly_limit"`
	PriceCents   int    `db:"price_cents" json:"price_cents"`
	Offered      bool   `db:"offered" json:"offered"`
}

// denmaCenterPlan is a center's plan, its count this month, and the plans offered.
type denmaCenterPlan struct {
	Plan        *denmaPlan          `json:"plan"` // nil: none, no monthly limit
	NextPlan    *denmaPlan          `json:"next_plan"`
	NextFrom    null.Time           `json:"next_from"`
	WaivedUntil null.Time           `json:"waived_until"`
	Gifted      int                 `json:"gifted"` // e-mails given this month, on top of the plan
	Currency    string              `json:"currency"`
	Month       denmamonthly.Status `json:"month"`
	Offered     []denmaPlan         `json:"offered"`
}

// Pct is the share of the limit sent, 0-100.
func (p denmaCenterPlan) Pct() int {
	if p.Month.Limit <= 0 {
		return 0
	}
	return min(p.Month.Sent*100/p.Month.Limit, 100)
}

// denmaCenterPlan reads the center's plan; Plan is nil without one or outside multi-center.
func (a *App) denmaCenterPlan() (denmaCenterPlan, error) {
	out := denmaCenterPlan{Month: a.denmaMonthStatus(), Offered: []denmaPlan{}}
	if denmaMonthCounter(a.ko) == nil {
		return out, nil
	}
	db := denmaBillingDB
	cfg, err := denmaGetBillingConfig(db)
	if err != nil {
		return out, err
	}
	out.Currency = cfg.Currency
	var row struct {
		PlanID      null.Int  `db:"plan_id"`
		NextID      null.Int  `db:"next_plan_id"`
		NextFrom    null.Time `db:"next_from"`
		WaivedUntil null.Time `db:"waived_until"`
	}
	err = db.Get(&row, `SELECT COALESCE(cp.plan_id, CASE WHEN c.status = 'enabled' THEN b.default_plan_id END) AS plan_id,
			cp.next_plan_id, cp.next_from, cp.waived_until
		FROM denma.centers c LEFT JOIN denma.center_plans cp ON cp.center_id = c.id CROSS JOIN denma.billing_config b
		WHERE c.slug = $1`, a.ko.String("denma.center"))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	var plans []denmaPlan
	if err := db.Select(&plans, `SELECT id, name, monthly_limit, price_cents, offered FROM denma.plans ORDER BY monthly_limit, name`); err != nil {
		return out, err
	}
	for i := range plans {
		p := plans[i]
		if p.Offered {
			out.Offered = append(out.Offered, p)
		}
		if row.PlanID.Valid && p.ID == row.PlanID.Int {
			out.Plan = &p
		}
		if row.NextID.Valid && p.ID == row.NextID.Int {
			out.NextPlan = &p
		}
	}
	if out.Plan != nil {
		out.NextFrom, out.WaivedUntil = row.NextFrom, row.WaivedUntil
		if err := db.Get(&out.Gifted, `SELECT COALESCE((SELECT gifted FROM denma.center_months WHERE center = $1 AND month = $2), 0)`,
			a.ko.String("denma.center"), out.Month.Month.Format("2006-01-02")); err != nil {
			return out, err
		}
	}
	return out, nil
}

// ---- The hub's Billing page ----

// initDenmaBillingHandlers registers the Billing page (the hub's only).
func initDenmaBillingHandlers(g *echo.Group, a *App) {
	g.GET(path.Join(uriAdmin, "/billing"), a.ViewDenmaBilling)
}

// initDenmaBillingAPIHandlers registers the Billing page's API.
func initDenmaBillingAPIHandlers(g *echo.Group, a *App) {
	g.GET("/api/denma/billing", a.DenmaGetBilling)
	g.PUT("/api/denma/billing/config", a.DenmaSaveBillingConfig)
	g.POST("/api/denma/billing/plans", a.DenmaCreatePlan)
	g.PUT("/api/denma/billing/plans/:id", a.DenmaUpdatePlan)
	g.DELETE("/api/denma/billing/plans/:id", a.DenmaDeletePlan)
	g.PUT("/api/denma/billing/centers/:slug", a.DenmaSetCenterPlan)
	g.PUT("/api/denma/billing/centers/:slug/gift", a.DenmaGiftCenter)
	g.GET("/api/denma/billing/report", a.DenmaBillingReport)
}

// denmaHubPlan is a plan on the Billing page, with how many centers are on it.
type denmaHubPlan struct {
	denmaPlan
	Centers int `db:"centers" json:"centers"`
	Next    int `db:"next" json:"next"` // centers moving to it next month
}

// denmaBillingCenter is a center on the Billing page.
type denmaBillingCenter struct {
	Slug        string    `db:"slug" json:"slug"`
	Name        string    `db:"name" json:"name"`
	Status      string    `db:"status" json:"status"`
	PlanID      int       `db:"plan_id" json:"plan_id"`       // its plan, its own or the default; 0: none
	OnDefault   bool      `db:"on_default" json:"on_default"` // the default plan, not its own
	NextPlanID  int       `db:"next_plan_id" json:"next_plan_id"`
	NextFrom    null.Time `db:"next_from" json:"next_from"`
	WaivedUntil null.Time `db:"waived_until" json:"waived_until"`
	Sent        int       `db:"sent" json:"sent"`
	Limit       int       `db:"monthly_limit" json:"monthly_limit"` // the plan's
	Gifted      int       `db:"gifted" json:"gifted"`               // e-mails given this month, on top
}

// denmaBillingState is everything the Billing page shows.
type denmaBillingState struct {
	Config  denmaBillingConfig   `json:"config"`
	Month   string               `json:"month"` // YYYY-MM
	Resets  time.Time            `json:"resets_at"`
	Plans   []denmaHubPlan       `json:"plans"`
	Centers []denmaBillingCenter `json:"centers"`
	Months  []string             `json:"months"` // with a report, newest first
	Zones   []string             `json:"zones"`
}

func (d *denmaCenters) billingState() (denmaBillingState, error) {
	db := d.base.db
	denmaMonthly.Save()
	month := denmaMonthly.Month()
	s := denmaBillingState{Month: month.Format("2006-01"), Resets: month.AddDate(0, 1, 0), Plans: []denmaHubPlan{},
		Centers: []denmaBillingCenter{}, Months: []string{}, Zones: denmaBillingZones}
	var err error
	if s.Config, err = denmaGetBillingConfig(db); err != nil {
		return s, err
	}
	if err := db.Select(&s.Plans, `SELECT pl.id, pl.name, pl.monthly_limit, pl.price_cents, pl.offered,
			(SELECT COUNT(*) `+denmaEffectivePlanSQL+` WHERE p.id = pl.id) AS centers,
			(SELECT COUNT(*) FROM denma.center_plans cp WHERE cp.next_plan_id = pl.id) AS next
		FROM denma.plans pl ORDER BY pl.monthly_limit, pl.name`); err != nil {
		return s, err
	}
	if err := db.Select(&s.Centers, `SELECT c.slug, c.name, c.status, COALESCE(p.id, 0) AS plan_id,
			cp.plan_id IS NULL AND p.id IS NOT NULL AS on_default,
			COALESCE(cp.next_plan_id, 0) AS next_plan_id, cp.next_from, cp.waived_until,
			GREATEST(COALESCE(m.sent, 0), 0) AS sent, COALESCE(p.monthly_limit, 0) AS monthly_limit, COALESCE(m.gifted, 0) AS gifted
		FROM denma.centers c
		LEFT JOIN denma.center_plans cp ON cp.center_id = c.id
		LEFT JOIN denma.plans p ON p.id = COALESCE(cp.plan_id, CASE WHEN c.status = 'enabled' THEN (SELECT default_plan_id FROM denma.billing_config) END)
		LEFT JOIN denma.center_months m ON m.center = c.slug AND m.month = $1
		ORDER BY LOWER(c.name)`, month.Format("2006-01-02")); err != nil {
		return s, err
	}
	if err := db.Select(&s.Months, `SELECT DISTINCT TO_CHAR(month, 'YYYY-MM') AS m FROM denma.center_months
		WHERE month <= $1 ORDER BY m DESC LIMIT 60`, month.Format("2006-01-02")); err != nil {
		return s, err
	}
	if len(s.Months) == 0 || s.Months[0] != s.Month {
		s.Months = append([]string{s.Month}, s.Months...)
	}
	return s, nil
}

// denmaBillingZones are the time zones offered for billing months.
var denmaBillingZones = []string{
	"America/St_Johns", "America/Halifax", "America/Toronto", "America/Winnipeg", "America/Regina", "America/Edmonton",
	"America/Vancouver", "America/New_York", "America/Chicago", "America/Denver", "America/Los_Angeles",
	"Europe/London", "Europe/Paris", "Europe/Berlin", "UTC",
}

// denmaBillingView is the Billing page.
type denmaBillingView struct {
	adminView
	State denmaBillingState
}

// ViewDenmaBilling renders the hub's Billing page (views/denma-billing.html).
func (a *App) ViewDenmaBilling(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	s, err := d.billingState()
	if err != nil {
		return denmaInternal(err)
	}
	return c.Render(http.StatusOK, "admin-denma-billing", denmaBillingView{adminView: newAdminView(c, "Billing", "", "denma.billing"), State: s})
}

// DenmaGetBilling returns the Billing page's state.
func (a *App) DenmaGetBilling(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	s, err := d.billingState()
	if err != nil {
		return denmaInternal(err)
	}
	return c.JSON(http.StatusOK, okResp{s})
}

// DenmaSaveBillingConfig sets the currency and the time zone months begin in.
func (a *App) DenmaSaveBillingConfig(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	var f struct {
		denmaBillingConfig
		DefaultPlanID *int `json:"default_plan_id"` // absent: unchanged
	}
	if err := c.Bind(&f); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	f.Currency = strings.ToUpper(strings.TrimSpace(f.Currency))
	if !strHasLen(f.Currency, 1, 10) {
		return echo.NewHTTPError(http.StatusBadRequest, "Give the currency, such as CAD.")
	}
	loc, err := time.LoadLocation(f.TimeZone)
	if f.TimeZone == "" || err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Choose a time zone.")
	}
	def := -1
	if f.DefaultPlanID != nil {
		def = *f.DefaultPlanID
		var ok bool
		if err := d.base.db.Get(&ok, `SELECT EXISTS (SELECT 1 FROM denma.plans WHERE id = $1)`, def); err != nil {
			return denmaInternal(err)
		}
		if def != 0 && !ok {
			return echo.NewHTTPError(http.StatusBadRequest, "No such plan.")
		}
	}
	if _, err := d.base.db.Exec(`UPDATE denma.billing_config SET currency = $1, time_zone = $2,
		default_plan_id = CASE WHEN $3 < 0 THEN default_plan_id ELSE NULLIF($3, 0) END`, f.Currency, f.TimeZone, def); err != nil {
		return denmaInternal(err)
	}
	denmaMonthly.SetLocation(loc)
	if err := denmaBillingSync(d.base.db); err != nil {
		return denmaInternal(err)
	}
	return a.DenmaGetBilling(c)
}

// denmaPlanForm is a plan as the Billing page sends it.
type denmaPlanForm struct {
	Name         string `json:"name"`
	MonthlyLimit int    `json:"monthly_limit"`
	PriceCents   int    `json:"price_cents"`
	Offered      bool   `json:"offered"`
}

func checkPlanForm(c echo.Context) (denmaPlanForm, error) {
	var f denmaPlanForm
	if err := c.Bind(&f); err != nil {
		return f, echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if f.Name = strings.TrimSpace(f.Name); !strHasLen(f.Name, 1, 100) {
		return f, echo.NewHTTPError(http.StatusBadRequest, "Give the plan a name, up to 100 characters.")
	}
	if f.MonthlyLimit < 0 || f.MonthlyLimit > denmaPlanMaxLimit {
		return f, echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("A plan's e-mails a month are from 0 to %s.", denmaThousands(denmaPlanMaxLimit)))
	}
	if f.PriceCents < 0 || f.PriceCents > denmaPlanMaxCents {
		return f, echo.NewHTTPError(http.StatusBadRequest, "The price can't be less than 0.")
	}
	return f, nil
}

// denmaPlanSaveErr says why a plan couldn't be saved.
func denmaPlanSaveErr(err error) error {
	if strings.Contains(err.Error(), "plans_name_key") {
		return echo.NewHTTPError(http.StatusBadRequest, "Another plan has this name.")
	}
	return denmaInternal(err)
}

// DenmaCreatePlan adds a plan.
func (a *App) DenmaCreatePlan(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	f, err := checkPlanForm(c)
	if err != nil {
		return err
	}
	if _, err := d.base.db.Exec(`INSERT INTO denma.plans (name, monthly_limit, price_cents, offered) VALUES ($1, $2, $3, $4)`,
		f.Name, f.MonthlyLimit, f.PriceCents, f.Offered); err != nil {
		return denmaPlanSaveErr(err)
	}
	return a.DenmaGetBilling(c)
}

// DenmaUpdatePlan changes a plan; centers on it have its new limit at once.
func (a *App) DenmaUpdatePlan(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	id, _ := strconv.Atoi(c.Param("id"))
	f, err := checkPlanForm(c)
	if err != nil {
		return err
	}
	res, err := d.base.db.Exec(`UPDATE denma.plans SET name = $2, monthly_limit = $3, price_cents = $4, offered = $5, updated_at = NOW()
		WHERE id = $1`, id, f.Name, f.MonthlyLimit, f.PriceCents, f.Offered)
	if err != nil {
		return denmaPlanSaveErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return echo.NewHTTPError(http.StatusNotFound, "No such plan.")
	}
	if err := denmaBillingSync(d.base.db); err != nil {
		return denmaInternal(err)
	}
	return a.DenmaGetBilling(c)
}

// DenmaDeletePlan deletes a plan no center is on or moving to.
func (a *App) DenmaDeletePlan(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	id, _ := strconv.Atoi(c.Param("id"))
	var n int
	if err := d.base.db.Get(&n, `SELECT COUNT(*) FROM denma.billing_config WHERE default_plan_id = $1`, id); err != nil {
		return denmaInternal(err)
	}
	if n > 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "It's the default plan. Choose another default first.")
	}
	if err := d.base.db.Get(&n, `SELECT COUNT(*) FROM denma.center_plans WHERE plan_id = $1 OR next_plan_id = $1`, id); err != nil {
		return denmaInternal(err)
	}
	if n > 0 {
		return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("%d %s on this plan or moving to it. Move them to another first.", n, denmaPlural(n, "center is", "centers are")))
	}
	res, err := d.base.db.Exec(`DELETE FROM denma.plans WHERE id = $1`, id)
	if err != nil {
		return denmaInternal(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return echo.NewHTTPError(http.StatusNotFound, "No such plan.")
	}
	return a.DenmaGetBilling(c)
}

// denmaPlural is one or many, by n.
func denmaPlural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// denmaCenterPlanForm is a center's plan as the Billing page sends it.
type denmaCenterPlanForm struct {
	PlanID      int    `json:"plan_id"` // 0: the default plan (none without one)
	Now         bool   `json:"now"`     // a smaller plan at once, not from next month
	WaivedUntil string `json:"waived_until"`
}

// DenmaSetCenterPlan sets a center's plan: a larger one, or the default, at once; a smaller one from next month.
func (a *App) DenmaSetCenterPlan(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	db := d.base.db
	var f denmaCenterPlanForm
	if err := c.Bind(&f); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	var centerID int
	if err := db.Get(&centerID, `SELECT id FROM denma.centers WHERE slug = $1`, c.Param("slug")); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return echo.NewHTTPError(http.StatusNotFound, "No such center.")
		}
		return denmaInternal(err)
	}
	var waived null.Time
	if f.WaivedUntil != "" {
		t, err := time.Parse("2006-01-02", f.WaivedUntil)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "Give the date the fee is waived until as YYYY-MM-DD.")
		}
		waived = null.TimeFrom(t)
	}
	if _, err := denmaChangePlan(db, centerID, f.PlanID, f.Now); err != nil {
		return err
	}
	if _, err := db.Exec(`INSERT INTO denma.center_plans (center_id, waived_until) VALUES ($1, $2)
		ON CONFLICT (center_id) DO UPDATE SET waived_until = $2`, centerID, waived); err != nil {
		return denmaInternal(err)
	}
	if err := denmaBillingSync(db); err != nil {
		return denmaInternal(err)
	}
	return a.DenmaGetBilling(c)
}

// denmaChangePlan moves a center to a plan (0: the default), returning when it applies (zero: at once).
func denmaChangePlan(db *sqlx.DB, centerID, planID int, now bool) (time.Time, error) {
	var nw struct {
		Limit int `db:"monthly_limit"`
		Price int `db:"price_cents"`
	}
	if planID != 0 {
		if err := db.Get(&nw, `SELECT monthly_limit, price_cents FROM denma.plans WHERE id = $1`, planID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return time.Time{}, echo.NewHTTPError(http.StatusBadRequest, "No such plan.")
			}
			return time.Time{}, denmaInternal(err)
		}
	}
	cur := struct {
		ID    int `db:"id"`
		Limit int `db:"monthly_limit"`
		Price int `db:"price_cents"`
	}{Limit: -1}
	if err := db.Get(&cur, `SELECT p.id, p.monthly_limit, p.price_cents `+denmaEffectivePlanSQL+` WHERE c.id = $1`, centerID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, denmaInternal(err)
	}
	// Its own plan, or the default it's on: a move due is called off, and it stays as it is.
	if planID != 0 && planID == cur.ID {
		if _, err := db.Exec(`UPDATE denma.center_plans SET next_plan_id = NULL, next_from = NULL, updated_at = NOW() WHERE center_id = $1`, centerID); err != nil {
			return time.Time{}, denmaInternal(err)
		}
		return time.Time{}, nil
	}
	// A larger plan, the default, or the first applies at once; a smaller or cheaper one from next month.
	larger := nw.Limit > cur.Limit || (nw.Limit == cur.Limit && nw.Price >= cur.Price)
	if planID == 0 || cur.Limit < 0 || larger || now {
		if _, err := db.Exec(`INSERT INTO denma.center_plans (center_id, plan_id) VALUES ($1, NULLIF($2, 0))
			ON CONFLICT (center_id) DO UPDATE SET plan_id = EXCLUDED.plan_id, next_plan_id = NULL, next_from = NULL, updated_at = NOW()`,
			centerID, planID); err != nil {
			return time.Time{}, denmaInternal(err)
		}
		return time.Time{}, nil
	}
	next := denmaMonthly.Month().AddDate(0, 1, 0)
	if _, err := db.Exec(`INSERT INTO denma.center_plans (center_id, next_plan_id, next_from) VALUES ($1, $2, $3)
		ON CONFLICT (center_id) DO UPDATE SET next_plan_id = $2, next_from = $3, updated_at = NOW()`,
		centerID, planID, next.Format("2006-01-02")); err != nil {
		return time.Time{}, denmaInternal(err)
	}
	return next, nil
}

// DenmaChooseCenterPlan moves the center to one of the plans offered, by the same rules; the superadmins are told.
func (a *App) DenmaChooseCenterPlan(c echo.Context) error {
	if err := a.inCenter(); err != nil {
		return err
	}
	if denmaMonthCounter(a.ko) == nil {
		return echo.NewHTTPError(http.StatusNotFound, "Not found.")
	}
	var f struct {
		PlanID int `json:"plan_id"`
	}
	if err := c.Bind(&f); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	db := denmaBillingDB
	var p denmaPlan
	if err := db.Get(&p, `SELECT id, name, monthly_limit, price_cents, offered FROM denma.plans WHERE id = $1 AND offered`, f.PlanID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return echo.NewHTTPError(http.StatusBadRequest, "Choose one of the plans offered.")
		}
		return denmaInternal(err)
	}
	slug := a.ko.String("denma.center")
	var centerID int
	if err := db.Get(&centerID, `SELECT id FROM denma.centers WHERE slug = $1`, slug); err != nil {
		return denmaInternal(err)
	}
	from, err := denmaChangePlan(db, centerID, p.ID, false)
	if err != nil {
		return err
	}
	if err := denmaBillingSync(db); err != nil {
		return denmaInternal(err)
	}
	when := "at once"
	if !from.IsZero() {
		when = "from " + from.Format("January 2")
	}
	if hub := denmaHub.current(); hub != nil && hub.notifs != nil {
		name := a.ko.String("app.site_name")
		data := map[string]any{"Center": name, "Plan": p.Name, "Limit": denmaThousands(p.MonthlyLimit),
			"Price": denmaMoney(p.PriceCents, denmaBillingCurrency()), "When": when,
			"URL": strings.TrimSuffix(hub.urlCfg.RootURL, "/") + "/admin/billing"}
		if err := hub.notifs.NotifySystem("A center chose a plan: "+name, "denma-plan-chosen", data, nil); err != nil {
			lo.Printf("denma: error telling the superadmins of center %s's plan: %v", slug, err)
		}
	}
	out, err := a.denmaCenterPlan()
	if err != nil {
		return denmaInternal(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// denmaMoney writes cents with the currency, such as "15.00 CAD".
func denmaMoney(cents int, currency string) string {
	return strings.TrimSpace(fmt.Sprintf("%d.%02d %s", cents/100, cents%100, currency))
}

// denmaBillingCurrency is the billing's currency ("" if it can't be read).
func denmaBillingCurrency() string {
	cfg, err := denmaGetBillingConfig(denmaBillingDB)
	if err != nil {
		return ""
	}
	return cfg.Currency
}

// DenmaGiftCenter sets the e-mails given to a center this month, on top of its plan; they end with the month.
func (a *App) DenmaGiftCenter(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	var f struct {
		Gifted int `json:"gifted"`
	}
	if err := c.Bind(&f); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if f.Gifted < 0 || f.Gifted > denmaPlanMaxLimit {
		return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("Give from 0 to %s e-mails.", denmaThousands(denmaPlanMaxLimit)))
	}
	db := d.base.db
	var ok bool
	if err := db.Get(&ok, `SELECT EXISTS (SELECT 1 FROM denma.centers WHERE slug = $1)`, c.Param("slug")); err != nil {
		return denmaInternal(err)
	}
	if !ok {
		return echo.NewHTTPError(http.StatusNotFound, "No such center.")
	}
	if err := db.Get(&ok, `SELECT EXISTS (SELECT 1 `+denmaEffectivePlanSQL+` WHERE c.slug = $1)`, c.Param("slug")); err != nil {
		return denmaInternal(err)
	}
	if !ok && f.Gifted > 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "The center has no plan: it has no monthly limit to add to.")
	}
	denmaMonthly.Save()
	if _, err := db.Exec(`INSERT INTO denma.center_months AS m (center, month, gifted) VALUES ($1, $2, $3)
		ON CONFLICT (center, month) DO UPDATE SET gifted = $3, told = CASE WHEN $3 > m.gifted THEN 0 ELSE m.told END`,
		c.Param("slug"), denmaMonthly.Month().Format("2006-01-02"), f.Gifted); err != nil {
		return denmaInternal(err)
	}
	if err := denmaBillingSync(db); err != nil {
		return denmaInternal(err)
	}
	return a.DenmaGetBilling(c)
}

// denmaReportRow is a center's month on the report.
type denmaReportRow struct {
	Center       string `db:"center" json:"center"`
	Name         string `db:"name" json:"name"`
	Plan         string `db:"plan_name" json:"plan"`
	MonthlyLimit int    `db:"monthly_limit" json:"monthly_limit"`
	Gifted       int    `db:"gifted" json:"gifted"`
	Sent         int    `db:"sent" json:"sent"`
	PriceCents   int    `db:"price_cents" json:"price_cents"`
	Waived       bool   `db:"waived" json:"waived"`
	FeeCents     int    `db:"fee_cents" json:"fee_cents"`
}

// DenmaBillingReport lists a month's plans, e-mails sent and fees, by center; as CSV with format=csv.
func (a *App) DenmaBillingReport(c echo.Context) error {
	d, err := a.hub(c)
	if err != nil {
		return err
	}
	month, err := time.Parse("2006-01", c.QueryParam("month"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Give the month as YYYY-MM.")
	}
	denmaMonthly.Save()
	cfg, err := denmaGetBillingConfig(d.base.db)
	if err != nil {
		return denmaInternal(err)
	}
	rows := []denmaReportRow{}
	if err := d.base.db.Select(&rows, `SELECT m.center, COALESCE(c.name, m.center) AS name, m.plan_name, m.monthly_limit, m.gifted, GREATEST(m.sent, 0) AS sent,
			m.price_cents, m.waived, CASE WHEN m.waived THEN 0 ELSE m.price_cents END AS fee_cents
		FROM denma.center_months m LEFT JOIN denma.centers c ON c.slug = m.center
		WHERE m.month = $1 AND (m.plan_id IS NOT NULL OR m.sent > 0 OR m.gifted > 0)
		ORDER BY LOWER(COALESCE(c.name, m.center))`, month.Format("2006-01-02")); err != nil {
		return denmaInternal(err)
	}
	total := 0
	for _, r := range rows {
		total += r.FeeCents
	}
	if c.QueryParam("format") != "csv" {
		return c.JSON(http.StatusOK, okResp{struct {
			Month      string           `json:"month"`
			Currency   string           `json:"currency"`
			Rows       []denmaReportRow `json:"rows"`
			TotalCents int              `json:"total_cents"`
		}{month.Format("2006-01"), cfg.Currency, rows, total}})
	}
	var b bytes.Buffer
	w := denmaCSV(csv.NewWriter(&b)) // cmd/denma_csv.go
	_ = w.Write([]string{"center", "name", "plan", "monthly_limit", "gifted", "sent", "price", "waived", "fee", "currency"})
	money := func(cents int) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }
	for _, r := range rows {
		_ = w.Write([]string{r.Center, r.Name, r.Plan, strconv.Itoa(r.MonthlyLimit), strconv.Itoa(r.Gifted), strconv.Itoa(r.Sent),
			money(r.PriceCents), strconv.FormatBool(r.Waived), money(r.FeeCents), cfg.Currency})
	}
	w.Flush()
	c.Response().Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="billing-%s.csv"`, month.Format("2006-01")))
	return c.Blob(http.StatusOK, "text/csv; charset=utf-8", b.Bytes())
}
