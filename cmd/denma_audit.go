package main

// denma: the activity log of changes, sign-ins and exports, in the hub and every center (denma.audit_log).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/auth"
	"github.com/labstack/echo/v4"
	"github.com/lib/pq"
)

const denmaAuditSQL = `
	CREATE SCHEMA IF NOT EXISTS denma;
	CREATE TABLE IF NOT EXISTS denma.audit_log (
		id          BIGSERIAL PRIMARY KEY,
		created_at  TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
		center      TEXT NOT NULL DEFAULT '',  -- the center's slug; '' for the hub
		user_id     INT NULL,                  -- in that center (or the hub)
		username    TEXT NOT NULL DEFAULT '',  -- or the one tried, for a sign-in
		user_name   TEXT NOT NULL DEFAULT '',
		superadmin  TEXT NOT NULL DEFAULT '',  -- a superadmin's hub username, in a center
		ip          TEXT NOT NULL DEFAULT '',
		method      TEXT NOT NULL,
		path        TEXT NOT NULL,
		route       TEXT NOT NULL DEFAULT '',
		target      TEXT NOT NULL DEFAULT '',  -- the :id (or :slug, :key, ...)
		action      TEXT NOT NULL,             -- what happened, in words
		status      INT NOT NULL,
		details     JSONB NOT NULL DEFAULT '{}' -- query, body, files
	);
	CREATE INDEX IF NOT EXISTS audit_log_center ON denma.audit_log (center, id DESC);
	CREATE INDEX IF NOT EXISTS audit_log_created ON denma.audit_log (created_at);`

// denmaInitAudit creates the log (with the registry in multi-center mode).
func denmaInitAudit(db *sqlx.DB) error {
	_, err := db.Exec(denmaAuditSQL)
	return err
}

// Requests that aren't GETs but change nothing, or only a draft or a cropped copy.
var denmaAuditSkip = regexp.MustCompile(`/preview|^POST /api/campaigns/:id/(text|content)$|^POST /admin/subscribers|^POST /api/denma/editing/|^POST /api/denma/active$|^POST /api/denma/media/crop$|^(PUT|DELETE) /api/denma(/hub)?/support/:id/draft$`)

// GETs that are logged.
var denmaAuditGets = map[string]bool{
	"/admin/centers/:slug/open":   true,
	"/admin/centers/:slug/open/*": true,
	"/api/subscribers/export":     true,
	"/api/subscribers/:id/export": true,
}

// Changes on these routes aren't by a signed-in user.
var denmaAuditPublic = regexp.MustCompile(`^/(subscription|webhooks|link|campaign|archive|api/public|auth/oidc|signup/:token)`)

var denmaAuditInit sync.Once

// denmaAudit is the middleware that records changes (initHTTPRouter).
func denmaAudit(a *App) echo.MiddlewareFunc {
	if !a.ko.Bool("denma.multi_center") {
		// One install: no registry to make the log with.
		denmaAuditInit.Do(func() {
			if err := denmaInitAudit(a.db); err != nil {
				a.log.Printf("denma: error creating the activity log: %v", err)
			}
		})
	}

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			req := c.Request()
			route := c.Path()
			key := req.Method + " " + route
			if req.Method == http.MethodGet || req.Method == http.MethodHead || req.Method == http.MethodOptions {
				if !denmaAuditGets[route] {
					return next(c)
				}
			}
			if denmaAuditSkip.MatchString(key) || denmaAuditPublic.MatchString(route) || route == "" {
				return next(c)
			}

			// The body's first denmaAuditMaxBody bytes, put back for the handler.
			var body []byte
			tooLarge := false
			if strings.HasPrefix(req.Header.Get(echo.HeaderContentType), echo.MIMEApplicationJSON) && req.Body != nil &&
				!denmaAuditAPIRoute(route) {
				b, err := io.ReadAll(io.LimitReader(req.Body, denmaAuditMaxBody+1))
				if err != nil {
					return err
				}
				req.Body = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(b), req.Body), req.Body}
				if len(b) <= denmaAuditMaxBody {
					body = b
				} else {
					tooLarge = true
				}
			}

			// The target's name before it changes.
			target, targetName := denmaAuditTarget(a, c, route)

			err := next(c)

			status := c.Response().Status
			if err != nil {
				status = http.StatusInternalServerError
				var he *echo.HTTPError
				if errors.As(err, &he) {
					status = he.Code
				}
			}
			a.denmaAuditWrite(c, route, target, targetName, body, tooLarge, status)
			return err
		}
	}
}

const (
	// denmaAuditMaxBody is the most of a body the log reads.
	denmaAuditMaxBody = 64 << 10
	// denmaMaxBody is the most any request can send.
	denmaMaxBody = 64 << 20
)

// denmaBodyLimit refuses a request body over denmaMaxBody.
func denmaBodyLimit(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		req := c.Request()
		if req.ContentLength > denmaMaxBody {
			return echo.NewHTTPError(http.StatusRequestEntityTooLarge, fmt.Sprintf("The request is over %d MB.", denmaMaxBody>>20))
		}
		if req.Body != nil {
			req.Body = http.MaxBytesReader(c.Response(), req.Body, denmaMaxBody)
		}
		return next(c)
	}
}

// denmaAuditAPIRoute is whether a route is the sending API's or a Server webhook's.
func denmaAuditAPIRoute(route string) bool {
	return route == "/v1" || strings.HasPrefix(route, "/v1/") || route == "/signup/server"
}

// denmaAuditUnauthed is whether a request has no user or key.
func denmaAuditUnauthed(c echo.Context, route string, status int) bool {
	if route == "/signup/server" {
		return signupHookOf(c).ID == 0
	}
	if denmaAuditAPIRoute(route) {
		return apiKeyOf(c).ID == 0
	}
	if u, ok := c.Get(auth.UserHTTPCtxKey).(auth.User); ok && u.ID > 0 {
		return false
	}
	return (status == http.StatusUnauthorized || status == http.StatusForbidden) && strings.HasPrefix(route, "/api/")
}

// denmaAuditTarget is the route's :id (or other parameter) and, for an :id, the thing's name.
func denmaAuditTarget(a *App, c echo.Context, route string) (string, string) {
	names := c.ParamNames()
	if len(names) == 0 {
		return "", ""
	}
	target := c.Param(names[0])
	if denmaSupportRoute(route) {
		return target, "" // a support request by its number (cmd/denma_support.go)
	}
	if names[0] != "id" {
		return target, ""
	}
	q := map[string]string{
		"campaigns":   `SELECT name FROM campaigns WHERE id = $1`,
		"lists":       `SELECT name FROM lists WHERE id = $1`,
		"templates":   `SELECT name FROM templates WHERE id = $1`,
		"subscribers": `SELECT email FROM subscribers WHERE id = $1`,
		"users":       `SELECT username FROM users WHERE id = $1`,
		"media":       `SELECT COALESCE(NULLIF(denma_label, ''), filename) FROM media WHERE id = $1`,
		"roles":       `SELECT name FROM roles WHERE id = $1`,
		"automations": `SELECT name FROM denma_automations WHERE id = $1`,
		"people":      `SELECT username FROM denma.people WHERE id = $1`,
	}[denmaAuditResource(route)]
	id, err := strconv.Atoi(target)
	if q == "" || err != nil {
		return target, ""
	}
	if denmaAuditResource(route) == "people" && a.denmaInCenter() {
		return target, "" // cmd/denma_people.go
	}
	var name string
	_ = a.db.Get(&name, q, id)
	return target, name
}

// denmaSupportRoute is whether a route is a support request's, logged without its subject or text.
func denmaSupportRoute(route string) bool {
	return strings.HasPrefix(route, "/api/denma/support") || strings.HasPrefix(route, "/api/denma/hub/support")
}

// denmaAuditResource is the thing a route is about, such as campaigns or automations.
func denmaAuditResource(route string) string {
	parts := strings.Split(strings.Trim(route, "/"), "/")
	if len(parts) > 1 && parts[0] == "api" {
		parts = parts[1:]
	}
	if len(parts) > 1 && parts[0] == "denma" {
		parts = parts[1:]
	}
	return parts[0]
}

func (a *App) denmaAuditWrite(c echo.Context, route, target, targetName string, body []byte, tooLarge bool, status int) {
	req := c.Request()
	if denmaAuditUnauthed(c, route, status) {
		return
	}
	// About people: without their addresses, names or attributes.
	personal := denmaAuditPersonal(route)
	redact := denmaRedact
	if personal {
		if denmaAuditAboutPerson(route) {
			targetName = ""
		}
		body = denmaRedactPersonalJSON(body)
		redact = func(v any) any { return denmaRedact(denmaRedactPersonal(v)) }
	}

	var (
		uid            *int
		username, name string
		role           int
	)
	details := map[string]any{}
	if u, ok := c.Get(auth.UserHTTPCtxKey).(auth.User); ok && u.ID > 0 {
		uid, username, name, role = &u.ID, u.Username, u.Name, u.UserRole.ID
		// Through an MCP key (cmd/denma_mcp.go): which, and for whom.
		if m, ok := denmaMCPOf(c); ok {
			details["via"] = fmt.Sprintf("MCP key %q", m.KeyName)
			details["mcp_key_id"] = m.KeyID
			if m.Super {
				role = auth.SuperAdminRoleID
			}
		}
	} else if k := apiKeyOf(c); k.ID > 0 {
		// The API: the key and what it did (apiLog), not the body.
		name = fmt.Sprintf("API key %q", k.Name)
		details["key_id"] = k.ID
		if res, _ := c.Get(denmaAPIResultCtx).([]string); len(res) > 0 {
			details["result"] = res
		}
	} else if h := signupHookOf(c); h.ID > 0 {
		// A Server webhook: the webhook and what it did (signupLog).
		name = fmt.Sprintf("Sign-up webhook %q", h.Name)
		details["hook_id"] = h.ID
		if res, _ := c.Get(denmaAPIResultCtx).([]string); len(res) > 0 {
			details["result"] = res
		}
	} else {
		// Signing in, or a password reset: who it was for, by username; never what was typed.
		typed := strings.TrimSpace(c.FormValue("username"))
		if typed == "" {
			typed = strings.TrimSpace(c.FormValue("email"))
		}
		username = a.denmaAuditWho(typed)
	}

	if strings.HasPrefix(route, denmaLoginPath) || strings.HasPrefix(route, "/admin/login") {
		redact = func(v any) any { return denmaRedact(denmaRedactPersonal(denmaWithoutTyped(v))) }
	}
	if q := req.URL.Query(); len(q) > 0 {
		details["query"] = redact(map[string][]string(q))
	}
	if tooLarge {
		details["body"] = fmt.Sprintf("(over %d KB: not recorded)", denmaAuditMaxBody>>10)
	} else if len(body) > 0 {
		var v any
		if json.Unmarshal(body, &v) == nil && (!denmaSupportRoute(route) || strings.HasSuffix(route, "/status")) {
			details["body"] = redact(v)
		}
	} else if req.MultipartForm != nil {
		files := []string{}
		for _, fs := range req.MultipartForm.File {
			for _, f := range fs {
				files = append(files, fmt.Sprintf("%s (%d KB)", f.Filename, f.Size/1024))
				if targetName == "" && !personal && !denmaSupportRoute(route) {
					targetName = f.Filename
				}
			}
		}
		details["files"] = files
		if len(req.MultipartForm.Value) > 0 && !denmaSupportRoute(route) {
			details["form"] = redact(req.MultipartForm.Value)
		}
	} else if req.PostForm != nil && len(req.PostForm) > 0 && !denmaSupportRoute(route) {
		details["form"] = redact(map[string][]string(req.PostForm))
	}
	if loc := c.Response().Header().Get(echo.HeaderLocation); loc != "" {
		details["redirect"] = denmaRedactURL(loc)
	}
	dj, err := json.Marshal(details)
	if err != nil || len(dj) > 64*1024 {
		dj = []byte(`{"note": "too large to record"}`)
	}

	if denmaSupportRoute(route) && req.MultipartForm != nil && req.MultipartForm.Value["close"] != nil {
		body, _ = json.Marshal(map[string]string{"close": req.MultipartForm.Value["close"][0]}) // only whether it was closed
	}
	action := denmaAuditAction(req.Method, route, target, targetName, body, status, c.Response().Header().Get(echo.HeaderLocation))

	center := a.ko.String("denma.center")
	supSQL := `''`
	if denmaHub != nil && center != "" && role == auth.SuperAdminRoleID && uid != nil {
		supSQL = `COALESCE((SELECT hu.username FROM denma.center_superadmins s JOIN denma.centers ce ON ce.id = s.center_id
			JOIN ` + pq.QuoteIdentifier(denmaHub.baseSchema) + `.users hu ON hu.id = s.hub_user_id
			WHERE ce.slug = $1 AND s.center_user_id = $2), '')`
	}
	if _, err := a.db.Exec(`INSERT INTO denma.audit_log (center, user_id, username, user_name, superadmin, ip, method, path, route, target, action, status, details)
		VALUES ($1, $2, $3, $4, `+supSQL+`, $5, $6, $7, $8, $9, $10, $11, $12)`,
		center, uid, username, name, c.RealIP(), req.Method, req.URL.Path, route, target, action, status, string(dj)); err != nil {
		a.log.Printf("denma: error recording %s %s in the activity log: %v", req.Method, req.URL.Path, err)
	}
}

// denmaAuditPersonal is whether a route is about people, recorded without their details.
func denmaAuditPersonal(route string) bool {
	switch denmaAuditResource(route) {
	case "subscribers", "import", "people", "tx":
		return true
	}
	return strings.HasSuffix(route, "/test") || route == "/api/denma/tags/subscribers"
}

// denmaAuditAboutPerson is whether a route's target is a person.
func denmaAuditAboutPerson(route string) bool {
	switch denmaAuditResource(route) {
	case "subscribers", "import", "people":
		return true
	}
	return false
}

// Keys whose values are about a person, left out of denmaAuditPersonal's requests.
var denmaPersonalKey = regexp.MustCompile(`(?i)^(e-?mails?|names?|first_?name|last_?name|attribs|attributes|` +
	`subscribers?|subscriber_e-?mails?|test_e-?mails?|data|query|search)$`)

// denmaAuditWho is the username typed in to sign in or reset a password, or "(unknown)".
func (a *App) denmaAuditWho(typed string) string {
	if typed == "" {
		return ""
	}
	var u string
	q := `SELECT username FROM users WHERE LOWER(username) = LOWER($1) OR LOWER(email) = LOWER($1) LIMIT 1`
	if denmaHub != nil {
		q = `SELECT username FROM (SELECT username, email FROM denma.people UNION ALL SELECT username, email FROM users) x
			WHERE LOWER(username) = LOWER($1) OR LOWER(email) = LOWER($1) LIMIT 1`
	}
	if err := a.db.Get(&u, q, typed); err != nil {
		return "(unknown)"
	}
	return u
}

// denmaRedactURL is an address with its secret query values (tokens) left out.
func denmaRedactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.RawQuery == "" {
		return s
	}
	q := u.Query()
	for k := range q {
		if denmaSecretKey.MatchString(k) {
			q.Set(k, "(not recorded)")
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// reDenmaAddress is an e-mail address in text.
var reDenmaAddress = regexp.MustCompile(`[^\s@"'<>(),;:]+@[^\s@"'<>(),;:]+\.[a-zA-Z]{2,}`)

// denmaRedactPersonal is a request's values without a person's details.
func denmaRedactPersonal(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if denmaPersonalKey.MatchString(k) {
				out[k] = "(not recorded)"
				continue
			}
			out[k] = denmaRedactPersonal(x)
		}
		return out
	case map[string][]string:
		out := make(map[string][]string, len(t))
		for k, x := range t {
			if denmaPersonalKey.MatchString(k) {
				out[k] = []string{"(not recorded)"}
				continue
			}
			vals := make([]string, len(x))
			for i, s := range x {
				vals[i] = reDenmaAddress.ReplaceAllString(s, "(an address)")
			}
			out[k] = vals
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = denmaRedactPersonal(x)
		}
		return out
	case string:
		return reDenmaAddress.ReplaceAllString(t, "(an address)")
	}
	return v
}

// denmaRedactPersonalJSON is a JSON body through denmaRedactPersonal.
func denmaRedactPersonalJSON(body []byte) []byte {
	if len(body) == 0 {
		return body
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return nil
	}
	b, err := json.Marshal(denmaRedactPersonal(v))
	if err != nil {
		return nil
	}
	return b
}

// denmaAuditMaxDays is the most days the hub can keep the log for (0 is for ever).
const denmaAuditMaxDays = 3650

// pruneAuditLog deletes entries older than denma.audit_days, hourly, in batches.
func (d *denmaCenters) pruneAuditLog() {
	time.Sleep(2 * time.Minute)
	for {
		if hub := d.current(); hub != nil {
			if days := hub.ko.Int("denma.audit_days"); days > 0 {
				total := 0
				for {
					res, err := hub.db.Exec(`DELETE FROM denma.audit_log WHERE id IN (SELECT id FROM denma.audit_log
						WHERE created_at < NOW() - make_interval(days => $1) LIMIT 5000)`, days)
					if err != nil {
						lo.Printf("denma: error deleting old activity log entries: %v", err)
						break
					}
					n, _ := res.RowsAffected()
					if total += int(n); n < 5000 {
						break
					}
				}
				if total > 0 {
					lo.Printf("denma: deleted %d activity log entries over %d days old", total, days)
				}
			}
		}
		time.Sleep(time.Hour)
	}
}

// Keys whose values aren't recorded.
var denmaSecretKey = regexp.MustCompile(`(?i)pass|secret|token|otp|totp|api_?key|access_?key|private|^code$|^key$|cookie|session|nonce`)

// denmaWithoutTyped is a sign-in's values without the username or address typed: the entry names the account.
func denmaWithoutTyped(v any) any {
	switch t := v.(type) {
	case map[string][]string:
		out := make(map[string][]string, len(t))
		for k, x := range t {
			if k != "username" && k != "email" {
				out[k] = x
			}
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if k != "username" && k != "email" {
				out[k] = x
			}
		}
		return out
	}
	return v
}

// denmaRedact is a request's values without secrets, with long text and lists cut.
func denmaRedact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if denmaSecretKey.MatchString(k) {
				out[k] = "(not recorded)"
				continue
			}
			out[k] = denmaRedact(x)
		}
		return out
	case map[string][]string:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if denmaSecretKey.MatchString(k) {
				out[k] = "(not recorded)"
				continue
			}
			if len(x) == 1 {
				out[k] = denmaRedact(x[0])
			} else {
				out[k] = denmaRedact(toAnySlice(x))
			}
		}
		return out
	case []any:
		if len(t) > 100 {
			return append(denmaRedact(t[:100]).([]any), fmt.Sprintf("... %d more", len(t)-100))
		}
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = denmaRedact(x)
		}
		return out
	case string:
		if r := []rune(t); len(r) > 300 {
			return string(r[:300]) + fmt.Sprintf("... (%d characters)", len(r))
		}
	}
	return v
}

func toAnySlice(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

// Nouns for the routes' things.
var denmaAuditNouns = map[string]string{
	"campaigns": "campaign", "lists": "list", "subscribers": "subscriber", "templates": "template",
	"media": "media file", "bounces": "bounce", "users": "user", "roles": "role", "settings": "settings",
	"import": "import", "tx": "transactional e-mail", "automations": "automation", "centers": "center",
	"center": "center details", "profile": "own profile", "maintenance": "maintenance",
}

// denmaAuditAction describes a request in words.
func denmaAuditAction(method, route, target, targetName string, body []byte, status int, location string) string {
	var b map[string]any
	_ = json.Unmarshal(body, &b)
	str := func(k string) string {
		if s, ok := b[k].(string); ok {
			return s
		}
		return ""
	}

	// The thing: campaign 12 "October newsletter".
	label := func(noun string) string {
		s := noun
		if target != "" {
			s += " " + target
		}
		n := targetName
		if n == "" {
			for _, k := range []string{"name", "subject", "email", "username"} {
				if n = str(k); n != "" {
					break
				}
			}
		}
		if n != "" {
			s += fmt.Sprintf(" %q", n)
		}
		return s
	}

	switch method + " " + route {
	case "POST /admin/login":
		if status == http.StatusFound && strings.Contains(location, "/login/twofa") {
			return "Signed in with a password (2FA next)"
		}
		if status == http.StatusFound {
			return "Signed in"
		}
		return "Failed to sign in"
	case "POST /admin/login/twofa":
		if status == http.StatusFound && !strings.Contains(location, "/login") {
			return "Signed in (2FA)"
		}
		return "Failed two-factor sign-in"
	case "POST /login": // everyone's (cmd/denma_login.go)
		switch {
		case status != http.StatusFound:
			return "Failed to sign in"
		case strings.Contains(location, "/login/twofa"):
			return "Signed in with a password (2FA next)"
		case strings.Contains(location, "/login/centers"):
			return "Signed in (choosing a center)"
		}
		return "Signed in"
	case "POST /login/twofa":
		if status == http.StatusFound && !strings.HasPrefix(location, "/login") {
			return "Signed in (2FA)"
		}
		if status == http.StatusFound && strings.HasPrefix(location, "/login/centers") {
			return "Signed in (2FA, choosing a center)"
		}
		return "Failed two-factor sign-in"
	case "POST /login/centers":
		return "Chose a center"
	case "POST /login/reset":
		if status == http.StatusFound {
			return "Set a password"
		}
		return "Failed to set a password"
	case "POST /admin/forgot", "POST /login/forgot":
		return "Asked for a password reset"
	case "POST /admin/reset":
		return "Reset a password"
	case "POST /api/logout":
		return "Signed out"
	case "GET /admin/centers/:slug/open", "GET /admin/centers/:slug/open/*":
		return "Opened center " + target
	case "GET /api/subscribers/export":
		return "Exported subscribers"
	case "GET /api/subscribers/:id/export":
		return "Downloaded the data of " + label("subscriber")
	case "POST /api/campaigns/:id/test":
		return "Sent a test of " + label("campaign")
	case "PUT /api/campaigns/:id/status":
		return fmt.Sprintf("Set %s to %s", label("campaign"), str("status"))
	case "POST /api/media":
		return "Uploaded " + label("media file")
	case "POST /api/subscribers/:id/optin":
		return "Sent an opt-in e-mail to " + label("subscriber")
	case "PUT /api/subscribers/:id/blocklist":
		return "Blocklisted " + label("subscriber")
	case "PUT /api/subscribers/blocklist":
		return "Blocklisted subscribers"
	case "PUT /api/subscribers/query/blocklist":
		return "Blocklisted subscribers by search"
	case "POST /api/subscribers/query/delete":
		return "Deleted subscribers by search"
	case "PUT /api/subscribers/lists", "PUT /api/subscribers/lists/:id", "PUT /api/subscribers/query/lists":
		if run, ok := b["run_automations"].(bool); ok && !run && str("action") == "add" { // cmd/denma_listmove.go
			return "Changed list subscriptions (add, without the lists' automations)"
		}
		return fmt.Sprintf("Changed list subscriptions (%s)", str("action"))
	case "DELETE /api/subscribers":
		return "Deleted subscribers"
	case "DELETE /api/subscribers/:id/bounces":
		return "Deleted the bounces of " + label("subscriber")
	case "PUT /api/bounces/blocklist":
		return "Blocklisted bounced subscribers"
	case "POST /api/import/subscribers":
		return "Started a subscriber import"
	case "DELETE /api/import/subscribers":
		return "Stopped or cleared a subscriber import"
	case "PUT /api/templates/:id/default":
		return "Made " + label("template") + " the default"
	case "PUT /api/settings":
		return "Changed the settings"
	case "PUT /api/settings/:key":
		return "Changed the setting " + target
	case "POST /api/settings/smtp/test":
		return "Tested the SMTP settings"
	case "POST /api/admin/reload":
		return "Restarted"
	case "POST /api/tx":
		return "Sent a transactional e-mail"
	case "PUT /api/profile":
		return "Changed their own profile"
	case "DELETE /api/denma/people/:id/twofa":
		return "Turned off two-factor sign-in for " + label("person")
	case "POST /api/denma/people/:id/password-reset":
		return "Sent a link to set a new password to " + label("person")
	case "POST /api/users/:id/password-reset":
		return "Sent a link to set a new password to " + label("user")
	case "PUT /api/users/:id/twofa":
		return "Turned on two-factor sign-in for " + label("user")
	case "DELETE /api/users/:id/twofa":
		return "Turned off two-factor sign-in for " + label("user")
	case "POST /api/denma/automations/test":
		return "Sent a test of " + label("automation")
	case "PUT /api/denma/automations/:id/status":
		if on, _ := b["active"].(bool); on {
			return "Turned on " + label("automation")
		}
		return "Turned off " + label("automation")
	case "POST /api/denma/centers":
		return fmt.Sprintf("Created center %s %q", str("slug"), str("name"))
	case "POST /api/denma/hub/update":
		return "Asked to update the server to " + str("commit")
	case "PUT /api/denma/centers/:slug/status":
		return fmt.Sprintf("Set center %s to %s", target, str("status"))
	case "PUT /api/denma/billing/config": // cmd/denma_billing.go
		return fmt.Sprintf("Set billing's currency (%s) and time zone (%s)", str("currency"), str("time_zone"))
	case "POST /api/denma/billing/plans":
		return fmt.Sprintf("Added the plan %q", str("name"))
	case "PUT /api/denma/billing/plans/:id":
		return fmt.Sprintf("Changed plan %s (%q)", target, str("name"))
	case "DELETE /api/denma/billing/plans/:id":
		return "Deleted plan " + target
	case "PUT /api/denma/billing/centers/:slug":
		return fmt.Sprintf("Changed center %s's plan", target)
	case "PUT /api/denma/billing/centers/:slug/gift":
		return fmt.Sprintf("Gave center %s %v e-mails this month", target, b["gifted"])
	case "POST /api/denma/domains":
		return "Added the sending domain " + str("domain")
	case "POST /api/denma/domains/:domain/check":
		return "Checked the sending domain " + target
	case "POST /api/denma/domains/:domain/fix":
		return fmt.Sprintf("Changed the sending domain %s in Amazon SES (%s)", target, str("action"))
	case "POST /api/denma/domains/:domain/centers":
		return fmt.Sprintf("Let center %s send from %s", str("slug"), target)
	case "PUT /api/denma/domains/:domain/centers/:slug":
		return "Changed who a center may send as at " + target
	case "DELETE /api/denma/domains/:domain/centers/:slug":
		return "Stopped a center sending from " + target
	case "DELETE /api/denma/domains/:domain":
		return "Removed the sending domain " + target
	case "PUT /api/denma/center":
		return "Changed the center's details"
	case "PUT /api/denma/center/plan": // cmd/denma_billing.go
		return fmt.Sprintf("Chose plan %v", b["plan_id"])
	case "POST /api/denma/center/signup-hooks":
		return fmt.Sprintf("Added the sign-up webhook %q", str("name"))
	case "PUT /api/denma/center/signup-hooks/:id":
		return fmt.Sprintf("Changed sign-up webhook %s (%q)", target, str("name"))
	case "POST /api/denma/center/signup-hooks/:id/key":
		return fmt.Sprintf("Gave sign-up webhook %s a new address or secret", target)
	case "DELETE /api/denma/center/signup-hooks/:id":
		return "Deleted sign-up webhook " + target
	case "POST /api/denma/center/signup-hooks/:id/notify-secret": // cmd/denma_signup_notify.go
		return fmt.Sprintf("Gave sign-up webhook %s's notices a new signing secret", target)
	case "POST /api/denma/center/signup-hooks/:id/notify-test":
		return fmt.Sprintf("Tested sign-up webhook %s's notices", target)
	case "POST /api/denma/hub/signup-hooks": // cmd/denma_hubsignup.go
		return fmt.Sprintf("Added the shared sign-up webhook %q", str("name"))
	case "PUT /api/denma/hub/signup-hooks/:id":
		return fmt.Sprintf("Changed shared sign-up webhook %s (%q)", target, str("name"))
	case "POST /api/denma/hub/signup-hooks/:id/key":
		return fmt.Sprintf("Gave shared sign-up webhook %s a new secret", target)
	case "POST /api/denma/hub/signup-hooks/:id/notify-secret":
		return fmt.Sprintf("Gave shared sign-up webhook %s's notices a new signing secret", target)
	case "POST /api/denma/hub/signup-hooks/:id/notify-test":
		return fmt.Sprintf("Tested shared sign-up webhook %s's notices", target)
	case "DELETE /api/denma/hub/signup-hooks/:id":
		return "Deleted shared sign-up webhook " + target
	case "POST /api/denma/support": // cmd/denma_support.go
		return "Asked the hub's superadmins for help"
	case "POST /api/denma/support/:id/messages":
		return "Replied to " + label("support request")
	case "POST /api/denma/hub/support/:id/messages":
		if str("close") == "true" {
			return "Answered and closed " + label("support request")
		}
		return "Answered " + label("support request")
	case "PUT /api/denma/support/:id/status", "PUT /api/denma/hub/support/:id/status":
		if str("status") == "closed" {
			return "Closed " + label("support request")
		}
		return "Reopened " + label("support request")
	case "DELETE /api/denma/hub/support/:id":
		return "Deleted " + label("support request")
	case "POST /api/denma/mcp/hub-keys": // cmd/denma_mcp_hub.go
		return fmt.Sprintf("Added the hub MCP key %q", str("name"))
	case "DELETE /api/denma/mcp/hub-keys/:id":
		return "Deleted hub MCP key " + target
	case "PUT /api/denma/mcp/autodraft": // cmd/denma_support_autodraft.go
		return "Set the Support drafting task's trigger"
	case "DELETE /api/denma/mcp/autodraft":
		return "Deleted the Support drafting task's trigger"
	case "POST /api/denma/mcp/autodraft/start":
		return "Started the Support drafting task"
	case "POST /api/denma/center/api-keys": // cmd/denma_api.go
		return fmt.Sprintf("Added the API key %q", str("name"))
	case "PUT /api/denma/center/api-keys/:id":
		return fmt.Sprintf("Changed API key %s (%q)", target, str("name"))
	case "POST /api/denma/center/api-keys/:id/key":
		return fmt.Sprintf("Replaced API key %s", target)
	case "POST /api/denma/center/api-keys/:id/webhook-secret":
		return fmt.Sprintf("Gave API key %s's webhook a new secret", target)
	case "POST /api/denma/center/api-keys/:id/webhook-test":
		return fmt.Sprintf("Tested API key %s's webhook", target)
	case "DELETE /api/denma/center/api-keys/:id":
		return "Deleted API key " + target
	case "POST /api/denma/center/api/resume":
		return "Resumed sending through the API"
	case "POST /api/denma/center/api-keys/:id/restore":
		return "Restored API key " + target
	case "POST /v1/messages": // the API, by a key (denmaAuditWrite)
		return "Sent a transactional e-mail"
	case "POST /v1/campaigns":
		return "Made a campaign"
	case "POST /v1/campaigns/:id/recipients":
		return "Added recipients to " + label("campaign")
	case "POST /v1/campaigns/:id/start":
		return "Started " + label("campaign")
	case "POST /v1/campaigns/:id/cancel":
		return "Cancelled " + label("campaign")
	case "POST /signup/server": // a Server webhook (denmaAuditWrite)
		return "Signed someone up"
	case "POST /api/denma/campaigns/:id/resend":
		return "Resent " + label("campaign") + " to those it couldn't send to"
	case "POST /api/denma/tags":
		return fmt.Sprintf("Added the tag %q", str("tag"))
	case "PUT /api/denma/tags":
		if str("action") == "rename" {
			return fmt.Sprintf("Renamed the tag %q to %q", str("tag"), str("to"))
		}
		return fmt.Sprintf("Deleted the tag %q", str("tag"))
	case "PUT /api/denma/subscribers/move": // cmd/denma_listmove.go
		who := "the subscribers found by a search"
		if ids, ok := b["ids"].([]any); ok && len(ids) == 1 {
			who = "subscriber " + fmt.Sprint(ids[0])
		} else if ok && len(ids) > 1 {
			who = fmt.Sprintf("%d subscribers", len(ids))
		}
		auto := ""
		if run, _ := b["run_automations"].(bool); run {
			auto = ", running its automations"
		}
		return fmt.Sprintf("Moved %s from list %v to list %v%s", who, b["from_list_id"], b["to_list_id"], auto)
	case "PUT /api/denma/tags/subscribers":
		tags := []string{}
		if ts, ok := b["tags"].([]any); ok {
			for _, t := range ts {
				tags = append(tags, fmt.Sprint(t))
			}
		}
		verb := "Added the tags %s to"
		if str("action") == "remove" {
			verb = "Removed the tags %s from"
		}
		who := "the subscribers found by a search"
		if ids, ok := b["ids"].([]any); ok && len(ids) > 0 {
			who = fmt.Sprintf("%d subscribers", len(ids))
		}
		return fmt.Sprintf(verb+" %s", strings.Join(tags, ", "), who)
	case "POST /api/denma/media/folders": // cmd/denma_mediafolders.go
		return fmt.Sprintf("Added the media folder %q", str("name"))
	case "PUT /api/denma/media/:id/label": // cmd/denma_medianames.go
		return fmt.Sprintf("Renamed media file %s to %q", target, denmaMediaLabel(str("label")))
	case "PUT /api/denma/media/folders/:id":
		return fmt.Sprintf("Renamed media folder %s to %q", target, str("name"))
	case "DELETE /api/denma/media/folders/:id":
		return "Deleted media folder " + target
	case "PUT /api/denma/media/folder":
		n := 0
		if ids, ok := b["ids"].([]any); ok {
			n = len(ids)
		}
		if f, _ := b["folder_id"].(float64); f > 0 {
			return fmt.Sprintf("Moved %d media %s to folder %v", n, plural(n, "file", "files"), f)
		}
		return fmt.Sprintf("Took %d media %s out of their folder", n, plural(n, "file", "files"))
	case "PUT /api/denma/tags/aliases": // cmd/denma_tagaliases.go
		names := []string{}
		if ns, ok := b["aliases"].([]any); ok {
			for _, n := range ns {
				names = append(names, fmt.Sprint(n))
			}
		}
		if len(names) == 0 {
			return fmt.Sprintf("Removed the tag %q's other names", str("tag"))
		}
		return fmt.Sprintf("Set the tag %q's other names to %s", str("tag"), strings.Join(names, ", "))
	}
	if strings.HasPrefix(route, "/api/maintenance/") {
		return "Ran maintenance: " + strings.TrimPrefix(route, "/api/maintenance/") + " " + target
	}

	// Anything else: created, changed or deleted, the thing.
	noun := denmaAuditNouns[denmaAuditResource(route)]
	if noun == "" {
		noun = strings.TrimPrefix(path.Clean(route), "/")
	}
	verb := map[string]string{"POST": "Created", "PUT": "Changed", "PATCH": "Changed", "DELETE": "Deleted"}[method]
	if verb == "" {
		verb = method
	}
	if target == "" && method == "DELETE" {
		return verb + " " + noun + "s"
	}
	return verb + " " + label(noun)
}

// ---- Reading it ----

type denmaAuditRow struct {
	ID         int64           `db:"id" json:"id"`
	CreatedAt  string          `db:"created_at" json:"created_at"`
	Center     string          `db:"center" json:"center"`
	CenterName string          `db:"center_name" json:"center_name"`
	Username   string          `db:"username" json:"username"`
	UserName   string          `db:"user_name" json:"user_name"`
	Superadmin string          `db:"superadmin" json:"superadmin"`
	IP         string          `db:"ip" json:"ip"`
	Method     string          `db:"method" json:"method"`
	Path       string          `db:"path" json:"path"`
	Action     string          `db:"action" json:"action"`
	Status     int             `db:"status" json:"status"`
	Details    json.RawMessage `db:"details" json:"details"`
}

// DenmaGetAudit returns a page of the log, newest first: a center's own, or in the hub every center's.
func (a *App) DenmaGetAudit(c echo.Context) error {
	center := a.ko.String("denma.center")
	if center == "" && denmaHub != nil {
		// The hub: superadmins only, every center ("*"), one, or the hub's own ("").
		if _, err := a.hub(c); err != nil {
			return err
		}
		switch center = c.QueryParam("center"); center {
		case "":
			center = "*"
		case "hub":
			center = ""
		}
	} else if u := auth.GetUser(c); !u.HasPerm(denmaCenterPerm) {
		return echo.NewHTTPError(http.StatusForbidden, a.i18n.Ts("globals.messages.permissionDenied", "name", denmaCenterPerm))
	}

	before, _ := strconv.ParseInt(c.QueryParam("before"), 10, 64)
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	if limit < 1 || limit > 200 {
		limit = 50
	}
	out := []denmaAuditRow{}
	if err := a.db.Select(&out, `SELECT l.id, TO_CHAR(l.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') AS created_at,
			l.center, COALESCE(ce.name, '') AS center_name, l.username, l.user_name, l.superadmin, l.ip, l.method, l.path,
			l.action, l.status, l.details
		FROM denma.audit_log l LEFT JOIN denma.centers ce ON ce.slug = l.center
		WHERE ($1 = '*' OR l.center = $1)
		AND ($2 = 0 OR l.id < $2)
		AND ($3 = '' OR l.username ILIKE $3 OR l.user_name ILIKE $3 OR l.superadmin ILIKE $3 OR l.action ILIKE $3 OR l.ip ILIKE $3)
		ORDER BY l.id DESC LIMIT $4`,
		center, before, denmaAuditLike(c.QueryParam("q")), limit); err != nil {
		a.log.Printf("denma: error reading the activity log: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "Error reading the activity log.")
	}
	return c.JSON(http.StatusOK, okResp{out})
}

func denmaAuditLike(q string) string {
	if q = strings.TrimSpace(q); q == "" {
		return ""
	}
	return "%" + denmaLikeEscape(q) + "%"
}

// denmaActivityView is an Activity page.
type denmaActivityView struct {
	adminView
	Hub     bool
	Centers []denmaNamedSlug
}

type denmaNamedSlug struct {
	Slug string `db:"slug" json:"slug"`
	Name string `db:"name" json:"name"`
}

// ViewDenmaActivity renders the Activity page: the hub's or a center's.
func (a *App) ViewDenmaActivity(c echo.Context) error {
	if a.inCenter() == nil {
		v := newAdminView(c, "Activity", "", "denma.activity")
		if !v.Can(denmaCenterPerm) {
			return echo.NewHTTPError(http.StatusForbidden, a.i18n.Ts("globals.messages.permissionDenied", "name", denmaCenterPerm))
		}
		return c.Render(http.StatusOK, "admin-denma-activity", denmaActivityView{adminView: v})
	}
	if _, err := a.hub(c); err != nil {
		return err
	}
	centers := []denmaNamedSlug{}
	if err := a.db.Select(&centers, `SELECT slug, name FROM denma.centers ORDER BY name`); err != nil {
		return denmaInternal(err)
	}
	return c.Render(http.StatusOK, "admin-denma-activity", denmaActivityView{
		adminView: newAdminView(c, "Activity", "", "denma.activity"),
		Hub:       true,
		Centers:   centers,
	})
}
