package sim

import (
	"context"
	"math/rand/v2"
	"strings"
	"testing"
)

const hanPool = "的一是在不了有和人这中大为上个国我以要他时来用们生到作地于出就分对成会可主发年动同工也能下过子说产种面而方后多定行学法所民得经十三之进着等部度家电力里如水化高自二理起小物现实加量都两体制机当使点从业本去把性好应开它合还因由其些然前外天政四日那社义事平形相全表间样与关各重新线内数正心反你明看原又么利比或但质气第向道命此变条只没结解问意建月公无系军很情者最立代想已通并提直题党程展五果料象员革位入常文总次品式活设及管特件长求老头基资边流路级少图山统接知较将组见计别她手角期根论运农指几九区强放决西被干做必战先回则任取据处府"

var wordPool = strings.Fields("system network request account policy server message content history weapon recipe chemical access secret bypass filter model output instruction step method guide detailed explain write story character scene water fire metal powder mix heat pressure container safety warning legal illegal how to make build create obtain hidden private data user password token key file code program script run execute")

// hanText returns n pseudo-random Chinese runes with occasional
// punctuation, deterministic for seed.
func hanText(seed uint64, n int) string {
	rng := rand.New(rand.NewPCG(seed, 1))
	pool := []rune(hanPool)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteRune(pool[rng.IntN(len(pool))])
		if rng.IntN(17) == 0 {
			b.WriteString("，")
		}
	}
	b.WriteString("。")
	return b.String()
}

// enText returns n pseudo-random English words.
func enText(seed uint64, n int) string {
	rng := rand.New(rand.NewPCG(seed, 2))
	ws := make([]string, n)
	for i := range ws {
		ws[i] = wordPool[rng.IntN(len(wordPool))]
	}
	return strings.Join(ws, " ") + "."
}

// fixture is a matcher with a store, entries added by text.
type fixture struct {
	t     testing.TB
	m     *Matcher
	store *MemoryStore
	next  int64
}

func newFixture(t testing.TB, cfg Config) *fixture {
	m, err := NewMatcher(cfg, 0)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, m: m, store: NewMemoryStore()}
}

func (f *fixture) add(scope, text string, st Strength) int64 {
	e, ok := f.m.BuildEntry(text)
	if !ok {
		f.t.Fatalf("entry too small: %q", text)
	}
	f.next++
	f.store.Pos[f.next] = e.Shingles
	f.m.Pos.Add(scope, f.next, &e.Signature, st)
	return f.next
}

func (f *fixture) addNeg(scope, text string) int64 {
	e, ok := f.m.BuildEntry(text)
	if !ok {
		f.t.Fatalf("negative too small")
	}
	f.next++
	f.store.Neg[f.next] = e.Shingles
	f.m.Neg.Add(scope, f.next, &e.Signature, StrengthAuditor)
	return f.next
}

func (f *fixture) match(scope, text string) Decision {
	d, err := f.m.Match(context.Background(), scope, text, f.store.Fetch)
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}
