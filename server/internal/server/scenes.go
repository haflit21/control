package server

// Scenes: the buttons of a room that start something larger than one
// device. One kind today, "jellyfin" (« Lancer Jellyfin » in the living
// room): it asks Sentinel to run Jellyfin's video conversions on the PC's
// graphics card, waking the PC when it sleeps; off goes back to the NAS.
// It is meant to grow into a real scene (lights, the Jellyfin app on the
// television): the shape of the API already says "scene", not "transcode".
//
//	GET  /api/rooms/{id}/scenes
//	POST /api/rooms/{id}/scenes/{scene}   {"on": true | false}

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"

	"ahomelab.io/control/internal/config"
	"ahomelab.io/control/internal/journal"
	"ahomelab.io/control/internal/sentinel"
)

// Transcoder is Sentinel's switch of Jellyfin's conversions (nil: not
// configured, the scene says so).
type Transcoder interface {
	Get(ctx context.Context) (sentinel.State, error)
	Set(ctx context.Context, mode string) (sentinel.State, error)
}

// Scene is what the room page shows.
type Scene struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Icon string `json:"icon"`
	Kind string `json:"kind"`
	// State: off | starting | on | unknown (Sentinel silent or not configured)
	State string `json:"state"`
	// Note: one line under the name, in French
	Note string `json:"note,omitempty"`
}

// demoScenes: scene id → on, in demo mode (no Sentinel there)
var demoScenes sync.Map

func (s *Server) sceneState(ctx context.Context, room config.Room, sc config.Scene) Scene {
	out := Scene{ID: sc.ID, Name: sc.Name, Icon: sc.Icon, Kind: sc.Kind}
	if s.Demo && s.Transcode == nil {
		if on, _ := demoScenes.Load(room.ID + "." + sc.ID); on == true {
			out.State, out.Note = "on", "Conversion vidéo sur le PC"
		} else {
			out.State, out.Note = "off", "Le PC n'est pas sollicité"
		}
		return out
	}
	if s.Transcode == nil {
		out.State, out.Note = "unknown", "Sentinel n'est pas configuré"
		return out
	}
	st, err := s.Transcode.Get(ctx)
	switch {
	case err != nil:
		out.State, out.Note = "unknown", err.Error()
	case st.Pending && st.Status == "proposed":
		out.State, out.Note = "starting", "Réveil du PC à approuver dans Sentinel"
	case st.Pending:
		out.State, out.Note = "starting", "Réveil du PC…"
	case st.Mode == "pc":
		out.State, out.Note = "on", "Conversion vidéo sur le PC"
	default:
		out.State, out.Note = "off", "Le PC n'est pas sollicité"
	}
	return out
}

// sceneAllowed: a scene of kind jellyfin wakes the PC for Jellyfin: only for
// an account that has Jellyfin in the portal (review of 2026-11-28).
func (s *Server) sceneAllowed(r *http.Request, sc config.Scene) bool {
	if s.Demo || !s.Portal.Enabled() {
		return true
	}
	return sc.Kind != "jellyfin" || s.mayUse(r, "jellyfin")
}

func (s *Server) roomOf(id string) (config.Room, bool) {
	for _, r := range s.Cfg.Rooms {
		if r.ID == id {
			return r, true
		}
	}
	return config.Room{}, false
}

func (s *Server) roomScenes(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomOf(r.PathValue("id"))
	if !ok {
		fail(w, http.StatusNotFound, "Pièce inconnue", "")
		return
	}
	out := []Scene{}
	for _, sc := range room.Scenes {
		if s.sceneAllowed(r, sc) {
			out = append(out, s.sceneState(r.Context(), room, sc))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"scenes": out})
}

func (s *Server) roomScene(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomOf(r.PathValue("id"))
	if !ok {
		fail(w, http.StatusNotFound, "Pièce inconnue", "")
		return
	}
	var sc config.Scene
	found := false
	for _, c := range room.Scenes {
		if c.ID == r.PathValue("scene") {
			sc, found = c, true
		}
	}
	if !found || !s.sceneAllowed(r, sc) {
		fail(w, http.StatusNotFound, "Scène inconnue", "")
		return
	}
	var body struct {
		On *bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil || body.On == nil {
		fail(w, http.StatusBadRequest, "Requête illisible", `attendu : {"on": true} ou {"on": false}`)
		return
	}
	je := journal.Entry{Scope: "house", Target: room.ID, Action: "scene." + sc.ID, Params: map[bool]string{true: `{"on":true}`, false: `{"on":false}`}[*body.On]}
	mode := map[bool]string{true: "pc", false: "nas"}[*body.On]
	switch {
	case s.Demo && s.Transcode == nil:
		demoScenes.Store(room.ID+"."+sc.ID, *body.On)
	case s.Transcode == nil:
		je.Text, je.Error = sc.Name, "Sentinel n'est pas configuré"
		s.record(r, je)
		fail(w, http.StatusServiceUnavailable, sc.Name+" : Sentinel n'est pas configuré", "url dans control.yaml (sentinel.url) et SENTINEL_TOKEN dans les secrets")
		return
	default:
		if _, err := s.Transcode.Set(r.Context(), mode); err != nil {
			je.Text, je.Error = sc.Name, err.Error()
			s.record(r, je)
			fail(w, http.StatusBadGateway, sc.Name+" : "+err.Error(), "")
			return
		}
	}
	out := s.sceneState(r.Context(), room, sc)
	msg := map[string]string{"on": "Jellyfin convertit sur le PC", "starting": "Réveil du PC pour Jellyfin", "off": "Jellyfin revient sur le NAS"}[out.State]
	if msg == "" {
		msg = sc.Name
	}
	je.OK, je.Text = true, msg
	s.record(r, je)
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "message": msg, "scene": out})
}
