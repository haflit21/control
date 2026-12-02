package demo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"

	"ahomelab.io/control/internal/shopping"
	"ahomelab.io/control/internal/voice"
)

// The shopping list in demo mode: a few items, and stand-ins for the model and
// the speech service so quick entry can be tried without them.

// SeedShopping fills an in-memory list.
func SeedShopping(st *shopping.Store) {
	_, _ = st.Apply(shopping.Plan{Add: []shopping.Want{
		{Name: "Lait demi-écrémé", Qty: "2 litres", Aisle: "frais"},
		{Name: "Bananes", Aisle: "fruits-legumes"},
		{Name: "Tomates cerises", Qty: "1 barquette", Aisle: "fruits-legumes"},
		{Name: "Baguette", Qty: "2", Aisle: "boulangerie"},
		{Name: "Pâtes", Aisle: "epicerie"},
		{Name: "Couches taille 4", Aisle: "bebe"},
		{Name: "Liquide vaisselle", Aisle: "maison"},
		{Name: "Petits pois", Aisle: "surgeles"},
	}}, "Démo")
	if it, _, err := st.Add("Café moulu", "", "epicerie", "Démo"); err == nil {
		done := true
		_, _ = st.Update(it.ID, shopping.Patch{Done: &done})
	}
}

// Transcriber hears the same sentence whatever is said.
type Transcriber struct{}

func (Transcriber) Transcribe(_ context.Context, audio io.Reader, _ string) (string, error) {
	if audio != nil {
		_, _ = io.Copy(io.Discard, audio)
	}
	return "Il faut du lait, deux baguettes et du papier toilette, et enlève les pâtes", nil
}

// Asker answers the shopping tasks with a few rules (no model in demo).
type Asker struct{}

var demoAisles = map[string]string{
	"lait": "frais", "beurre": "frais", "yaourt": "frais", "fromage": "frais", "oeuf": "frais", "creme": "frais", "jambon": "frais",
	"pomme": "fruits-legumes", "banane": "fruits-legumes", "tomate": "fruits-legumes", "salade": "fruits-legumes", "carotte": "fruits-legumes", "oignon": "fruits-legumes",
	"baguette": "boulangerie", "pain": "boulangerie", "croissant": "boulangerie",
	"poulet": "boucherie", "steak": "boucherie", "saumon": "boucherie", "poisson": "boucherie",
	"pate": "epicerie", "riz": "epicerie", "cafe": "epicerie", "the": "epicerie", "sucre": "epicerie", "farine": "epicerie", "huile": "epicerie",
	"eau": "boissons", "jus": "boissons", "biere": "boissons", "vin": "boissons",
	"glace": "surgeles", "surgele": "surgeles", "petits pois": "surgeles",
	"shampoing": "hygiene", "dentifrice": "hygiene", "savon": "hygiene", "gel douche": "hygiene",
	"papier toilette": "maison", "lessive": "maison", "eponge": "maison", "sac poubelle": "maison", "liquide vaisselle": "maison",
	"couche": "bebe", "lingette": "bebe", "lait infantile": "bebe", "compote": "bebe",
}

func aisleOf(name string) string {
	k := shopping.Key(name)
	best, n := "autre", 0
	for w, a := range demoAisles {
		if w = shopping.Key(w); strings.Contains(" "+k+" ", " "+w+" ") && len(w) > n { // whole words: « gâteau » is not « eau »
			best, n = a, len(w)
		}
	}
	return best
}

var (
	demoRemove = regexp.MustCompile(`(?i)\b(?:enlève|enleve|retire|plus besoin d[e'’]?)\s+`)
	demoSplit  = regexp.MustCompile(`(?i)\s*(?:,|;|\bet\b|\bpuis\b)\s*`)
	demoNoise  = regexp.MustCompile(`(?i)^(?:il (?:me |nous )?faut|ajoute|rajoute|achète|achete|prends?|on a besoin d[e'’]?)\s+`)
	demoDet    = regexp.MustCompile(`(?i)^(?:du |de la |de l['’]|des |de |d['’]|le |la |les |l['’]|un |une )`)
	demoQty    = regexp.MustCompile(`(?i)^(\d+|deux|trois|quatre|cinq|six|dix|douze)\s+`)
	demoWords  = map[string]string{"deux": "2", "trois": "3", "quatre": "4", "cinq": "5", "six": "6", "dix": "10", "douze": "12"}
)

func (Asker) Ask(_ context.Context, t voice.Task) (json.RawMessage, error) {
	switch t.Name {
	case "rayons":
		var out struct {
			Items []map[string]string `json:"items"`
		}
		var names []string
		if err := json.Unmarshal([]byte(t.Input), &names); err != nil {
			return nil, err
		}
		for _, n := range names {
			if n = strings.TrimSpace(n); n != "" {
				out.Items = append(out.Items, map[string]string{"name": n, "aisle": aisleOf(n)})
			}
		}
		return json.Marshal(out)
	case "courses":
		plan := shopping.Plan{Add: []shopping.Want{}, Remove: []string{}}
		var in struct {
			Phrase string `json:"phrase"`
		}
		if err := json.Unmarshal([]byte(t.Input), &in); err != nil {
			return nil, err
		}
		text := in.Phrase
		var removing []string
		if loc := demoRemove.FindStringIndex(text); loc != nil {
			removing = demoSplit.Split(text[loc[1]:], -1)
			text = text[:loc[0]]
		}
		for _, part := range demoSplit.Split(text, -1) {
			part = demoDet.ReplaceAllString(demoNoise.ReplaceAllString(strings.TrimSpace(part), ""), "")
			qty := ""
			if m := demoQty.FindStringSubmatch(part); m != nil {
				qty = m[1]
				if d, ok := demoWords[strings.ToLower(qty)]; ok {
					qty = d
				}
				part = part[len(m[0]):]
			}
			if part = strings.TrimSpace(part); part != "" {
				plan.Add = append(plan.Add, shopping.Want{Name: part, Qty: qty, Aisle: aisleOf(part)})
			}
		}
		for _, part := range removing {
			if part = strings.TrimSpace(demoDet.ReplaceAllString(strings.TrimSpace(part), "")); part != "" {
				plan.Remove = append(plan.Remove, part)
			}
		}
		return json.Marshal(plan)
	}
	return nil, errors.New("démo : saisie rapide de l'agenda non simulée")
}
