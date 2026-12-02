package demo

import (
	"context"
	"testing"

	"ahomelab.io/control/internal/shopping"
)

func TestDemoShopping(t *testing.T) {
	text, _ := Transcriber{}.Transcribe(context.Background(), nil, "audio/webm")
	p, err := shopping.Understand(context.Background(), Asker{}, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Add) != 3 || p.Add[0].Name != "Lait" || p.Add[0].Aisle != "frais" || p.Add[1].Name != "Baguettes" || p.Add[1].Qty != "2" ||
		p.Add[2].Aisle != "maison" || len(p.Remove) != 1 || p.Remove[0] != "Pâtes" {
		t.Fatalf("%+v", p)
	}
	got, err := shopping.Classify(context.Background(), Asker{}, []string{"Yaourts nature", "Bougies"})
	if err != nil || got[shopping.Key("yaourts nature")] != "frais" || got[shopping.Key("bougies")] != "autre" {
		t.Fatalf("%v %v", got, err)
	}
	st, _ := shopping.Open("")
	SeedShopping(st)
	if st.Todo() != 8 || len(st.List()) != 9 {
		t.Fatalf("%d %d", st.Todo(), len(st.List()))
	}
}

func TestDemoAislesWholeWords(t *testing.T) {
	for name, want := range map[string]string{"Gâteau": "autre", "Laitue": "autre", "Eau gazeuse": "boissons", "Lait demi-écrémé": "frais", "Petits pois": "surgeles"} {
		if got := aisleOf(name); got != want {
			t.Errorf("%s : %s au lieu de %s", name, got, want)
		}
	}
}
