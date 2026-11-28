package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ahomelab.io/control/internal/config"
	"ahomelab.io/control/internal/sentinel"
)

// fakeTranscoder is Sentinel's switch: "pc" on a sleeping PC stays pending.
type fakeTranscoder struct {
	st     sentinel.State
	asleep bool
	err    error
	sets   []string
}

func (f *fakeTranscoder) Get(context.Context) (sentinel.State, error) { return f.st, f.err }
func (f *fakeTranscoder) Set(_ context.Context, mode string) (sentinel.State, error) {
	if f.err != nil {
		return f.st, f.err
	}
	f.sets = append(f.sets, mode)
	switch {
	case mode == "nas":
		f.st = sentinel.State{Mode: "nas"}
	case f.asleep:
		f.st = sentinel.State{Mode: "nas", Pending: true}
	default:
		f.st = sentinel.State{Mode: "pc"}
	}
	return f.st, nil
}

func sceneServer(t *testing.T, tc Transcoder) *Server {
	t.Helper()
	cfg := &config.Config{Rooms: []config.Room{
		{ID: "salon", Scenes: []config.Scene{{ID: "jellyfin", Kind: "jellyfin"}}},
		{ID: "bureau"},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	s := &Server{Cfg: cfg, Token: "t"}
	if tc != nil {
		s.Transcode = tc
	}
	return s
}

func sceneCall(s *Server, method, path, body string, header bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if header {
		r.Header.Set("X-Control", "1")
	}
	w := httptest.NewRecorder()
	h := s.roomScenes
	if method == http.MethodPost {
		h = s.mutating(s.roomScene)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{id}/scenes", h)
	mux.HandleFunc("POST /api/rooms/{id}/scenes/{scene}", h)
	mux.ServeHTTP(w, r)
	return w
}

func TestRoomScenes(t *testing.T) {
	f := &fakeTranscoder{st: sentinel.State{Mode: "nas"}}
	s := sceneServer(t, f)
	// defaults of the config, and the state read from Sentinel
	w := sceneCall(s, "GET", "/api/rooms/salon/scenes", "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"Lancer Jellyfin"`) || !strings.Contains(w.Body.String(), `"icon":"rocket"`) || !strings.Contains(w.Body.String(), `"state":"off"`) {
		t.Fatalf("scènes du salon : %d %s", w.Code, w.Body.String())
	}
	if w := sceneCall(s, "GET", "/api/rooms/bureau/scenes", "", false); w.Code != 200 || !strings.Contains(w.Body.String(), `"scenes":[]`) {
		t.Fatalf("pièce sans scène : %d %s", w.Code, w.Body.String())
	}
	if w := sceneCall(s, "GET", "/api/rooms/cave/scenes", "", false); w.Code != 404 {
		t.Fatalf("pièce inconnue : %d", w.Code)
	}
	// a write needs the app's header, a known scene and a body
	if w := sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{"on":true}`, false); w.Code != 403 || len(f.sets) != 0 {
		t.Fatalf("sans X-Control : %d", w.Code)
	}
	if w := sceneCall(s, "POST", "/api/rooms/salon/scenes/cinema", `{"on":true}`, true); w.Code != 404 {
		t.Fatalf("scène inconnue : %d", w.Code)
	}
	if w := sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{}`, true); w.Code != 400 || len(f.sets) != 0 {
		t.Fatalf("corps vide : %d", w.Code)
	}
	// on: the PC is awake
	w = sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{"on":true}`, true)
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"state":"on"`) || f.sets[0] != "pc" {
		t.Fatalf("lancer : %d %s", w.Code, w.Body.String())
	}
	// off, then on while the PC sleeps: starting
	_ = sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{"on":false}`, true)
	f.asleep = true
	w = sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{"on":true}`, true)
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"state":"starting"`) || !strings.Contains(w.Body.String(), "Réveil du PC") {
		t.Fatalf("PC endormi : %d %s", w.Code, w.Body.String())
	}
	if strings.Join(f.sets, ",") != "pc,nas,pc" {
		t.Fatalf("demandes à Sentinel : %v", f.sets)
	}
	// Sentinel refuses or is silent: the reason reaches the page
	f.err = errors.New("le PC est allumé mais son serveur de conversion ne répond pas")
	if w := sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{"on":true}`, true); w.Code != 502 || !strings.Contains(w.Body.String(), "serveur de conversion") {
		t.Fatalf("refus : %d %s", w.Code, w.Body.String())
	}
	if w := sceneCall(s, "GET", "/api/rooms/salon/scenes", "", false); !strings.Contains(w.Body.String(), `"state":"unknown"`) {
		t.Fatalf("Sentinel muet : %s", w.Body.String())
	}
}

func TestRoomScenesWithoutSentinel(t *testing.T) {
	s := sceneServer(t, nil)
	if w := sceneCall(s, "GET", "/api/rooms/salon/scenes", "", false); !strings.Contains(w.Body.String(), `"state":"unknown"`) || !strings.Contains(w.Body.String(), "pas configuré") {
		t.Fatalf("sans Sentinel : %s", w.Body.String())
	}
	if w := sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{"on":true}`, true); w.Code != 503 {
		t.Fatalf("sans Sentinel, clic : %d", w.Code)
	}
	// demo: the button works on its own
	s.Demo = true
	if w := sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{"on":true}`, true); w.Code != 202 || !strings.Contains(w.Body.String(), `"state":"on"`) {
		t.Fatalf("démo : %d %s", w.Code, w.Body.String())
	}
	_ = sceneCall(s, "POST", "/api/rooms/salon/scenes/jellyfin", `{"on":false}`, true)
}

func TestSceneConfig(t *testing.T) {
	bad := func(c *config.Config) {
		t.Helper()
		if c.Validate() == nil {
			t.Fatalf("config acceptée : %+v", c.Rooms)
		}
	}
	bad(&config.Config{Rooms: []config.Room{{ID: "salon", Scenes: []config.Scene{{ID: "x", Kind: "cinema"}}}}})
	bad(&config.Config{Rooms: []config.Room{{ID: "salon", Scenes: []config.Scene{{ID: "a", Kind: "jellyfin"}, {ID: "a", Kind: "jellyfin"}}}}})
	c := &config.Config{Rooms: []config.Room{{ID: "salon"}}}
	c.Sentinel.URL = "http://192.168.10.5"
	bad(c)
}

// With the portal, the Jellyfin scene is offered only to an account that has
// Jellyfin; the app's own login link has everything.
func TestSceneNeedsJellyfin(t *testing.T) {
	f := &fakeTranscoder{st: sentinel.State{Mode: "nas"}}
	s := sceneServer(t, f)
	s.Portal = fakePortal(t)
	call := func(method, path, body, portalCookie, own string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-Control", "1")
		if portalCookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Secure-portal", Value: portalCookie})
		}
		if own != "" {
			r.AddCookie(&http.Cookie{Name: cookieName, Value: own})
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := call("GET", "/api/rooms/salon/scenes", "", "nojelly", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"scenes":[]`) {
		t.Fatalf("compte sans Jellyfin, lecture : %d %s", w.Code, w.Body.String())
	}
	if w := call("POST", "/api/rooms/salon/scenes/jellyfin", `{"on":true}`, "nojelly", ""); w.Code != 404 || len(f.sets) != 0 {
		t.Fatalf("compte sans Jellyfin, clic : %d", w.Code)
	}
	if w := call("GET", "/api/rooms/salon/scenes", "", "ok", ""); !strings.Contains(w.Body.String(), `"id":"jellyfin"`) {
		t.Fatalf("compte avec Jellyfin : %s", w.Body.String())
	}
	if w := call("POST", "/api/rooms/salon/scenes/jellyfin", `{"on":true}`, "", "t"); w.Code != 202 {
		t.Fatalf("lien de connexion : %d %s", w.Code, w.Body.String())
	}
}
