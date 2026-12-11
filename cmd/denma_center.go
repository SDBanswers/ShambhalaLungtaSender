package main

// denma: a center's Config pages, General and Webhooks, for users with center:manage.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"path"
	"strings"

	"github.com/knadh/koanf/v2"
	"github.com/knadh/listmonk/internal/auth"
	"github.com/labstack/echo/v4"
	"github.com/lib/pq"
)

const denmaCenterPerm = "center:manage"

// denmaCenterFields are the settings on the Config page, all a center's own.
var denmaCenterFields = []string{
	"app.site_name", "app.logo_url", "app.favicon_url", "app.lang",
	"app.from_email", "app.notify_emails",
	// The features (cmd/denma_features.go).
	"denma.unsubscribe_everywhere", "denma.plain_text_auto", "denma.utm_domains",
	"denma.daily_cap",                     // superadmins only (cmd/denma_daily.go)
	"denma.reply_to",                      // cmd/denma_reply_to.go
	"denma.timezone", "denma.send_window", // cmd/denma_sendwindow.go
	"denma.postal_address",                 // cmd/denma_address.go
	"denma.website", "denma.contact_email", // cmd/denma_footer.go
	"denma.attachment_max_mb", // cmd/denma_attachlimit.go
}

// denmaPermissions adds our permissions to listmonk's, and drops subscribers:sql_query.
func denmaPermissions(raw []byte, ko *koanf.Koanf) []byte {
	var groups []map[string]any
	if err := json.Unmarshal(raw, &groups); err != nil {
		return raw
	}
	for _, g := range groups {
		p, ok := g["permissions"].([]any)
		if !ok {
			continue
		}
		switch {
		case g["group"] == "subscribers":
			keep := p[:0]
			for _, x := range p {
				if x != "subscribers:sql_query" {
					keep = append(keep, x)
				}
			}
			g["permissions"] = keep
		case g["group"] == "campaigns":
			g["permissions"] = append(p, denmaAutoGet, denmaAutoManage)
		case g["group"] == "settings" && ko.Bool("denma.multi_center"):
			g["permissions"] = append(p, denmaCenterPerm)
		}
	}
	out, err := json.Marshal(groups)
	if err != nil {
		return raw
	}
	return out
}

// initDenmaCenterHandlers registers the Config pages and their API.
func initDenmaCenterHandlers(g *echo.Group, a *App) {
	g.GET(path.Join(uriAdmin, "/center"), a.ViewDenmaCenter)
	g.GET(path.Join(uriAdmin, "/center/webhooks"), a.ViewDenmaWebhooks)
	initDenmaAPIAdminHandlers(g, a) // cmd/denma_api.go
	initDenmaMCPAdminHandlers(g, a) // cmd/denma_mcp.go
}

func initDenmaCenterAPIHandlers(g *echo.Group, a *App) {
	g.PUT("/api/denma/center", a.auth.Perm(a.DenmaUpdateCenter, denmaCenterPerm))
	g.PUT("/api/denma/center/plan", a.auth.Perm(a.DenmaChooseCenterPlan, denmaCenterPerm)) // cmd/denma_billing.go
}

// denmaCenterForm is the Config page's form.
type denmaCenterForm struct {
	SiteName     string   `json:"site_name"`
	LogoURL      string   `json:"logo_url"`
	FaviconURL   string   `json:"favicon_url"`
	Lang         string   `json:"lang"`
	FromEmail    string   `json:"from_email"`
	ReplyTo      string   `json:"reply_to"` // cmd/denma_reply_to.go
	NotifyEmails []string `json:"notify_emails"`

	// The features (cmd/denma_features.go).
	UnsubscribeEverywhere bool     `json:"unsubscribe_everywhere"`
	PlainTextAuto         bool     `json:"plain_text_auto"`
	UTMDomains            []string `json:"utm_domains"`

	DailyCap int `json:"daily_cap"` // superadmins only (cmd/denma_daily.go)

	TimeZone   string          `json:"time_zone"`   // cmd/denma_sendwindow.go
	SendWindow denmaSendWindow `json:"send_window"` // its sending hours

	PostalAddress string `json:"postal_address"` // cmd/denma_address.go
	Website       string `json:"website"`        // cmd/denma_footer.go
	ContactEmail  string `json:"contact_email"`

	AttachmentMaxMB *int `json:"attachment_max_mb"` // cmd/denma_attachlimit.go; left out, it stays
}

var denmaFormKeys = map[string]string{
	"site_name": "app.site_name", "logo_url": "app.logo_url", "favicon_url": "app.favicon_url",
	"lang": "app.lang", "from_email": "app.from_email", "notify_emails": "app.notify_emails",
	"unsubscribe_everywhere": "denma.unsubscribe_everywhere", "plain_text_auto": "denma.plain_text_auto",
	"utm_domains": "denma.utm_domains", "daily_cap": "denma.daily_cap", "reply_to": "denma.reply_to",
	"time_zone": "denma.timezone", "send_window": "denma.send_window", "postal_address": "denma.postal_address",
	"website": "denma.website", "contact_email": "denma.contact_email",
	"attachment_max_mb": "denma.attachment_max_mb",
}

type denmaCenterView struct {
	adminView
	Form    denmaCenterForm
	Address string
	Langs   []i18nLang
	Super   bool // a superadmin

	// The center's sending domains (cmd/denma_domains.go), and whether the hub checks senders.
	Domains   []denmaCenterDomain
	DomainsOn bool

	Sending denmaCapStatus  // against its daily cap (cmd/denma_daily.go)
	Plan    denmaCenterPlan // its plan and this month's count (cmd/denma_billing.go)

	// Its templates that lack some of the footer (cmd/denma_footer.go).
	FooterTemplates []denmaFooterTemplate

	// The default visual template's name, and the center's design (cmd/denma_design.go).
	VisualTemplate string
	Design         int
}

// denmaWebhooksView is Config -> Webhooks: the sign-up webhooks and their lists.
type denmaWebhooksView struct {
	adminView
	SignupHooks []denmaSignupHook
	SignupLists []denmaOption // the center's lists, but API campaigns'
	PerHour     int           // a new Form webhook's sign-ups an hour
	MaxPerHour  int
	Super       bool               // a superadmin, who can make Server webhooks
	Shared      []denmaSharedOffer // shared Server webhooks not on here (cmd/denma_hubsignup.go)
	ServerURL   string             // Server webhooks' address
	Spec        json.RawMessage    // the OpenAPI description (cmd/denma_signup_openapi.go)
}

// denmaOption is a list or template to choose.
type denmaOption struct {
	ID    int    `db:"id" json:"id"`
	Name  string `db:"name" json:"name"`
	Optin string `db:"optin" json:"optin,omitempty"`
}

// inCenter returns an error unless the App is a center in multi-center mode.
func (a *App) inCenter() error {
	if denmaHub == nil || a.ko.String("denma.center") == "" {
		return echo.NewHTTPError(http.StatusNotFound, "not found")
	}
	return nil
}

// centerForm reads the Config page's settings from the center's database.
func (a *App) centerForm() (denmaCenterForm, error) {
	var rows []struct {
		Key   string          `db:"key"`
		Value json.RawMessage `db:"value"`
	}
	if err := a.db.Select(&rows, `SELECT key, value FROM settings WHERE key = ANY($1)`, pq.Array(denmaCenterFields)); err != nil {
		return denmaCenterForm{}, err
	}
	m := map[string]json.RawMessage{}
	for _, r := range rows {
		m[r.Key] = r.Value
	}
	obj := map[string]json.RawMessage{}
	for f, k := range denmaFormKeys {
		if v, ok := m[k]; ok {
			obj[f] = v
		}
	}
	b, _ := json.Marshal(obj)
	var out denmaCenterForm
	err := json.Unmarshal(b, &out)
	if out.NotifyEmails == nil {
		out.NotifyEmails = []string{}
	}
	if out.UTMDomains == nil {
		out.UTMDomains = []string{}
	}
	return out, err
}

// centerView starts a Config page's view, for those who can use it.
func (a *App) centerView(c echo.Context, title, pageID string) (adminView, error) {
	if err := a.inCenter(); err != nil {
		return adminView{}, err
	}
	v := newAdminView(c, title, "", pageID)
	if !v.Can(denmaCenterPerm) {
		return v, echo.NewHTTPError(http.StatusForbidden, a.i18n.Ts("globals.messages.permissionDenied", "name", denmaCenterPerm))
	}
	return v, nil
}

// ViewDenmaCenter renders Config -> General.
func (a *App) ViewDenmaCenter(c echo.Context) error {
	v, err := a.centerView(c, "General", "config.general")
	if err != nil {
		return err
	}
	form, err := a.centerForm()
	if err != nil {
		return denmaInternal(err)
	}
	langs, err := denmaLangList(a.fs)
	if err != nil {
		return denmaInternal(err)
	}
	view := denmaCenterView{adminView: v, Form: form, Address: a.urlCfg.RootURL, Langs: langs,
		Super: v.Profile.UserRole.ID == auth.SuperAdminRoleID, Design: a.denmaDefaultDesignID()}
	if err := a.db.Get(&view.VisualTemplate, `SELECT COALESCE((SELECT name FROM templates WHERE id = $1 AND type = 'campaign_visual'), '')`, a.denmaVisualTemplate()); err != nil {
		return denmaInternal(err)
	}
	if view.Domains, err = a.denmaCenterDomains(); err != nil {
		return denmaInternal(err)
	}
	view.DomainsOn = denmaDomainsOn()
	view.Sending = a.denmaCapStatus()
	if view.Plan, err = a.denmaCenterPlan(); err != nil {
		return denmaInternal(err)
	}
	view.FooterTemplates = a.denmaFooterTemplates()
	return c.Render(http.StatusOK, "admin-denma-center", view)
}

// ViewDenmaWebhooks renders Config -> Webhooks.
func (a *App) ViewDenmaWebhooks(c echo.Context) error {
	v, err := a.centerView(c, "Webhooks", "config.webhooks")
	if err != nil {
		return err
	}
	view := denmaWebhooksView{adminView: v, SignupLists: []denmaOption{}, PerHour: denmaSignupDefaultPerHour,
		MaxPerHour: denmaSignupMaxPerHour, Super: denmaIsSuperadmin(c),
		ServerURL: strings.TrimSuffix(a.urlCfg.RootURL, "/") + "/signup/server"}
	if view.SignupHooks, err = a.signupHooks(); err != nil {
		return denmaInternal(err)
	}
	if view.Shared, err = a.signupSharedOffered(); err != nil {
		return denmaInternal(err)
	}
	if err := a.db.Select(&view.SignupLists, `SELECT id, name, optin::TEXT AS optin FROM lists
		WHERE NOT ($1 = ANY(COALESCE(tags, '{}'))) ORDER BY name`, denmaAPIListTag); err != nil {
		return denmaInternal(err)
	}
	if view.Spec, err = a.signupOpenAPI(); err != nil {
		return denmaInternal(err)
	}
	return c.Render(http.StatusOK, "admin-denma-webhooks", view)
}

// DenmaUpdateCenter saves the Config page and reloads the center.
func (a *App) DenmaUpdateCenter(c echo.Context) error {
	if err := a.inCenter(); err != nil {
		return err
	}
	var f denmaCenterForm
	if err := c.Bind(&f); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	f.SiteName = strings.TrimSpace(f.SiteName)
	f.FromEmail = strings.TrimSpace(f.FromEmail)
	f.LogoURL = strings.TrimSpace(f.LogoURL)
	f.FaviconURL = strings.TrimSpace(f.FaviconURL)

	bad := func(msg string) error { return echo.NewHTTPError(http.StatusBadRequest, msg) }
	if !strHasLen(f.SiteName, 1, 200) {
		return bad("Enter the center's name.")
	}
	var err error
	if f.PostalAddress, err = denmaCheckAddressInput(f.PostalAddress); err != nil { // cmd/denma_address.go
		return bad(err.Error())
	}
	if f.Website, err = denmaCheckWebsiteInput(f.Website); err != nil { // cmd/denma_footer.go
		return bad(err.Error())
	}
	if f.ContactEmail, err = denmaCheckContactEmailInput(f.ContactEmail); err != nil {
		return bad(err.Error())
	}
	if _, err := mail.ParseAddress(f.FromEmail); err != nil {
		return bad(`The sender isn't a valid address. Use name@example.org or "Name" <name@example.org>.`)
	}
	if err := a.denmaCheckSender(f.FromEmail); err != nil { // cmd/denma_domains.go
		return denmaBadRequest(err)
	}
	if f.ReplyTo, err = denmaCheckReplyTo(f.ReplyTo); err != nil { // cmd/denma_reply_to.go
		return bad(err.Error())
	}
	emails := []string{}
	for _, e := range f.NotifyEmails {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		addr, err := a.importer.SanitizeEmail(e)
		if err != nil {
			return bad(fmt.Sprintf("%q isn't a valid e-mail address.", e))
		}
		emails = append(emails, addr)
	}
	if len(emails) > 20 {
		return bad("Use at most 20 admin e-mail addresses.")
	}
	f.NotifyEmails = emails
	for _, u := range []string{f.LogoURL, f.FaviconURL} {
		if u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "/") {
			return bad("The logo and favicon need full addresses (https://...), or none for listmonk's.")
		}
		if len(u) > 2000 {
			return bad("The logo or favicon address is too long.")
		}
	}
	langs, err := denmaLangList(a.fs)
	if err != nil {
		return denmaInternal(err)
	}
	known := false
	for _, l := range langs {
		known = known || l.Code == f.Lang
	}
	if !known {
		return bad("Choose a language from the list.")
	}
	if err := a.denmaCheckFeatures(&f); err != nil {
		return bad(err.Error())
	}
	// Only a superadmin can turn unsubscribe everywhere off or set the daily cap.
	if auth.GetUser(c).UserRole.ID != auth.SuperAdminRoleID {
		cur, err := a.centerForm()
		if err != nil {
			return denmaInternal(err)
		}
		if !f.UnsubscribeEverywhere && cur.UnsubscribeEverywhere {
			return echo.NewHTTPError(http.StatusForbidden, "Only a superadmin can turn off unsubscribing from all lists.")
		}
		f.DailyCap = cur.DailyCap
	}
	if f.DailyCap < 0 || f.DailyCap > denmaMaxDailyCap {
		return bad(fmt.Sprintf("The daily cap has to be from 0 (no cap) to %d.", denmaMaxDailyCap))
	}
	if f.AttachmentMaxMB == nil {
		mb := a.denmaAttachMB()
		f.AttachmentMaxMB = &mb
	}
	if *f.AttachmentMaxMB < 0 || *f.AttachmentMaxMB > denmaAttachCeilingMB {
		return bad(fmt.Sprintf("The attachment limit has to be from 0 (no attachments) to %d MB.", denmaAttachCeilingMB))
	}
	f.TimeZone = strings.TrimSpace(f.TimeZone)
	if err := f.SendWindow.check(f.TimeZone); err != nil { // cmd/denma_sendwindow.go
		return bad(err.Error())
	}
	oldLogo := a.ko.String("app.logo_url")
	// Save each setting.
	b, _ := json.Marshal(f)
	var vals map[string]json.RawMessage
	_ = json.Unmarshal(b, &vals)
	tx, err := a.db.Beginx()
	if err != nil {
		return denmaInternal(err)
	}
	defer tx.Rollback()
	for field, key := range denmaFormKeys {
		if _, err := tx.Exec(`UPDATE settings SET value = $1::jsonb, updated_at = NOW() WHERE key = $2`, string(vals[field]), key); err != nil {
			return denmaInternal(err)
		}
	}
	// The details as they were (cmd/denma_footer.go).
	newContact := denmaContact{Address: f.PostalAddress, Website: f.Website, Email: f.ContactEmail}
	if err := denmaKeepPrevContact(tx, denmaContactOf(a.ko.String("denma.center")), newContact); err != nil {
		return denmaInternal(err)
	}
	if err := tx.Commit(); err != nil {
		return denmaInternal(err)
	}
	a.denmaDesignLogoChanged(oldLogo, f.LogoURL) // cmd/denma_design.go
	// The daily cap applies at once (cmd/denma_daily.go).
	if c := denmaCenterCounter(a.ko); c != nil {
		c.SetLimit(f.DailyCap, 0)
	}
	// The sending hours and the footer's details (cmd/denma_sendwindow.go, cmd/denma_footer.go).
	if slug := a.ko.String("denma.center"); slug != "" {
		w := f.SendWindow
		denmaWindowOf(slug).Store(&w)
		denmaSetContact(slug, newContact)
		denmaPrevContacts.Delete(slug)
	}

	// The hub's list shows the registry's name for centers that aren't running.
	slug := a.ko.String("denma.center")
	if _, err := denmaHub.base.db.Exec(`UPDATE denma.centers SET name = $1 WHERE slug = $2`, f.SiteName, slug); err != nil {
		a.log.Printf("denma: error renaming center %s in the registry: %v", slug, err)
	}

	return c.JSON(http.StatusOK, okResp{map[string]bool{"reloading": a.denmaReloadCenter()}})
}

// denmaReloadCenter reloads the center a is, now or after any campaign sending, and says if now.
func (a *App) denmaReloadCenter() bool {
	ctr := denmaHub.get(a.ko.String("denma.center"))
	if ctr != nil && ctr.app == a && a.denmaSending() {
		a.Lock()
		a.needsRestart = true
		a.Unlock()
		go denmaHub.reloadWhenIdle(ctr)
		return false
	}
	denmaSignalReload(a)
	return true
}
