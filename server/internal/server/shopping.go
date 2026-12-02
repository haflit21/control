package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ahomelab.io/control/internal/journal"
	"ahomelab.io/control/internal/model"
	"ahomelab.io/control/internal/shopping"
)

// The household's shopping list: kept by the app (shopping.Store), published
// to every screen as home.shopping, edited by touch, and filled by a typed or
// spoken sentence understood by the same model as the agenda (voice.Asker).
// Items added without an aisle are classified in the background.

// shoppingModel builds home.shopping (nil when the list is off).
func (s *Server) shoppingModel() *model.Shopping {
	if s.Shopping == nil {
		return nil
	}
	sh := &model.Shopping{Items: []model.ShopItem{}, Aisles: make([]model.Aisle, 0, len(shopping.Aisles)),
		Input: model.ShoppingInput{Text: s.Asker != nil, Audio: s.Asker != nil && s.Transcriber != nil}}
	for _, a := range shopping.Aisles {
		sh.Aisles = append(sh.Aisles, model.Aisle{ID: a.ID, Name: a.Name})
	}
	loose := false
	for _, it := range s.Shopping.List() {
		loose = loose || !it.Done && it.Aisle == ""
		sh.Items = append(sh.Items, model.ShopItem{ID: it.ID, Name: it.Name, Qty: it.Qty, Aisle: it.Aisle, Done: it.Done,
			AddedBy: it.AddedBy, CreatedAt: it.CreatedAt, DoneAt: it.DoneAt})
	}
	if loose { // nothing « à ranger » left (placed by hand meanwhile): nothing to say
		sh.Sorting, _ = s.sorting.Load().(string)
	}
	return sh
}

// ShoppingChanged is the store's OnChange: every screen gets the new list.
// The list is read under s.mu (here and in rebuild), so the last writer of
// home.shopping always holds the latest list.
func (s *Server) ShoppingChanged() {
	s.mu.Lock()
	s.home.Shopping = s.shoppingModel()
	s.mu.Unlock()
	s.publishHome()
}

// ---------- automatic aisles ----------

// KickClassify asks for the aisle of the items still « à ranger », a moment
// later so a burst of additions goes in one question (runClassify).
// Non-blocking.
func (s *Server) KickClassify() {
	if s.Asker == nil || s.Shopping == nil {
		return
	}
	s.setSorting("pending")
	select {
	case s.classifyKick <- struct{}{}:
	default:
	}
}

// runClassify answers the kicks until ctx ends (started by Run).
func (s *Server) runClassify(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.classifyKick:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.ClassifyDelay):
		}
		s.classifyNow(ctx)
	}
}

// setSorting publishes the state of the automatic aisles when it changes.
func (s *Server) setSorting(v string) {
	if old, _ := s.sorting.Load().(string); old == v {
		return
	}
	s.sorting.Store(v)
	s.ShoppingChanged()
}

// classifyNow asks the aisles of the items « à ranger », MaxClassify names per
// question, a few questions at most per round.
func (s *Server) classifyNow(ctx context.Context) {
	for round := 0; round < 4; round++ {
		seen := map[string]bool{}
		var names []string
		for _, it := range s.Shopping.Unclassified() {
			if k := shopping.Key(it.Name); !seen[k] && len(names) < shopping.MaxClassify {
				seen[k] = true
				names = append(names, it.Name)
			}
		}
		if len(names) == 0 {
			s.setSorting("")
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		got, err := shopping.Classify(cctx, s.Asker, names)
		cancel()
		if err != nil {
			log.Printf("courses : rayons non trouvés (%d article(s)) : %v", len(names), err)
			s.setSorting("failed")
			return
		}
		n, err := s.Shopping.ApplyAisles(got)
		if err != nil {
			log.Printf("courses : rayons non enregistrés : %v", err)
			s.setSorting("failed")
			return
		}
		if n > 0 {
			log.Printf("courses : %d article(s) rangé(s) par rayon", n)
		}
		if n == 0 { // the model placed none of them: leave them to a hand choice
			s.setSorting("failed")
			return
		}
	}
	if len(s.Shopping.Unclassified()) > 0 {
		s.setSorting("failed")
	} else {
		s.setSorting("")
	}
}

// ---------- by touch ----------

func (s *Server) shoppingReady(w http.ResponseWriter) bool {
	if s.Shopping == nil {
		fail(w, http.StatusServiceUnavailable, "Liste de courses indisponible", "le dossier d'état n'est pas accessible en écriture")
		return false
	}
	return true
}

// shopFail answers a store error: refusals in 400 / 404 / 409, the rest in
// 500 (logged; the client gets no path of the state dir).
func shopFail(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, shopping.ErrNotFound):
		fail(w, http.StatusNotFound, "Article introuvable", "il a peut-être été retiré depuis un autre écran")
	case errors.Is(err, shopping.ErrFull):
		fail(w, http.StatusConflict, capitalize(err.Error()), "")
	case errors.Is(err, shopping.ErrNameRequired), errors.Is(err, shopping.ErrUnknownAisle):
		fail(w, http.StatusBadRequest, capitalize(err.Error()), "")
	default:
		log.Printf("courses : %s : %v", strings.ToLower(what), err)
		fail(w, http.StatusInternalServerError, what, "écriture impossible dans le dossier d'état du serveur")
	}
}

func readBody(w http.ResponseWriter, r *http.Request, max int64, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, max)).Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "Requête illisible", err.Error())
		return false
	}
	return true
}

// shopAdd: POST /api/shopping/items {name, qty, aisle} → {item, merged}.
func (s *Server) shopAdd(w http.ResponseWriter, r *http.Request) {
	if !s.shoppingReady(w) {
		return
	}
	var in struct {
		Name  string `json:"name"`
		Qty   string `json:"qty"`
		Aisle string `json:"aisle"`
	}
	if !readBody(w, r, 4<<10, &in) {
		return
	}
	it, merged, err := s.Shopping.Add(in.Name, in.Qty, in.Aisle, s.userOf(r))
	if err != nil {
		shopFail(w, err, "Article non enregistré")
		return
	}
	if it.Aisle == "" {
		s.KickClassify()
	}
	msg := "Ajouté à la liste"
	if merged {
		msg = "Déjà sur la liste"
	}
	s.record(r, journal.Entry{Scope: "courses", Target: it.ID, Action: "add", Text: "Courses : " + itemText(it) + " ajouté", OK: true})
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "message": msg, "item": it, "merged": merged})
}

// shopUpdate: PATCH /api/shopping/items/{id} {name?, qty?, aisle?, done?}.
func (s *Server) shopUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.shoppingReady(w) {
		return
	}
	var p shopping.Patch
	if !readBody(w, r, 4<<10, &p) {
		return
	}
	it, err := s.Shopping.Update(r.PathValue("id"), p)
	if err != nil {
		shopFail(w, err, "Article non enregistré")
		return
	}
	// ticking items off in the shop is not worth a line of the journal each
	if p.Name != nil || p.Qty != nil || p.Aisle != nil {
		s.record(r, journal.Entry{Scope: "courses", Target: it.ID, Action: "update", Text: "Courses : " + itemText(it) + " modifié", OK: true})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
}

// shopDelete: DELETE /api/shopping/items/{id}.
func (s *Server) shopDelete(w http.ResponseWriter, r *http.Request) {
	if !s.shoppingReady(w) {
		return
	}
	it, err := s.Shopping.Delete(r.PathValue("id"))
	if err != nil {
		shopFail(w, err, "Suppression impossible")
		return
	}
	s.record(r, journal.Entry{Scope: "courses", Target: it.ID, Action: "delete", Text: "Courses : " + itemText(it) + " retiré", OK: true})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Retiré de la liste"})
}

// shopClearDone: POST /api/shopping/clear-done → {removed}.
func (s *Server) shopClearDone(w http.ResponseWriter, r *http.Request) {
	if !s.shoppingReady(w) {
		return
	}
	n, err := s.Shopping.ClearDone()
	if err != nil {
		shopFail(w, err, "Liste non vidée")
		return
	}
	msg := "Aucun article coché"
	if n > 0 {
		msg = howMany(n, "article retiré", "articles retirés")
		s.record(r, journal.Entry{Scope: "courses", Action: "clear", Text: "Courses : " + msg, OK: true})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg, "removed": n})
}

// shopApply: POST /api/shopping/apply {add:[{name, qty, aisle}], remove:[name]}
// → {result}: a plan reviewed on screen, applied in one go.
func (s *Server) shopApply(w http.ResponseWriter, r *http.Request) {
	if !s.shoppingReady(w) {
		return
	}
	var p shopping.Plan
	if !readBody(w, r, 32<<10, &p) {
		return
	}
	if len(p.Add) > shopping.MaxBatch || len(p.Remove) > shopping.MaxBatch {
		fail(w, http.StatusBadRequest, "Trop d'articles d'un coup", strconv.Itoa(shopping.MaxBatch)+" au plus")
		return
	}
	res, err := s.Shopping.Apply(p, s.userOf(r))
	if err != nil {
		shopFail(w, err, "Liste non modifiée")
		return
	}
	for _, it := range append(append([]shopping.Item{}, res.Added...), res.Merged...) {
		if it.Aisle == "" {
			s.KickClassify()
			break
		}
	}
	msg := applyText(res)
	if len(res.Added)+len(res.Merged)+len(res.Removed) > 0 {
		s.record(r, journal.Entry{Scope: "courses", Action: "apply", Text: "Courses : " + msg, OK: true})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg, "result": res})
}

// ---------- typed sentence or voice ----------

func (s *Server) todoNames() []string {
	var names []string
	for _, it := range s.Shopping.List() {
		if !it.Done {
			names = append(names, it.Name)
		}
	}
	return names
}

func (s *Server) shopUnderstand(ctx context.Context, text string) (shopping.Plan, error) {
	uctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	p, err := shopping.Understand(uctx, s.Asker, text, s.todoNames())
	if err != nil {
		return shopping.Plan{}, err
	}
	p.Transcript = shopping.Clean(text, shopping.MaxText)
	return p, nil
}

// shopParse: POST /api/shopping/parse {text} → {plan}. Nothing is changed.
func (s *Server) shopParse(w http.ResponseWriter, r *http.Request) {
	if !s.shoppingReady(w) {
		return
	}
	if s.Asker == nil {
		fail(w, http.StatusNotImplemented, "Saisie rapide non configurée", "agenda.voice.understand dans control.yaml")
		return
	}
	var q struct {
		Text string `json:"text"`
	}
	if !readBody(w, r, 8<<10, &q) {
		return
	}
	text := strings.TrimSpace(q.Text)
	if text == "" {
		fail(w, http.StatusBadRequest, "Phrase vide", "")
		return
	}
	if len([]rune(text)) > shopping.MaxText {
		fail(w, http.StatusBadRequest, "Phrase trop longue", strconv.Itoa(shopping.MaxText)+" caractères au plus")
		return
	}
	t0 := time.Now()
	p, err := s.shopUnderstand(r.Context(), text)
	if err != nil {
		log.Printf("courses : compréhension impossible : %v", err)
		fail(w, http.StatusBadGateway, "Phrase non comprise", err.Error())
		return
	}
	log.Printf("courses : phrase comprise en %s", time.Since(t0).Round(100*time.Millisecond))
	writeJSON(w, http.StatusOK, map[string]any{"plan": p})
}

// shopVoice: POST /api/shopping/voice (body = the recording) → {plan}. The
// audio is only held in memory for the request, never stored.
func (s *Server) shopVoice(w http.ResponseWriter, r *http.Request) {
	if !s.shoppingReady(w) {
		return
	}
	if s.Transcriber == nil || s.Asker == nil {
		fail(w, http.StatusNotImplemented, "Saisie vocale non configurée", "agenda.voice.transcribe et understand dans control.yaml")
		return
	}
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "audio/") && !strings.HasPrefix(ct, "video/") { // Safari labels m4a recordings video/mp4 at times
		fail(w, http.StatusUnsupportedMediaType, "Format audio attendu", ct)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxAudio+1))
	if err != nil {
		fail(w, http.StatusBadRequest, "Enregistrement illisible", err.Error())
		return
	}
	if len(body) > maxAudio {
		fail(w, http.StatusRequestEntityTooLarge, "Enregistrement trop long", "une phrase suffit")
		return
	}
	if len(body) < 200 {
		fail(w, http.StatusBadRequest, "Enregistrement vide", "")
		return
	}
	t0 := time.Now()
	tctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	text, err := s.Transcriber.Transcribe(tctx, bytes.NewReader(body), ct)
	cancel()
	if err != nil {
		log.Printf("courses : transcription impossible : %v", err)
		fail(w, http.StatusBadGateway, "Transcription impossible", err.Error())
		return
	}
	if text = strings.TrimSpace(text); text == "" {
		fail(w, http.StatusUnprocessableEntity, "Rien entendu", "réessaie un peu plus près du micro")
		return
	}
	if len([]rune(text)) > shopping.MaxText {
		fail(w, http.StatusUnprocessableEntity, "Liste trop longue", "dicte-la en plusieurs fois")
		return
	}
	t1 := time.Now()
	p, err := s.shopUnderstand(r.Context(), text)
	if err != nil {
		log.Printf("courses : compréhension impossible : %v", err)
		fail(w, http.StatusBadGateway, "Phrase entendue mais pas comprise", "« "+shopping.Clean(text, 120)+" » : "+err.Error())
		return
	}
	log.Printf("courses : voix transcrite en %s, comprise en %s", t1.Sub(t0).Round(100*time.Millisecond), time.Since(t1).Round(100*time.Millisecond))
	writeJSON(w, http.StatusOK, map[string]any{"plan": p})
}

// ---------- texts ----------

func itemText(it shopping.Item) string {
	if it.Qty != "" {
		return it.Name + " (" + it.Qty + ")"
	}
	return it.Name
}

func howMany(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func applyText(res shopping.Result) string {
	var parts []string
	if n := len(res.Added); n > 0 {
		parts = append(parts, howMany(n, "article ajouté", "articles ajoutés"))
	}
	if n := len(res.Merged); n > 0 {
		parts = append(parts, howMany(n, "article déjà sur la liste", "articles déjà sur la liste"))
	}
	if n := len(res.Removed); n > 0 {
		parts = append(parts, howMany(n, "article retiré", "articles retirés"))
	}
	if n := len(res.Missing); n > 0 {
		parts = append(parts, howMany(n, "article à retirer absent de la liste", "articles à retirer absents de la liste"))
	}
	if len(parts) == 0 {
		return "Rien à changer"
	}
	return capitalize(strings.Join(parts, ", "))
}
