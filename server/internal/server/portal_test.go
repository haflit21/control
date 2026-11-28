package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ahomelab.io/control/internal/portal"
)

// fakePortal answers /api/verify like the portal: "ok" is a session with the
// app, "other" a session without it, anything else no session.
func fakePortal(t *testing.T) *portal.Client {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/verify" || r.URL.Query().Get("app") != "control" {
			w.WriteHeader(404)
			return
		}
		v := ""
		if c, err := r.Cookie(portal.CookieName); err == nil {
			v = c.Value
		}
		switch v {
		case "ok":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": "abdelhak", "name": "Abdelhak", "admin": true, "apps": []string{"control", "jellyfin"}})
		case "nojelly":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": "sara", "name": "Sara", "apps": []string{"control"}})
		case "other":
			w.WriteHeader(403)
			_ = json.NewEncoder(w).Encode(map[string]any{"user": "sara", "home": "https://home.ahomelab.io"})
		default:
			w.WriteHeader(401)
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "https://home.ahomelab.io/login?rd=https%3A%2F%2Fcontrol.ahomelab.io"})
		}
	}))
	t.Cleanup(ts.Close)
	return portal.New(ts.URL, "control")
}

func portalGet(h http.Handler, path, session string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	if session != "" {
		r.AddCookie(&http.Cookie{Name: portal.CookieName, Value: session})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func checkPortalSignIn(t *testing.T, s *Server, api string) {
	t.Helper()
	h := s.Handler()
	// without a portal: the app's own message, as before
	if w := portalGet(h, "/", "ok"); w.Code != http.StatusUnauthorized {
		t.Fatalf("no portal configured, a portal cookie must mean nothing: %d", w.Code)
	}
	s.Portal = fakePortal(t)
	if w := portalGet(h, "/", ""); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "https://home.ahomelab.io/login?rd=") {
		t.Fatalf("page without a session: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := portalGet(h, api, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("API without a session: %d", w.Code)
	}
	if w := portalGet(h, "/", "other"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "sara") || !strings.Contains(w.Body.String(), "https://home.ahomelab.io") {
		t.Fatalf("an account without the app: %d", w.Code)
	}
	if w := portalGet(h, api, "other"); w.Code != http.StatusUnauthorized {
		t.Fatalf("API for an account without the app: %d", w.Code)
	}
	if w := portalGet(h, api, "ok"); w.Code != http.StatusOK {
		t.Fatalf("API with a portal session: %d %s", w.Code, w.Body.String())
	}
	if w := portalGet(h, "/", "ok"); w.Code == http.StatusUnauthorized || w.Code == http.StatusFound || w.Code == http.StatusForbidden {
		t.Fatalf("page with a portal session: %d", w.Code)
	}
	// the portal does not answer: never a yes, and the app's own message
	s.Portal = portal.New("http://127.0.0.1:1", "control")
	if w := portalGet(h, api, "ok"); w.Code != http.StatusUnauthorized {
		t.Fatalf("portal down, API: %d", w.Code)
	}
	if w := portalGet(h, "/", "ok"); w.Code != http.StatusUnauthorized {
		t.Fatalf("portal down, page: %d", w.Code)
	}
}

func TestPortalSignIn(t *testing.T) {
	s, _ := newTestServer(t)
	checkPortalSignIn(t, s, "/api/home")
}
