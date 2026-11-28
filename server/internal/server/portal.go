package server

// Sign-in by the portal (https://home.ahomelab.io, dépôt ahomelab/portal):
// one account per person for every app of the house. The app's own login
// link keeps working beside it.

import (
	"crypto/subtle"
	"html"
	"log"
	"net/http"
)

// portalOK: the request carries a portal session allowed to use this app.
func (s *Server) portalOK(r *http.Request) bool {
	return s.Portal.Check(r).OK
}

// mayUse: the request's account also has app in the portal. The app's own
// login link (the house's owner) has everything.
func (s *Server) mayUse(r *http.Request, app string) bool {
	if c, err := r.Cookie(cookieName); err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.Token)) == 1 {
		return true
	}
	res := s.Portal.Check(r)
	return res.OK && res.Has(app)
}

// portalPage answers a page asked without a session when a portal is
// configured: to the portal's sign-in, or a refusal for an account that does
// not have this app. false: no portal, or it does not answer; the caller
// shows the app's own message.
func (s *Server) portalPage(w http.ResponseWriter, r *http.Request) bool {
	res := s.Portal.Check(r)
	switch {
	case res.Login != "":
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, res.Login, http.StatusFound)
		return true
	case res.Denied:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusForbidden)
		link := ""
		if res.Home != "" {
			link = `<br><a href="` + html.EscapeString(res.Home) + `" style="color:#ec9b74">Retour au portail</a>`
		}
		_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Control</title><body style="font:16px system-ui;background:#0d1017;color:#f3f0ea;display:grid;place-items:center;height:90vh;text-align:center"><p>Control<br><small style="color:#b0b4bf">Le compte « ` + html.EscapeString(res.User) + ` » n'a pas accès à cette application.</small>` + link + `</p>`))
		return true
	case res.Err != nil:
		log.Printf("portail injoignable : %v", res.Err)
	}
	return false
}
