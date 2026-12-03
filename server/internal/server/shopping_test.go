package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ahomelab.io/control/internal/journal"
	"ahomelab.io/control/internal/model"
	"ahomelab.io/control/internal/shopping"
	"ahomelab.io/control/internal/voice"
)

// shopAsker answers the two shopping tasks and counts the questions.
type shopAsker struct {
	mu    sync.Mutex
	tasks []voice.Task
	err   error
}

func (a *shopAsker) Ask(_ context.Context, t voice.Task) (json.RawMessage, error) {
	a.mu.Lock()
	a.tasks = append(a.tasks, t)
	a.mu.Unlock()
	if a.err != nil {
		return nil, a.err
	}
	if t.Name == "rayons" {
		var names []string
		if err := json.Unmarshal([]byte(t.Input), &names); err != nil {
			return nil, err
		}
		var items []string
		for _, n := range names {
			aisle := "epicerie"
			if strings.Contains(strings.ToLower(n), "yaourt") {
				aisle = "frais"
			}
			items = append(items, `{"name":"`+n+`","aisle":"`+aisle+`"}`)
		}
		return json.RawMessage(`{"items":[` + strings.Join(items, ",") + `]}`), nil
	}
	return json.RawMessage(`{"add":[{"name":"lait","qty":"2","aisle":"frais"},{"name":"baguette","aisle":"boulangerie"}],"remove":["café"]}`), nil
}

func (a *shopAsker) count(name string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, t := range a.tasks {
		if t.Name == name {
			n++
		}
	}
	return n
}

func shopServer(t *testing.T) (*Server, *shopping.Store, func(method, path string, body io.Reader, ct string) *httptest.ResponseRecorder) {
	t.Helper()
	s, _ := newTestServer(t)
	st, _ := shopping.Open(t.TempDir())
	s.Shopping = st
	st.OnChange = s.ShoppingChanged
	s.ShoppingChanged()
	js, _ := journal.Open(t.TempDir())
	s.Journal = js
	s.ClassifyDelay = 10 * time.Millisecond
	h := s.Handler()
	call := func(method, path string, body io.Reader, ct string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, body)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: s.Token})
		req.Header.Set("X-Control", "1")
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	return s, st, call
}

func body(s string) io.Reader { return strings.NewReader(s) }

func TestShoppingAPI(t *testing.T) {
	s, st, call := shopServer(t)
	// the list is in home, even empty, with the aisles
	if h := s.Home(); h.Shopping == nil || len(h.Shopping.Items) != 0 || len(h.Shopping.Aisles) != len(shopping.Aisles) || h.Shopping.Input.Text {
		t.Fatalf("home.shopping : %+v", h.Shopping)
	}
	// add
	w := call("POST", "/api/shopping/items", body(`{"name":"  lait ","qty":"2 litres","aisle":"frais"}`), "application/json")
	if w.Code != 201 {
		t.Fatalf("ajout : %d %s", w.Code, w.Body)
	}
	var created struct {
		Item   shopping.Item
		Merged bool
	}
	json.Unmarshal(w.Body.Bytes(), &created)
	if created.Item.Name != "Lait" || created.Merged || created.Item.AddedBy == "" {
		t.Fatalf("ajout : %+v", created)
	}
	if h := s.Home(); len(h.Shopping.Items) != 1 || h.Shopping.Items[0].Qty != "2 litres" {
		t.Fatalf("home non mis à jour : %+v", h.Shopping.Items)
	}
	// the same again: merged
	if w := call("POST", "/api/shopping/items", body(`{"name":"LAIT"}`), "application/json"); w.Code != 201 || !strings.Contains(w.Body.String(), `"merged":true`) || !strings.Contains(w.Body.String(), "Déjà sur la liste") {
		t.Fatalf("fusion : %d %s", w.Code, w.Body)
	}
	// refused
	for name, c := range map[string]struct {
		method, path, body string
		code               int
	}{
		"nom vide":         {"POST", "/api/shopping/items", `{"name":"  "}`, 400},
		"rayon inconnu":    {"POST", "/api/shopping/items", `{"name":"pain","aisle":"x"}`, 400},
		"json cassé":       {"POST", "/api/shopping/items", `{"name":`, 400},
		"corps trop gros":  {"POST", "/api/shopping/items", `{"name":"` + strings.Repeat("a", 5000) + `"}`, 400},
		"inconnu (modif)":  {"PATCH", "/api/shopping/items/nope", `{"done":true}`, 404},
		"inconnu (suppr.)": {"DELETE", "/api/shopping/items/nope", ``, 404},
		"nom vide (modif)": {"PATCH", "/api/shopping/items/" + created.Item.ID, `{"name":""}`, 400},
		"rayon (modif)":    {"PATCH", "/api/shopping/items/" + created.Item.ID, `{"aisle":"nulle-part"}`, 400},
		"trop d'un coup":   {"POST", "/api/shopping/apply", `{"add":[` + strings.TrimSuffix(strings.Repeat(`{"name":"a"},`, shopping.MaxBatch+1), ",") + `]}`, 400},
		"sans modèle":      {"POST", "/api/shopping/parse", `{"text":"du pain"}`, 501},
		"sans voix":        {"POST", "/api/shopping/voice", strings.Repeat("a", 500), 501},
	} {
		if w := call(c.method, c.path, body(c.body), "application/json"); w.Code != c.code {
			t.Errorf("%s : %d au lieu de %d (%s)", name, w.Code, c.code, w.Body)
		}
	}
	if len(st.List()) != 1 {
		t.Fatalf("un refus a laissé une trace : %+v", st.List())
	}
	// tick, then clear
	if w := call("PATCH", "/api/shopping/items/"+created.Item.ID, body(`{"done":true}`), "application/json"); w.Code != 200 || !strings.Contains(w.Body.String(), `"done":true`) {
		t.Fatalf("coché : %d %s", w.Code, w.Body)
	}
	if h := s.Home(); !h.Shopping.Items[0].Done {
		t.Fatal("home : pas coché")
	}
	if w := call("POST", "/api/shopping/clear-done", nil, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "1 article retiré") || st.Todo() != 0 || len(st.List()) != 0 {
		t.Fatalf("vider : %d %s", w.Code, w.Body)
	}
	if w := call("POST", "/api/shopping/clear-done", nil, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Aucun article coché") {
		t.Fatalf("vider à vide : %s", w.Body)
	}
	// delete
	w = call("POST", "/api/shopping/items", body(`{"name":"beurre"}`), "application/json")
	json.Unmarshal(w.Body.Bytes(), &created)
	if w := call("DELETE", "/api/shopping/items/"+created.Item.ID, nil, ""); w.Code != 200 || len(st.List()) != 0 {
		t.Fatalf("suppression : %d %s", w.Code, w.Body)
	}
	// apply a reviewed plan
	call("POST", "/api/shopping/items", body(`{"name":"café"}`), "application/json")
	w = call("POST", "/api/shopping/apply", body(`{"add":[{"name":"pain","aisle":"boulangerie"},{"name":"oeufs","qty":"12","aisle":"rayon-inventé"}],"remove":["Café","thé"]}`), "application/json")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "2 articles ajoutés, 1 article retiré, 1 article à retirer absent de la liste") {
		t.Fatalf("plan : %d %s", w.Code, w.Body)
	}
	if st.Todo() != 2 || st.Learned("pain") != "boulangerie" {
		t.Fatalf("après le plan : %+v", st.List())
	}
	// journal: one line per change, none for ticking
	var lines []string
	for _, e := range s.Journal.Recent(50) {
		if e.Scope == "courses" {
			lines = append(lines, e.Text)
		}
	}
	if len(lines) != 7 {
		t.Fatalf("journal (%d) : %q", len(lines), lines)
	}
}

func TestShoppingAuth(t *testing.T) {
	_, st, _ := shopServer(t)
	s, _ := newTestServer(t)
	s.Shopping = st
	h := s.Handler()
	for _, c := range []struct {
		method, path string
		cookie, hdr  bool
		code         int
	}{
		{"POST", "/api/shopping/items", false, true, 401},
		{"POST", "/api/shopping/items", true, false, 403},
		{"PATCH", "/api/shopping/items/x", true, false, 403},
		{"DELETE", "/api/shopping/items/x", false, true, 401},
		{"POST", "/api/shopping/clear-done", true, false, 403},
		{"POST", "/api/shopping/apply", true, false, 403},
		{"POST", "/api/shopping/parse", true, false, 403},
		{"POST", "/api/shopping/voice", false, false, 401},
	} {
		req := httptest.NewRequest(c.method, c.path, body(`{"name":"pain"}`))
		if c.cookie {
			req.AddCookie(&http.Cookie{Name: cookieName, Value: s.Token})
		}
		if c.hdr {
			req.Header.Set("X-Control", "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != c.code {
			t.Errorf("%s %s : %d au lieu de %d", c.method, c.path, w.Code, c.code)
		}
	}
	if st.Todo() != 0 {
		t.Fatal("ajout sans autorisation")
	}
	// the list off: 503, not a crash
	s.Shopping = nil
	req := httptest.NewRequest("POST", "/api/shopping/items", body(`{"name":"pain"}`))
	req.AddCookie(&http.Cookie{Name: cookieName, Value: s.Token})
	req.Header.Set("X-Control", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 503 {
		t.Fatalf("liste absente : %d", w.Code)
	}
	if s.Home().Shopping != nil {
		t.Fatal("home.shopping sans liste")
	}
}

func TestShoppingQuickEntry(t *testing.T) {
	s, st, call := shopServer(t)
	a := &shopAsker{}
	s.Asker = a
	s.Transcriber = fakeTr{text: "il faut du lait et une baguette, enlève le café"}
	s.ShoppingChanged()
	if in := s.Home().Shopping.Input; !in.Text || !in.Audio {
		t.Fatalf("saisie : %+v", in)
	}
	call("POST", "/api/shopping/items", body(`{"name":"Café","aisle":"epicerie"}`), "application/json")
	// typed sentence → plan, nothing changed
	w := call("POST", "/api/shopping/parse", body(`{"text":"du lait et une baguette, enlève le café"}`), "application/json")
	if w.Code != 200 {
		t.Fatalf("phrase : %d %s", w.Code, w.Body)
	}
	var out struct{ Plan shopping.Plan }
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Plan.Add) != 2 || out.Plan.Add[0].Name != "Lait" || len(out.Plan.Remove) != 1 || out.Plan.Transcript == "" || st.Todo() != 1 {
		t.Fatalf("plan : %+v (%d)", out.Plan, st.Todo())
	}
	// the list goes with the question, so « le café » can be matched
	if !strings.Contains(a.tasks[len(a.tasks)-1].Input, `"liste":["Café"]`) {
		t.Fatal("liste actuelle absente du prompt")
	}
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"vide":        {`{"text":"   "}`, 400},
		"trop longue": {`{"text":"` + strings.Repeat("a", shopping.MaxText+1) + `"}`, 400},
		"illisible":   {`{"text":`, 400},
	} {
		if w := call("POST", "/api/shopping/parse", body(c.body), "application/json"); w.Code != c.code {
			t.Errorf("%s : %d", name, w.Code)
		}
	}
	// voice
	w = call("POST", "/api/shopping/voice", bytes.NewReader(make([]byte, 500)), "audio/mp4")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "il faut du lait") {
		t.Fatalf("voix : %d %s", w.Code, w.Body)
	}
	for name, c := range map[string]struct {
		n    int
		ct   string
		code int
	}{
		"pas de l'audio": {500, "text/plain", 415},
		"trop court":     {10, "audio/webm", 400},
		"trop long":      {maxAudio + 1, "audio/webm", 413},
	} {
		if w := call("POST", "/api/shopping/voice", bytes.NewReader(make([]byte, c.n)), c.ct); w.Code != c.code {
			t.Errorf("%s : %d", name, w.Code)
		}
	}
	s.Transcriber = fakeTr{text: strings.Repeat("du lait ", 100)}
	if w := call("POST", "/api/shopping/voice", bytes.NewReader(make([]byte, 500)), "audio/webm"); w.Code != 422 || !strings.Contains(w.Body.String(), "Liste trop longue") {
		t.Errorf("transcription trop longue : %d %s", w.Code, w.Body)
	}
	s.Transcriber = fakeTr{text: "   "}
	if w := call("POST", "/api/shopping/voice", bytes.NewReader(make([]byte, 500)), "audio/webm"); w.Code != 422 {
		t.Errorf("rien entendu : %d", w.Code)
	}
	// model down
	a.err = errors.New("HTTP 502")
	if w := call("POST", "/api/shopping/parse", body(`{"text":"du pain"}`), "application/json"); w.Code != 502 || !strings.Contains(w.Body.String(), "Phrase non comprise") {
		t.Fatalf("modèle absent : %d %s", w.Code, w.Body)
	}
	s.Transcriber = fakeTr{text: "du pain"}
	if w := call("POST", "/api/shopping/voice", bytes.NewReader(make([]byte, 500)), "audio/webm"); w.Code != 502 || !strings.Contains(w.Body.String(), "du pain") {
		t.Fatalf("voix, modèle absent : %d %s", w.Code, w.Body)
	}
}

func TestShoppingClassify(t *testing.T) {
	s, st, call := shopServer(t)
	a := &shopAsker{}
	s.Asker = a
	// several additions in a burst: one question for all. The loop starts
	// after them (the kick waits in its channel), so the test does not
	// depend on how fast the machine adds them.
	for _, n := range []string{"yaourts", "farine", "sucre"} {
		call("POST", "/api/shopping/items", body(`{"name":"`+n+`"}`), "application/json")
	}
	// an item with an aisle given is not asked about
	call("POST", "/api/shopping/items", body(`{"name":"pain","aisle":"boulangerie"}`), "application/json")
	if got := s.Home().Shopping.Sorting; got != "pending" {
		t.Fatalf("en attente : %q", got)
	}
	go s.runClassify(t.Context())
	// the round is over when every screen sees it: nothing « à ranger », nothing pending
	// (the store changes first, home.shopping just after: wait for home)
	sorted := func() bool {
		sh := s.Home().Shopping
		for _, it := range sh.Items {
			if !it.Done && it.Aisle == "" {
				return false
			}
		}
		return sh.Sorting == ""
	}
	if !eventually(sorted) {
		t.Fatalf("pas classés : %+v (%q)", st.Unclassified(), s.Home().Shopping.Sorting)
	}
	if n := a.count("rayons"); n != 1 {
		t.Fatalf("%d questions pour une rafale", n)
	}
	if !strings.Contains(a.tasks[0].Input, "Yaourts") || strings.Contains(a.tasks[0].Input, "Pain") {
		t.Fatalf("question : %q", a.tasks[0].Input)
	}
	var yaourts model.ShopItem
	for _, it := range s.Home().Shopping.Items {
		if it.Name == "Yaourts" {
			yaourts = it
		}
	}
	if yaourts.Aisle != "frais" || st.Learned("yaourts") != "frais" {
		t.Fatalf("rayon : %+v", yaourts)
	}
	// learned: the next time, no question
	st.RemoveByName("yaourts")
	call("POST", "/api/shopping/items", body(`{"name":"Yaourts"}`), "application/json")
	time.Sleep(50 * time.Millisecond)
	if n := a.count("rayons"); n != 1 || len(st.Unclassified()) != 0 {
		t.Fatalf("rayon appris redemandé : %d", n)
	}
	// model down: the items stay « à ranger », the screens are told, nothing breaks
	a.err = errors.New("HTTP 502")
	call("POST", "/api/shopping/items", body(`{"name":"bougies"}`), "application/json")
	eventually(func() bool { return s.Home().Shopping.Sorting == "failed" })
	if len(st.Unclassified()) != 1 || s.Home().Shopping.Sorting != "failed" {
		t.Fatalf("à ranger : %+v (%q)", st.Unclassified(), s.Home().Shopping.Sorting)
	}
	// chosen by hand: nothing left, the state follows at the next round
	a.err = nil
	id := st.Unclassified()[0].ID
	call("PATCH", "/api/shopping/items/"+id, body(`{"aisle":"maison"}`), "application/json")
	if s.Home().Shopping.Sorting != "" || st.Learned("bougies") != "maison" {
		t.Fatalf("après la main : %q", s.Home().Shopping.Sorting)
	}
	// no model: never asked
	s2, st2, call2 := shopServer(t)
	_ = s2
	call2("POST", "/api/shopping/items", body(`{"name":"bougies"}`), "application/json")
	if len(st2.Unclassified()) != 1 {
		t.Fatal("classé sans modèle ?")
	}
}

// eventually waits (5 s at most) for cond, for what a background goroutine
// does: the CI machine can be much slower than a laptop.
func eventually(cond func() bool) bool {
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}
