package shopping

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func clock(s *Store, t time.Time) *time.Time {
	now := t
	s.now = func() time.Time { return now }
	return &now
}

func TestKeyAndClean(t *testing.T) {
	for _, pair := range [][2]string{
		{"Œufs", "oeufs"}, {"  œufs ", "oeufs"}, {"Pâtes", "pates"}, {"crème  fraîche", "creme fraiche"},
		{"Liquide\tvaisselle", "liquide vaisselle"}, {"PAIN DE MIE", "pain de mie"},
		{"Baguettes", "baguette"}, {"oeuf", "Œufs"}, {"Petits pois", "petit pois"}, {"choux", "chou"}, {"cafés", "Café"},
	} {
		if Key(pair[0]) != Key(pair[1]) {
			t.Errorf("%q et %q devraient être le même article (%q, %q)", pair[0], pair[1], Key(pair[0]), Key(pair[1]))
		}
	}
	for _, pair := range [][2]string{{"Lait", "Laitue"}, {"Pâtes", "Pâté"}, {"Rosé", "Roses"}, {"thé", "the"}} {
		if Key(pair[0]) == Key(pair[1]) {
			t.Errorf("%q et %q confondus (%q)", pair[0], pair[1], Key(pair[0]))
		}
	}
	for in, want := range map[string][2]string{
		"2 baguettes": {"baguettes", "2"}, "500 g farine": {"farine", "500 g"}, "x3 yaourts": {"yaourts", "3"},
		"1,5 l lait": {"lait", "1,5 l"}, "Lait": {"Lait", ""}, "7up": {"7up", ""}, "3": {"3", ""},
	} {
		if n, q := SplitQty(in, ""); n != want[0] || q != want[1] {
			t.Errorf("SplitQty(%q) = %q, %q", in, n, q)
		}
	}
	if n, q := SplitQty("2 baguettes", "4"); n != "2 baguettes" || q != "4" {
		t.Error("quantité donnée à part écrasée")
	}
	if got := Clean("Mac\x1b[31m‮Pain", 0); strings.ContainsAny(got, "\x1b‮") {
		t.Fatalf("caractère de contrôle gardé : %q", got)
	}
	if got := Clean(strings.Repeat("é", 100), MaxName); len([]rune(got)) != MaxName {
		t.Fatalf("coupé à %d", len([]rune(got)))
	}
	if Capitalize("œufs") != "Œufs" || Capitalize("") != "" {
		t.Fatal("majuscule")
	}
}

func TestAddMergeAndValidate(t *testing.T) {
	s, _ := Open("")
	clock(s, time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC))
	it, merged, err := s.Add("  lait  ", "", "frais", "Abdelhak")
	if err != nil || merged || it.Name != "Lait" || it.Aisle != "frais" || it.AddedBy != "Abdelhak" || it.ID == "" {
		t.Fatalf("ajout : %+v %v %v", it, merged, err)
	}
	// the same name, still to buy: one line, the quantity follows
	again, merged, err := s.Add("LAIT", "2 litres", "", "Sara")
	if err != nil || !merged || again.ID != it.ID || again.Qty != "2 litres" || len(s.List()) != 1 {
		t.Fatalf("fusion : %+v %v %v (%d)", again, merged, err, len(s.List()))
	}
	// without a quantity, the one given before stays
	if again, _, _ = s.Add("lait", "", "", ""); again.Qty != "2 litres" {
		t.Fatalf("quantité perdue : %q", again.Qty)
	}
	// refused
	for name, call := range map[string]func() error{
		"nom vide":      func() error { _, _, err := s.Add("   ", "", "", ""); return err },
		"nom invisible": func() error { _, _, err := s.Add("​\x07", "", "", ""); return err },
		"rayon inconnu": func() error { _, _, err := s.Add("pain", "", "rayon-x", ""); return err },
		"rayon inventé": func() error { _, _, err := s.Add("pain", "", "../../etc", ""); return err },
	} {
		if call() == nil {
			t.Errorf("%s : accepté", name)
		}
	}
	if len(s.List()) != 1 {
		t.Fatalf("un refus a laissé une trace : %d articles", len(s.List()))
	}
}

func TestDoneComesBackAndClear(t *testing.T) {
	s, _ := Open("")
	now := clock(s, time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC))
	it, _, _ := s.Add("pain", "", "boulangerie", "")
	done := true
	if it, err := s.Update(it.ID, Patch{Done: &done}); err != nil || !it.Done || it.DoneAt == nil {
		t.Fatalf("coché : %+v %v", it, err)
	}
	// bought, needed again: back to buy, same line, no stale quantity
	back, merged, err := s.Add("Pain", "", "", "")
	if err != nil || merged || back.ID != it.ID || back.Done || back.DoneAt != nil {
		t.Fatalf("revenu : %+v %v %v", back, merged, err)
	}
	s.Update(it.ID, Patch{Done: &done})
	s.Add("beurre", "", "", "")
	list := s.List()
	if len(list) != 2 || list[0].Name != "Beurre" || !list[1].Done {
		t.Fatalf("ordre : %+v", list)
	}
	if n, err := s.ClearDone(); n != 1 || err != nil || len(s.List()) != 1 {
		t.Fatalf("vider : %d %v (%d)", n, err, len(s.List()))
	}
	if n, _ := s.ClearDone(); n != 0 {
		t.Fatal("deuxième vidage")
	}
	// done items are forgotten after a week
	b, _, _ := s.Add("beurre", "", "", "")
	s.Update(b.ID, Patch{Done: &done})
	*now = now.Add(8 * 24 * time.Hour)
	if len(s.List()) != 0 {
		t.Fatalf("article coché il y a 8 jours encore là : %+v", s.List())
	}
}

func TestUpdateAndLearn(t *testing.T) {
	s, _ := Open("")
	clock(s, time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC))
	it, _, _ := s.Add("yaourts", "", "", "")
	if it.Aisle != "" || len(s.Unclassified()) != 1 {
		t.Fatalf("sans rayon : %+v", it)
	}
	if n, err := s.ApplyAisles(map[string]string{Key("Yaourts"): "frais", "autre-chose": "frais"}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if s.Learned("Yaourts") != "frais" || len(s.Unclassified()) != 0 {
		t.Fatal("rayon non retenu")
	}
	// a correction by hand wins, and is remembered
	a := "epicerie"
	if it, err := s.Update(it.ID, Patch{Aisle: &a}); err != nil || it.Aisle != "epicerie" || s.Learned("yaourts") != "epicerie" {
		t.Fatalf("correction : %+v %v", it, err)
	}
	// the server classifying later does not undo it
	if n, err := s.ApplyAisles(map[string]string{Key("yaourts"): "frais"}); err != nil || n != 0 || s.Learned("yaourts") != "epicerie" {
		t.Fatal("classement automatique par-dessus la main")
	}
	// next time, the learned aisle comes at once
	s.Delete(it.ID)
	if it, _, _ := s.Add("Yaourts", "", "", ""); it.Aisle != "epicerie" {
		t.Fatalf("rayon appris non repris : %q", it.Aisle)
	}
	// a guess never replaces a hand choice, even through a plan
	s.Apply(Plan{Add: []Want{{Name: "yaourts", Aisle: "frais"}}}, "")
	if it, _ := s.Get(it.ID); s.Learned("yaourts") != "epicerie" {
		t.Fatalf("plan par-dessus la main : %+v", it)
	}
	// « Autre » chosen by hand is a choice like another
	o := "autre"
	it2, _, _ := s.Add("yaourts", "", "", "")
	s.Update(it2.ID, Patch{Aisle: &o})
	if s.Learned("yaourts") != "autre" {
		t.Fatal("autre choisi à la main non retenu")
	}
	// but « Autre » guessed never replaces a real guess
	s.Add("piles", "", "", "")
	s.ApplyAisles(map[string]string{Key("piles"): "maison"})
	s.Apply(Plan{Add: []Want{{Name: "piles", Aisle: "autre"}}}, "")
	if s.Learned("piles") != "maison" {
		t.Fatal("autre deviné a remplacé un rayon")
	}
	// refused
	empty, bad := "  ", "nulle-part"
	if _, err := s.Update(it2.ID, Patch{Name: &empty}); err == nil {
		t.Error("nom vide accepté")
	}
	if _, err := s.Update(it2.ID, Patch{Aisle: &bad}); err == nil {
		t.Error("rayon inconnu accepté")
	}
	if _, err := s.Update("nope", Patch{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("article inconnu : %v", err)
	}
	if n, _ := s.ApplyAisles(map[string]string{Key("yaourts"): "nulle-part"}); n != 0 {
		t.Error("classement inconnu accepté")
	}
	if _, err := s.Delete("nope"); !errors.Is(err, ErrNotFound) {
		t.Error("suppression d'un inconnu")
	}
}

func TestRemoveByName(t *testing.T) {
	s, _ := Open("")
	s.Add("Lait", "", "", "")
	if _, ok, _ := s.RemoveByName("café"); ok {
		t.Fatal("article absent retiré")
	}
	if it, ok, err := s.RemoveByName("LAIT"); !ok || err != nil || it.Name != "Lait" || len(s.List()) != 0 {
		t.Fatalf("retrait : %+v %v %v", it, ok, err)
	}
	if _, ok, _ := s.RemoveByName("   "); ok {
		t.Fatal("nom vide")
	}
}

func TestLimits(t *testing.T) {
	s, _ := Open("")
	for i := 0; i < MaxItems; i++ {
		if _, _, err := s.Add("article "+strings.Repeat("x", i%5)+string(rune('a'+i%26))+string(rune('a'+i/26)), "", "", ""); err != nil {
			t.Fatalf("%d : %v", i, err)
		}
	}
	if _, _, err := s.Add("un de trop", "", "", ""); !errors.Is(err, ErrFull) {
		t.Fatalf("liste pleine : %v", err)
	}
	// an item already there is still merged
	if _, merged, err := s.Add("article aa", "3", "", ""); err != nil || !merged {
		t.Fatalf("fusion sur liste pleine : %v %v", merged, err)
	}
}

func TestPersistence(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	s.OnChange = func() { n++ }
	it, _, _ := s.Add("café", "1 paquet", "", "Sara")
	s.ApplyAisles(map[string]string{Key(it.Name): "epicerie"})
	if n != 2 {
		t.Fatalf("OnChange appelé %d fois", n)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if l := again.List(); len(l) != 1 || l[0].Name != "Café" || l[0].Qty != "1 paquet" || l[0].Aisle != "epicerie" || l[0].AddedBy != "Sara" {
		t.Fatalf("relu : %+v", l)
	}
	if again.Learned("Café") != "epicerie" {
		t.Fatal("rayon appris perdu")
	}
	if st, _ := os.Stat(filepath.Join(dir, fileName)); st.Mode().Perm() != 0o600 {
		t.Fatalf("droits %v", st.Mode().Perm())
	}
	// an unknown aisle in the file is not kept
	os.WriteFile(filepath.Join(dir, fileName), []byte(`{"items":[{"id":"a","name":"Pain","aisle":"x"},{"id":"","name":"sans id"}],"learned":{"x":{"aisle":"nulle-part"},"y":{"aisle":"frais","hand":true}}}`), 0o600)
	if s3, err := Open(dir); err != nil || s3.Learned("x") != "" || s3.Learned("y") != "frais" || len(s3.List()) != 1 || s3.List()[0].Aisle != "" {
		t.Fatalf("relu : %v %+v", err, s3.List())
	}
	// a broken file is set aside: the list starts empty, the file is kept
	os.WriteFile(filepath.Join(dir, fileName), []byte("{"), 0o600)
	s4, err := Open(dir)
	if err != nil || len(s4.List()) != 0 {
		t.Fatalf("fichier illisible : %v", err)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, fileName+".broken-*")); len(m) != 1 {
		t.Fatalf("fichier illisible non mis de côté : %v", m)
	}
	if _, _, err := s4.Add("pain", "", "", ""); err != nil {
		t.Fatalf("liste repartie : %v", err)
	}
}

func TestWriteFailureLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	it, _, _ := s.Add("pain", "", "", "")
	// the directory becomes unwritable: every change fails and is rolled back
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if os.WriteFile(filepath.Join(dir, "probe"), nil, 0o600) == nil {
		t.Skip("écriture encore possible (root ?)")
	}
	if _, _, err := s.Add("beurre", "", "", ""); err == nil || len(s.List()) != 1 {
		t.Fatal("ajout gardé malgré l'échec")
	}
	if _, merged, err := s.Add("pain", "4", "", ""); err == nil || merged {
		t.Fatal("fusion gardée")
	}
	if got, _ := s.Get(it.ID); got.Qty != "" {
		t.Fatalf("quantité gardée : %q", got.Qty)
	}
	a := "boulangerie"
	if _, err := s.Update(it.ID, Patch{Aisle: &a}); err == nil || s.Learned("pain") != "" {
		t.Fatal("rayon appris malgré l'échec")
	}
	if _, err := s.ApplyAisles(map[string]string{"pain": "boulangerie"}); err == nil || s.Learned("pain") != "" {
		t.Fatal("classement gardé malgré l'échec")
	}
	if _, err := s.Delete(it.ID); err == nil || len(s.List()) != 1 {
		t.Fatal("suppression gardée")
	}
	if _, ok, err := s.RemoveByName("pain"); ok || err == nil || len(s.List()) != 1 {
		t.Fatal("retrait gardé")
	}
}

func TestConcurrent(t *testing.T) {
	s, _ := Open(t.TempDir())
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			it, _, err := s.Add("lait", "", "", "")
			if err != nil {
				t.Error(err)
				return
			}
			done := true
			s.Update(it.ID, Patch{Done: &done})
			_ = s.List()
		}()
	}
	wg.Wait()
	if l := s.List(); len(l) != 1 {
		t.Fatalf("%d lignes pour un même article", len(l))
	}
}

func TestQuantityInName(t *testing.T) {
	s, _ := Open("")
	s.Add("Baguette", "", "boulangerie", "")
	it, merged, err := s.Add("2 baguettes", "", "", "")
	if err != nil || !merged || it.Name != "Baguette" || it.Qty != "2" || len(s.List()) != 1 {
		t.Fatalf("%+v %v %v", it, merged, err)
	}
}

func TestLimitsCannotBeDodged(t *testing.T) {
	s, _ := Open("")
	done := true
	first, _, _ := s.Add("premier", "", "", "")
	s.Update(first.ID, Patch{Done: &done})
	for i := 0; i < MaxItems; i++ {
		if _, _, err := s.Add("article "+string(rune('a'+i%26))+string(rune('a'+i/26)), "", "", ""); err != nil {
			t.Fatalf("%d : %v", i, err)
		}
	}
	// a bought item back on a full list, by adding it again or by unticking it
	if _, _, err := s.Add("premier", "", "", ""); !errors.Is(err, ErrFull) {
		t.Fatalf("rajout : %v", err)
	}
	notDone := false
	if _, err := s.Update(first.ID, Patch{Done: &notDone}); !errors.Is(err, ErrFull) {
		t.Fatalf("décoché : %v", err)
	}
	if s.Todo() != MaxItems {
		t.Fatalf("%d à acheter", s.Todo())
	}
}

func TestUpdateRenameFailure(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	it, _, _ := s.Add("Lait", "", "frais", "")
	s.Add("Piles", "", "maison", "")
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if os.WriteFile(filepath.Join(dir, "probe"), nil, 0o600) == nil {
		t.Skip("écriture encore possible (root ?)")
	}
	name, aisle := "Piles", "bebe"
	if _, err := s.Update(it.ID, Patch{Name: &name, Aisle: &aisle}); err == nil {
		t.Fatal("échec d'écriture ignoré")
	}
	if got, _ := s.Get(it.ID); got.Name != "Lait" || got.Aisle != "frais" || s.Learned("lait") != "frais" || s.Learned("piles") != "maison" {
		t.Fatalf("retour arrière : %+v lait=%s piles=%s", got, s.Learned("lait"), s.Learned("piles"))
	}
	os.Chmod(dir, 0o700)
	again, _ := Open(dir)
	if again.Learned("piles") != "maison" || len(again.List()) != 2 {
		t.Fatal("disque et mémoire en désaccord")
	}
}
