// Package portal is what an app of the house needs to accept the portal's
// sign-in: it shows the portal the cookie of a request and gets back who
// it is and whether they may use the app (GET /api/verify), or trades a
// one-time code for the account it stands for (POST /api/redeem), for an
// app that opens a session of its own. See the README of ahomelab/portal.
//
// One file, standard library only: apps copy it (internal/portal) instead
// of depending on a module of the forge. Reference copy:
// ahomelab/portal, client/portal.go. Keep the copies identical.
package portal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// CookieName is the portal's session cookie, valid for the whole domain.
const CookieName = "__Secure-portal"

// Client asks one portal about one app. The zero value, and a nil *Client,
// are a portal that is not configured: Check then says nothing is known and
// the app falls back on its own sign-in.
type Client struct {
	URL string // the portal as the app reaches it, e.g. http://192.168.10.14:8080
	App string // this app's id in the portal's configuration
	// Token: this app's token for the portal (its secret PORTAL_TOKEN_<APP>,
	// the app's PORTAL_TOKEN). The portal answers an app only from its own
	// address, and with its token once one is set.
	Token string

	// TTL: how long a "yes" is remembered (0: 5 s; below 0: never). A "no"
	// is never remembered, so signing in works at once; a sign-out or a
	// removed right closes within TTL.
	TTL  time.Duration
	HTTP *http.Client

	mu    sync.Mutex
	cache map[[32]byte]entry
}

type entry struct {
	res   Result
	until time.Time
}

// Result of a Check. Exactly one of OK, Login != "", Denied, Err != nil
// describes the answer; all empty means "no portal configured".
type Result struct {
	OK    bool
	User  string // login
	Name  string // display name
	Admin bool
	// Apps: the ids of every app this account may open (an app showing a
	// link to another one can ask here).
	Apps []string
	// SID: after Redeem, the portal session behind the code; ask Session
	// with it every few minutes to end the app's own session with it.
	SID string

	// Login: no valid session; send the browser there to sign in.
	Login string
	// Denied: a valid session, but this account does not have the app.
	// Home is the portal's launcher.
	Denied bool
	Home   string
	// Err: the portal did not answer. Never treat it as a yes.
	Err error
}

// New returns a client, or nil when url is empty (portal not configured).
// token: the app's token for the portal ("" until it is installed).
func New(portalURL, app string, token ...string) *Client {
	portalURL = strings.TrimRight(strings.TrimSpace(portalURL), "/")
	if portalURL == "" || app == "" {
		return nil
	}
	c := &Client{URL: portalURL, App: app}
	if len(token) > 0 {
		c.Token = token[0]
	}
	return c
}

// Has: the account may open app (from Apps).
func (r Result) Has(app string) bool {
	for _, a := range r.Apps {
		if a == app {
			return true
		}
	}
	return false
}

// Enabled: a portal is configured.
func (c *Client) Enabled() bool { return c != nil && c.URL != "" && c.App != "" }

// Check asks the portal about the session cookie of r.
func (c *Client) Check(r *http.Request) Result {
	if !c.Enabled() {
		return Result{}
	}
	value := ""
	if ck, err := r.Cookie(CookieName); err == nil {
		value = ck.Value
	}
	key := sha256.Sum256([]byte(value))
	now := time.Now()
	ttl := c.TTL
	if ttl == 0 {
		ttl = 5 * time.Second
	}
	if value != "" && ttl > 0 {
		c.mu.Lock()
		e, hit := c.cache[key]
		c.mu.Unlock()
		if hit && now.Before(e.until) {
			return e.res
		}
	}
	res := c.ask(r.Context(), value)
	if res.OK && ttl > 0 {
		c.mu.Lock()
		if c.cache == nil {
			c.cache = map[[32]byte]entry{}
		}
		for k, e := range c.cache { // a handful of sessions: sweep on write
			if now.After(e.until) {
				delete(c.cache, k)
			}
		}
		c.cache[key] = entry{res: res, until: now.Add(ttl)}
		c.mu.Unlock()
	}
	return res
}

func (c *Client) ask(ctx context.Context, value string) Result {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+"/api/verify?app="+url.QueryEscape(c.App), nil)
	if err != nil {
		return Result{Err: err}
	}
	if value != "" {
		req.AddCookie(&http.Cookie{Name: CookieName, Value: value})
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Result{Err: err}
	}
	defer resp.Body.Close()
	var body struct {
		User  string   `json:"user"`
		Name  string   `json:"name"`
		Admin bool     `json:"admin"`
		Apps  []string `json:"apps"`
		Login string   `json:"login"`
		Home  string   `json:"home"`
		Error string   `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(raw, &body)
	switch resp.StatusCode {
	case http.StatusOK:
		if body.User == "" {
			return Result{Err: errBad("réponse du portail sans compte")}
		}
		return Result{OK: true, User: body.User, Name: body.Name, Admin: body.Admin, Apps: body.Apps}
	case http.StatusUnauthorized:
		if body.Error == "client" {
			return Result{Err: errClient}
		}
		if body.Login == "" {
			return Result{Err: errBad("réponse du portail sans adresse de connexion")}
		}
		return Result{Login: body.Login}
	case http.StatusForbidden:
		return Result{Denied: true, User: body.User, Home: body.Home}
	}
	return Result{Err: errBad("portail : réponse " + resp.Status)}
}

// Redeem trades a one-time code (sent by the portal on the app's callback,
// see /handoff) for the account it stands for. Once: a code used, expired or
// meant for another app gets an error. Needs the app's token.
func (c *Client) Redeem(ctx context.Context, code string) Result {
	if code == "" || len(code) > 128 {
		return Result{Err: errBad("code manquant")}
	}
	return c.post(ctx, "/api/redeem", map[string]string{"code": code})
}

// Session asks whether the portal session behind an app's own session (the
// SID of Redeem) is still open and the account still allowed: a sign-out, a
// new password, a disabled or demoted account answer no. Needs the token.
func (c *Client) Session(ctx context.Context, sid string) Result {
	if sid == "" || len(sid) > 128 {
		return Result{Err: errBad("session inconnue")}
	}
	return c.post(ctx, "/api/session", map[string]string{"sid": sid})
}

func (c *Client) post(ctx context.Context, path string, in map[string]string) Result {
	if !c.Enabled() {
		return Result{}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+path, bytes.NewReader(b))
	if err != nil {
		return Result{Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Result{Err: err}
	}
	defer resp.Body.Close()
	var body struct {
		User  string   `json:"user"`
		Name  string   `json:"name"`
		Admin bool     `json:"admin"`
		App   string   `json:"app"`
		Apps  []string `json:"apps"`
		SID   string   `json:"sid"`
		Error string   `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(raw, &body)
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return Result{Denied: true}
	case resp.StatusCode == http.StatusUnauthorized && body.Error == "client":
		return Result{Err: errClient}
	case resp.StatusCode == http.StatusUnauthorized:
		return Result{Login: "-"} // no session behind it: sign in again
	case resp.StatusCode != http.StatusOK:
		return Result{Err: errBad("portail : réponse " + resp.Status)}
	}
	if body.User == "" || body.App != c.App || body.SID == "" {
		return Result{Err: errBad("réponse du portail illisible")}
	}
	return Result{OK: true, User: body.User, Name: body.Name, Admin: body.Admin, Apps: body.Apps, SID: body.SID}
}

// errClient: the portal refuses the app itself (its token or its address),
// not the session: an app must not end its sessions on it.
var errClient = errBad("le portail refuse cette app : jeton PORTAL_TOKEN ou adresse inconnus de lui")

type errBad string

func (e errBad) Error() string { return string(e) }
