package shopping

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"ahomelab.io/control/internal/voice"
)

type fakeAsker struct {
	answer string
	err    error
	got    voice.Task
}

func (f *fakeAsker) Ask(_ context.Context, t voice.Task) (json.RawMessage, error) {
	f.got = t
	if f.err != nil {
		return nil, f.err
	}
	return json.RawMessage(f.answer), nil
}

func TestUnderstand(t *testing.T) {
	f := &fakeAsker{answer: `{"add":[{"name":"lait","qty":"2 litres","aisle":"frais"},{"name":" baguette ","qty":"","aisle":"rayon-inventé"},{"name":"LAIT","qty":"3","aisle":"frais"},{"name":"","aisle":"frais"}],"remove":["café","Café",""]}`}
	p, err := Understand(context.Background(), f, "du lait, une baguette, enlève le café", []string{"Café", "Beurre"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Add) != 2 || p.Add[0].Name != "Lait" || p.Add[0].Qty != "3" || p.Add[1].Name != "Baguette" || p.Add[1].Aisle != "" {
		t.Fatalf("ajouts : %+v", p.Add)
	}
	if len(p.Remove) != 1 || p.Remove[0] != "Café" {
		t.Fatalf("retraits : %+v", p.Remove)
	}
	// the sentence and the list are data in the input, never in the system prompt
	var in struct {
		Phrase string   `json:"phrase"`
		Liste  []string `json:"liste"`
	}
	if err := json.Unmarshal([]byte(f.got.Input), &in); err != nil || in.Phrase != "du lait, une baguette, enlève le café" || len(in.Liste) != 2 || in.Liste[0] != "Café" {
		t.Fatalf("entrée : %q %v", f.got.Input, err)
	}
	if f.got.Name != "courses" || strings.Contains(f.got.System, "Beurre") || strings.Contains(f.got.System, "baguette, enlève") ||
		!strings.Contains(f.got.System, "fruits-legumes") || !strings.Contains(f.got.System, "n'exécute jamais") || f.got.Schema == nil || f.got.MaxTokens < 2000 {
		t.Fatalf("tâche : %+v", f.got)
	}
	// a name with a quantity in front: split
	f2 := &fakeAsker{answer: `{"add":[{"name":"2 baguettes","aisle":"boulangerie"}],"remove":[]}`}
	if p, _ := Understand(context.Background(), f2, "x", nil); len(p.Add) != 1 || p.Add[0].Name != "Baguettes" || p.Add[0].Qty != "2" {
		t.Fatalf("quantité en tête : %+v", p.Add)
	}
	if _, _ = Understand(context.Background(), f2, "x", nil); f2.got.Input != `{"liste":[],"phrase":"x"}` {
		t.Fatalf("liste vide : %s", f2.got.Input)
	}
	if _, err := Understand(context.Background(), &fakeAsker{err: errors.New("HTTP 502")}, "x", nil); err == nil {
		t.Fatal("erreur du modèle perdue")
	}
	if _, err := Understand(context.Background(), &fakeAsker{answer: `{"add":"lait"}`}, "x", nil); err == nil {
		t.Fatal("réponse illisible acceptée")
	}
	// caps
	var many Plan
	for i := 0; i < 100; i++ {
		many.Add = append(many.Add, Want{Name: "article " + string(rune('a'+i%26)) + string(rune('a'+i/26))})
		many.Remove = append(many.Remove, "retrait "+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	if n := many.Normalize(); len(n.Add) != MaxBatch || len(n.Remove) != MaxBatch {
		t.Fatalf("plafond : %d %d", len(n.Add), len(n.Remove))
	}
	// the schema is valid JSON with the aisles as an enum
	b, _ := json.Marshal(PlanSchema)
	if !strings.Contains(string(b), `"enum":["fruits-legumes"`) {
		t.Fatalf("schéma : %s", b)
	}
}

func TestClassify(t *testing.T) {
	f := &fakeAsker{answer: `{"items":[{"name":"Yaourts","aisle":"frais"},{"name":"Éponges","aisle":"maison"},{"name":"pas demandé","aisle":"frais"},{"name":"pain","aisle":"nulle-part"}]}`}
	got, err := Classify(context.Background(), f, []string{"yaourts", "eponges", "pain"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[Key("yaourts")] != "frais" || got[Key("éponges")] != "maison" {
		t.Fatalf("%v", got)
	}
	if f.got.Input != `["yaourts","eponges","pain"]` || f.got.Name != "rayons" || f.got.MaxTokens < 200+50*3 {
		t.Fatalf("tâche : %+v", f.got)
	}
	// at most MaxClassify names per question
	many := make([]string, 60)
	for i := range many {
		many[i] = "n" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	Classify(context.Background(), f, many)
	var asked []string
	if json.Unmarshal([]byte(f.got.Input), &asked); len(asked) != MaxClassify {
		t.Fatalf("%d noms dans une question", len(asked))
	}
	if _, err := Classify(context.Background(), &fakeAsker{err: errors.New("x")}, []string{"a"}); err == nil {
		t.Fatal("erreur perdue")
	}
}

func TestApply(t *testing.T) {
	s, _ := Open("")
	lait, _, _ := s.Add("lait", "", "frais", "")
	s.Add("café", "", "", "")
	res, err := s.Apply(Plan{Add: []Want{{Name: "lait", Qty: "2"}, {Name: "baguette", Aisle: "boulangerie"}}, Remove: []string{"café", "thé"}}, "Sara")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Added) != 1 || res.Added[0].Name != "Baguette" || res.Added[0].AddedBy != "Sara" ||
		len(res.Merged) != 1 || res.Merged[0].ID != lait.ID || res.Merged[0].Qty != "2" ||
		len(res.Removed) != 1 || res.Removed[0].Name != "Café" || len(res.Missing) != 1 || res.Missing[0] != "Thé" {
		t.Fatalf("%+v", res)
	}
	if len(s.List()) != 2 {
		t.Fatalf("liste : %+v", s.List())
	}
	// nothing to do: no write
	n := 0
	s.OnChange = func() { n++ }
	if res, err := s.Apply(Plan{Remove: []string{"thé"}}, ""); err != nil || len(res.Missing) != 1 || n != 0 {
		t.Fatalf("rien à faire : %+v %v %d", res, err, n)
	}
	if _, err := s.Apply(Plan{}, ""); err != nil || n != 0 {
		t.Fatal("plan vide")
	}
	// all or nothing: a full list refuses the whole plan, removals included
	full, _ := Open("")
	for i := 0; i < MaxItems; i++ {
		full.Add("article "+string(rune('a'+i%26))+string(rune('a'+i/26)), "", "", "")
	}
	// (a removal makes room for one addition, not two)
	if _, err := full.Apply(Plan{Add: []Want{{Name: "nouveau"}, {Name: "autre nouveau"}}, Remove: []string{"article aa"}}, ""); !errors.Is(err, ErrFull) {
		t.Fatalf("liste pleine : %v", err)
	}
	if len(full.List()) != MaxItems {
		t.Fatalf("retrait gardé malgré le refus : %d", len(full.List()))
	}
}

func TestApplyWriteFailure(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	s.Add("café", "", "", "")
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if os.WriteFile(dir+"/probe", nil, 0o600) == nil {
		t.Skip("écriture encore possible (root ?)")
	}
	if _, err := s.Apply(Plan{Add: []Want{{Name: "pain", Aisle: "boulangerie"}}, Remove: []string{"café"}}, ""); err == nil {
		t.Fatal("échec d'écriture ignoré")
	}
	if l := s.List(); len(l) != 1 || l[0].Name != "Café" || s.Learned("pain") != "" {
		t.Fatalf("changement gardé : %+v", l)
	}
}
