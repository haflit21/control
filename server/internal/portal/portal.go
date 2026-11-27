// Package portal is what an app of the house needs to accept the portal's
// sign-in: it shows the portal the cookie of a request and gets back who
// it is and whether they may use the app (GET /api/verify, see the README
// of ahomelab/portal).
//
// One file, standard library only: apps copy it (internal/portal) instead
// of depending on a module of the forge. Reference copy:
// ahomelab/portal, client/portal.go. Keep the copies identical.
package portal

import (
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

	// TTL: how long a "yes" is remembered (default 30 s). A "no" is never
	// remembered, so signing in works at once; a removed right closes
	// within TTL.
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
func New(portalURL, app string) *Client {
	portalURL = strings.TrimRight(strings.TrimSpace(portalURL), "/")
	if portalURL == "" || app == "" {
		return nil
	}
	return &Client{URL: portalURL, App: app}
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
	if value != "" {
		c.mu.Lock()
		e, hit := c.cache[key]
		c.mu.Unlock()
		if hit && now.Before(e.until) {
			return e.res
		}
	}
	res := c.ask(r.Context(), value)
	if res.OK {
		ttl := c.TTL
		if ttl <= 0 {
			ttl = 30 * time.Second
		}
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
		User  string `json:"user"`
		Name  string `json:"name"`
		Admin bool   `json:"admin"`
		Login string `json:"login"`
		Home  string `json:"home"`
		Error string `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(raw, &body)
	switch resp.StatusCode {
	case http.StatusOK:
		if body.User == "" {
			return Result{Err: errBad("réponse du portail sans compte")}
		}
		return Result{OK: true, User: body.User, Name: body.Name, Admin: body.Admin}
	case http.StatusUnauthorized:
		if body.Login == "" {
			return Result{Err: errBad("réponse du portail sans adresse de connexion")}
		}
		return Result{Login: body.Login}
	case http.StatusForbidden:
		return Result{Denied: true, User: body.User, Home: body.Home}
	}
	return Result{Err: errBad("portail : réponse " + resp.Status)}
}

type errBad string

func (e errBad) Error() string { return string(e) }
