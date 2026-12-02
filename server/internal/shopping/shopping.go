// Package shopping is the household's shopping list, kept by the app: one list
// for everybody, written from the interface (typed, or a spoken sentence
// understood by the voice package), stored as JSON in the state dir.
//
// Items are grouped by aisle. An item added without an aisle is « à ranger »
// (Aisle "") until the server classifies it. The aisle of a name is
// remembered: chosen by hand, it always wins; guessed by the model, it is
// reused (no question asked again) until a hand choice replaces it.
package shopping

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Aisle is one section of the shop. The order of Aisles is the order on screen.
type Aisle struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

var Aisles = []Aisle{
	{"fruits-legumes", "Fruits et légumes"},
	{"frais", "Frais"},
	{"boucherie", "Viande et poisson"},
	{"boulangerie", "Boulangerie"},
	{"epicerie", "Épicerie"},
	{"boissons", "Boissons"},
	{"surgeles", "Surgelés"},
	{"hygiene", "Hygiène et beauté"},
	{"maison", "Maison et entretien"},
	{"bebe", "Bébé"},
	{"autre", "Autre"},
}

// KnownAisle says whether id is one of Aisles.
func KnownAisle(id string) bool {
	for _, a := range Aisles {
		if a.ID == id {
			return true
		}
	}
	return false
}

const (
	MaxItems = 300
	MaxName  = 80
	MaxQty   = 30
	// done items are forgotten after this long (the list does not grow forever)
	keepDone = 7 * 24 * time.Hour
	// names whose aisle is remembered
	maxLearned = 2000
	// the one file of the list, in the store's directory
	fileName = "shopping.json"
)

type Item struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Qty       string     `json:"qty,omitempty"`   // free text: « 2 », « 500 g », « un pack »
	Aisle     string     `json:"aisle,omitempty"` // one of Aisles; "" = not classified yet
	Done      bool       `json:"done"`
	AddedBy   string     `json:"addedBy,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	DoneAt    *time.Time `json:"doneAt,omitempty"`
}

// Learned is the aisle remembered for a name.
type Learned struct {
	Aisle string `json:"aisle"`
	Hand  bool   `json:"hand,omitempty"` // chosen by someone (wins over any guess)
}

var (
	ErrNotFound     = errors.New("article introuvable")
	ErrFull         = fmt.Errorf("la liste est pleine (%d articles à acheter au plus) : coche ou retire des articles", MaxItems)
	ErrNameRequired = errors.New("le nom de l'article est obligatoire")
	ErrUnknownAisle = errors.New("rayon inconnu")
)

// Clean trims a name or quantity, collapses spaces and drops control and
// format characters. max: runes kept at most (0 = no limit).
func Clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if max > 0 && utf8.RuneCountInString(s) > max {
		s = strings.TrimSpace(string([]rune(s)[:max]))
	}
	return s
}

// Key is what makes two names the same item: case, accents, spaces and the
// plural aside (« Œufs » = « oeuf », « baguettes » = « baguette »). Word by
// word: a final s or x is dropped (the same way on both sides: « pois » →
// « poi » each time), then accents go, except a final « é », kept apart so
// that « pâté » is not « pâtes » and « rosé » not « roses ».
func Key(name string) string {
	words := strings.Fields(strings.ToLower(Clean(name, 0)))
	for i, w := range words {
		if n := utf8.RuneCountInString(w); n > 3 && (strings.HasSuffix(w, "s") || strings.HasSuffix(w, "x")) {
			w = w[:len(w)-1]
		}
		acute := strings.HasSuffix(w, "é")
		w = unaccent.Replace(w)
		if acute {
			w += "~"
		}
		words[i] = w
	}
	return strings.Join(words, " ")
}

// unaccent folds the letters of French and its neighbours (standard library
// only: no Unicode normalisation table).
var unaccent = strings.NewReplacer(
	"à", "a", "â", "a", "ä", "a", "á", "a", "ã", "a", "å", "a",
	"ç", "c", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"î", "i", "ï", "i", "í", "i", "ì", "i",
	"ô", "o", "ö", "o", "ó", "o", "ò", "o", "õ", "o", "ø", "o",
	"ù", "u", "û", "u", "ü", "u", "ú", "u", "ÿ", "y", "ñ", "n",
	"œ", "oe", "æ", "ae", "ß", "ss", "’", "'",
)

// Capitalize puts a capital on the first letter (« lait » → « Lait »).
func Capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

var leadingQty = regexp.MustCompile(`(?i)^(\d+(?:[.,]\d+)?\s*(?:kg|g|l|cl|ml)?|x\d+)\s+(\S.*)$`)

// SplitQty takes a quantity written in front of a name (« 2 baguettes »,
// « 500 g farine ») out of it, when no quantity is given apart.
func SplitQty(name, qty string) (string, string) {
	if qty != "" {
		return name, qty
	}
	if m := leadingQty.FindStringSubmatch(name); m != nil {
		return m[2], strings.TrimPrefix(strings.ToLower(m[1]), "x")
	}
	return name, qty
}

// Store keeps the items. dir "" = memory only (demo, tests).
type Store struct {
	dir     string
	mu      sync.RWMutex
	items   map[string]*Item
	learned map[string]Learned // Key(name) → aisle
	now     func() time.Time
	// OnChange is called (outside the lock) after every successful write.
	OnChange func()
}

type file struct {
	Items   []Item             `json:"items"`
	Learned map[string]Learned `json:"learned"`
}

// Open loads the list. A file that cannot be read is set aside (renamed
// shopping.json.broken-…) and the list starts empty: the household keeps a
// list rather than losing the feature.
func Open(dir string) (*Store, error) {
	s := &Store{dir: dir, items: map[string]*Item{}, learned: map[string]Learned{}, now: time.Now}
	if dir == "" {
		return s, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, fileName)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		aside := fmt.Sprintf("%s.broken-%s", path, time.Now().Format("20060102-150405"))
		if rerr := os.Rename(path, aside); rerr != nil {
			return nil, fmt.Errorf("liste de courses illisible (%v), et impossible de la mettre de côté : %w", err, rerr)
		}
		log.Printf("courses : %s illisible (%v), mis de côté sous %s ; liste repartie de zéro", fileName, err, filepath.Base(aside))
		return s, nil
	}
	for _, it := range f.Items {
		if it.ID != "" && Clean(it.Name, MaxName) != "" {
			cp := it
			if !KnownAisle(cp.Aisle) {
				cp.Aisle = ""
			}
			s.items[cp.ID] = &cp
		}
	}
	for k, l := range f.Learned {
		if KnownAisle(l.Aisle) {
			s.learned[k] = l
		}
	}
	return s, nil
}

// save writes the one file atomically and durably (temp file, fsync,
// rename). Caller holds the lock.
func (s *Store) save() error {
	if s.dir == "" {
		return nil
	}
	b, err := json.MarshalIndent(file{Items: s.sortedLocked(), Learned: s.learned}, "", " ")
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir, fileName)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Store) changed() {
	if s.OnChange != nil {
		s.OnChange()
	}
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// sortedLocked: to buy first (oldest first), then done (last done first).
func (s *Store) sortedLocked() []Item {
	out := make([]Item, 0, len(s.items))
	for _, it := range s.items {
		out = append(out, *it)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Done != b.Done {
			return !a.Done
		}
		if a.Done && a.DoneAt != nil && b.DoneAt != nil && !a.DoneAt.Equal(*b.DoneAt) {
			return a.DoneAt.After(*b.DoneAt)
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
	return out
}

// List returns every item: to buy first, then done. Done items older than a
// week are dropped on the way (not written until the next change).
func (s *Store) List() []Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cut := s.now().Add(-keepDone)
	all := s.sortedLocked()
	out := all[:0]
	for _, it := range all {
		if it.Done && it.DoneAt != nil && it.DoneAt.Before(cut) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// Todo counts the items still to buy.
func (s *Store) Todo() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.countTodoLocked()
}

// Get returns one item.
func (s *Store) Get(id string) (Item, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.items[id]
	if !ok {
		return Item{}, false
	}
	return *it, true
}

// Learned is the aisle remembered for a name ("" if none).
func (s *Store) Learned(name string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.learned[Key(name)].Aisle
}

// snapshot / restore: a change is undone whole when it cannot be written.
type snapshot struct {
	items   map[string]Item
	learned map[string]Learned
}

func (s *Store) snapLocked() snapshot {
	sn := snapshot{items: make(map[string]Item, len(s.items)), learned: make(map[string]Learned, len(s.learned))}
	for id, it := range s.items {
		sn.items[id] = *it
	}
	for k, v := range s.learned {
		sn.learned[k] = v
	}
	return sn
}

func (s *Store) restoreLocked(sn snapshot) {
	s.items = make(map[string]*Item, len(sn.items))
	for id, it := range sn.items {
		cp := it
		s.items[id] = &cp
	}
	s.learned = sn.learned
}

// commitLocked writes the change, or puts back sn when it cannot. It unlocks.
func (s *Store) commitLocked(sn snapshot) error {
	if err := s.save(); err != nil {
		s.restoreLocked(sn)
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	s.changed()
	return nil
}

// abortLocked puts back sn after a refusal. It unlocks.
func (s *Store) abortLocked(sn snapshot) {
	s.restoreLocked(sn)
	s.mu.Unlock()
}

func cleanItem(name, qty string) (string, string) {
	name, qty = SplitQty(Clean(name, 0), Clean(qty, MaxQty))
	return Capitalize(Clean(name, MaxName)), Clean(qty, MaxQty)
}

// Add puts an item on the list, by hand. The same name still to buy is not
// added twice: its quantity is updated (when one is given) and merged is
// true. A name that was bought (done) comes back to the list. aisle "" takes
// the one remembered for the name; an aisle given is a hand choice.
func (s *Store) Add(name, qty, aisle, by string) (it Item, merged bool, err error) {
	name, qty = cleanItem(name, qty)
	if name == "" {
		return Item{}, false, ErrNameRequired
	}
	if aisle != "" && !KnownAisle(aisle) {
		return Item{}, false, fmt.Errorf("%w : %s", ErrUnknownAisle, aisle)
	}
	s.mu.Lock()
	sn := s.snapLocked()
	now := s.now()
	s.purgeLocked(now)
	if aisle != "" {
		s.learnLocked(Key(name), aisle, true)
	}
	if it, merged, err = s.addLocked(name, qty, aisle, by, now); err != nil {
		s.abortLocked(sn)
		return Item{}, false, err
	}
	if err = s.commitLocked(sn); err != nil {
		return Item{}, false, err
	}
	return it, merged, nil
}

// addLocked: Add once name and qty are clean and aisle known or "".
func (s *Store) addLocked(name, qty, aisle, by string, now time.Time) (Item, bool, error) {
	k := Key(name)
	if l := s.learned[k]; l.Aisle != "" && (aisle == "" || l.Hand) {
		aisle = l.Aisle
	}
	var same *Item
	for _, x := range s.items {
		if Key(x.Name) == k && (same == nil || !x.Done && same.Done) {
			same = x
		}
	}
	if same != nil && !same.Done {
		if qty != "" {
			same.Qty = qty
		}
		if aisle != "" {
			same.Aisle = aisle
		}
		same.UpdatedAt = now
		return *same, true, nil
	}
	if s.countTodoLocked() >= MaxItems {
		return Item{}, false, ErrFull
	}
	if same != nil { // bought, needed again: back to the list, as a new line
		same.Done, same.DoneAt, same.CreatedAt, same.AddedBy, same.Qty = false, nil, now, by, qty
		if aisle != "" {
			same.Aisle = aisle
		}
		same.UpdatedAt = now
		return *same, false, nil
	}
	if len(s.items) >= MaxItems*2 { // done items count too, until a week has gone
		return Item{}, false, ErrFull
	}
	n := &Item{ID: newID(), Name: name, Qty: qty, Aisle: aisle, AddedBy: by, CreatedAt: now, UpdatedAt: now}
	s.items[n.ID] = n
	return *n, false, nil
}

// Result says what Apply did.
type Result struct {
	Added   []Item   `json:"added"`   // new lines, or bought items back on the list
	Merged  []Item   `json:"merged"`  // already to buy: quantity updated
	Removed []Item   `json:"removed"` // taken off the list
	Missing []string `json:"missing"` // asked to remove, but not on the list
}

// Apply makes the changes of a Plan (a sentence understood by the model,
// reviewed on screen) in one write: removals first, then additions. All or
// nothing (a full list refuses the whole plan). The plan's aisles are the
// model's guesses: a hand choice remembered for a name wins over them.
func (s *Store) Apply(p Plan, by string) (Result, error) {
	p = p.Normalize()
	res := Result{Added: []Item{}, Merged: []Item{}, Removed: []Item{}, Missing: []string{}}
	if len(p.Add) == 0 && len(p.Remove) == 0 {
		return res, nil
	}
	s.mu.Lock()
	sn := s.snapLocked()
	now := s.now()
	s.purgeLocked(now)
	for _, name := range p.Remove {
		if it, ok := s.removeByNameLocked(name); ok {
			res.Removed = append(res.Removed, it)
		} else {
			res.Missing = append(res.Missing, name)
		}
	}
	for i, w := range p.Add {
		if w.Aisle != "" {
			s.learnLocked(Key(w.Name), w.Aisle, false)
		}
		// a nanosecond apart: the items keep the order they were said in
		it, merged, err := s.addLocked(w.Name, w.Qty, w.Aisle, by, now.Add(time.Duration(i)))
		if err != nil {
			s.abortLocked(sn)
			return Result{}, err
		}
		if merged {
			res.Merged = append(res.Merged, it)
		} else {
			res.Added = append(res.Added, it)
		}
	}
	if len(res.Removed) == 0 && len(res.Added) == 0 && len(res.Merged) == 0 {
		s.mu.Unlock()
		return res, nil
	}
	if err := s.commitLocked(sn); err != nil {
		return Result{}, err
	}
	return res, nil
}

func (s *Store) countTodoLocked() int {
	n := 0
	for _, it := range s.items {
		if !it.Done {
			n++
		}
	}
	return n
}

// purgeLocked forgets done items older than keepDone.
func (s *Store) purgeLocked(now time.Time) {
	cut := now.Add(-keepDone)
	for id, it := range s.items {
		if it.Done && it.DoneAt != nil && it.DoneAt.Before(cut) {
			delete(s.items, id)
		}
	}
}

// learnLocked remembers the aisle of a name. A guess never replaces a hand
// choice; « Autre » guessed never replaces a real aisle.
func (s *Store) learnLocked(k, aisle string, hand bool) {
	if k == "" || !KnownAisle(aisle) {
		return
	}
	old, had := s.learned[k]
	if !hand && had && (old.Hand || aisle == "autre") {
		return
	}
	if !had && len(s.learned) >= maxLearned {
		for o, l := range s.learned { // full: forget a guess first, else anything
			if !l.Hand {
				delete(s.learned, o)
				break
			}
		}
		if len(s.learned) >= maxLearned {
			for o := range s.learned {
				delete(s.learned, o)
				break
			}
		}
	}
	s.learned[k] = Learned{Aisle: aisle, Hand: hand}
}

// Patch is a partial update: nil fields are left as they are.
type Patch struct {
	Name  *string `json:"name"`
	Qty   *string `json:"qty"`
	Aisle *string `json:"aisle"`
	Done  *bool   `json:"done"`
}

// Update applies p to an item. An aisle set here is a hand choice, remembered
// for the (new) name.
func (s *Store) Update(id string, p Patch) (Item, error) {
	var name, qty string
	if p.Name != nil {
		if name = Capitalize(Clean(*p.Name, MaxName)); name == "" {
			return Item{}, ErrNameRequired
		}
	}
	if p.Qty != nil {
		qty = Clean(*p.Qty, MaxQty)
	}
	if p.Aisle != nil && !KnownAisle(*p.Aisle) {
		return Item{}, fmt.Errorf("%w : %s", ErrUnknownAisle, *p.Aisle)
	}
	s.mu.Lock()
	it, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return Item{}, ErrNotFound
	}
	sn := s.snapLocked()
	now := s.now()
	if p.Done != nil && !*p.Done && it.Done && s.countTodoLocked() >= MaxItems {
		s.abortLocked(sn)
		return Item{}, ErrFull
	}
	if p.Name != nil {
		it.Name = name
	}
	if p.Qty != nil {
		it.Qty = qty
	}
	if p.Aisle != nil {
		it.Aisle = *p.Aisle
		s.learnLocked(Key(it.Name), *p.Aisle, true)
	}
	if p.Done != nil && *p.Done != it.Done {
		it.Done = *p.Done
		if it.Done {
			t := now
			it.DoneAt = &t
		} else {
			it.DoneAt = nil
		}
	}
	it.UpdatedAt = now
	cp := *it
	if err := s.commitLocked(sn); err != nil {
		return Item{}, err
	}
	return cp, nil
}

// ApplyAisles sets the aisles guessed by the model (Key(name) → aisle) on the
// items still to buy without one, and remembers them as guesses. Items
// classified meanwhile (by hand) are left as they are. n: items classified.
func (s *Store) ApplyAisles(byKey map[string]string) (n int, err error) {
	s.mu.Lock()
	sn := s.snapLocked()
	for _, it := range s.items {
		if it.Done || it.Aisle != "" {
			continue
		}
		k := Key(it.Name)
		if a := byKey[k]; KnownAisle(a) {
			if l := s.learned[k]; l.Hand { // chosen by hand meanwhile, for the same name
				a = l.Aisle
			}
			it.Aisle = a
			s.learnLocked(k, a, false)
			n++
		}
	}
	if n == 0 {
		s.mu.Unlock()
		return 0, nil
	}
	if err := s.commitLocked(sn); err != nil {
		return 0, err
	}
	return n, nil
}

// Unclassified lists the items still to buy without an aisle.
func (s *Store) Unclassified() []Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Item
	for _, it := range s.sortedLocked() {
		if !it.Done && it.Aisle == "" {
			out = append(out, it)
		}
	}
	return out
}

// Delete removes one item.
func (s *Store) Delete(id string) (Item, error) {
	s.mu.Lock()
	it, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return Item{}, ErrNotFound
	}
	sn := s.snapLocked()
	delete(s.items, id)
	if err := s.commitLocked(sn); err != nil {
		return Item{}, err
	}
	return *it, nil
}

// RemoveByName takes off the list the item still to buy with this name
// (« enlève le lait »). ok is false when there is none.
func (s *Store) RemoveByName(name string) (Item, bool, error) {
	s.mu.Lock()
	sn := s.snapLocked()
	it, ok := s.removeByNameLocked(name)
	if !ok {
		s.mu.Unlock()
		return Item{}, false, nil
	}
	if err := s.commitLocked(sn); err != nil {
		return Item{}, false, err
	}
	return it, true, nil
}

func (s *Store) removeByNameLocked(name string) (Item, bool) {
	k := Key(name)
	if k == "" {
		return Item{}, false
	}
	for id, it := range s.items {
		if !it.Done && Key(it.Name) == k {
			delete(s.items, id)
			return *it, true
		}
	}
	return Item{}, false
}

// ClearDone removes every item already bought and says how many there were.
func (s *Store) ClearDone() (int, error) {
	s.mu.Lock()
	sn := s.snapLocked()
	n := 0
	for id, it := range s.items {
		if it.Done {
			delete(s.items, id)
			n++
		}
	}
	if n == 0 {
		s.mu.Unlock()
		return 0, nil
	}
	if err := s.commitLocked(sn); err != nil {
		return 0, err
	}
	return n, nil
}
