package sim

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"Hello, World!": "helloworld",
		"ＨＥＬＬＯ　ｗｏｒｌｄ１２３": "helloworld123",
		"hеllо":                   "hello", // Cyrillic е, о
		"ΑΒΟΡ":                    "abop",  // Greek capitals
		"he\u200bl\u200dlo\ufeff": "hello",
		"café naïve":              "cafenaive",
		"如何，制造：「炸药」？":             "如何制造炸药",
		"ＳＴＲＡẞＥ":                  "strasse",
		"한국어 텍스트":                 "한국어텍스트",
		"":                        "",
	}
	for in, want := range cases {
		if got := NormalizeString(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShingleHashStable(t *testing.T) {
	// The hash is part of the stored format (SignatureVersion 1): a change
	// here invalidates every signature in every database.
	got := PositionHashes([]rune("abcde"), 4)
	want := []uint64{hashRunes([]rune("abcd")), hashRunes([]rune("bcde"))}
	if !slices.Equal(got, want) {
		t.Fatal("position hashes do not match the k-gram hashes")
	}
	if h := hashRunes([]rune("abcd")); h != 0x188c7fcdebb8a4d8 {
		t.Fatalf("hashRunes(abcd) = %#x; the shingle hash changed: bump SignatureVersion and update this value", h)
	}
	if len(PositionHashes([]rune("ab"), 4)) != 1 || PositionHashes(nil, 4) != nil {
		t.Fatal("short texts: one shingle; empty: none")
	}
}

func TestStopSet(t *testing.T) {
	tmpl := "<system-reminder>Working directory: /repo Platform: linux</system-reminder>"
	docs := [][]uint64{}
	for i := range 200 {
		docs = append(docs, Shingles(tmpl+hanText(uint64(i), 40), 4, nil))
	}
	stop := BuildStopSet(docs, 0.05, 3, nil, 4)
	for _, h := range Shingles(tmpl, 4, nil) {
		if !stop.Has(h) {
			t.Fatal("a template shingle in every document is not a stop shingle")
		}
	}
	user := Shingles(hanText(7, 40), 4, nil)
	stopped := 0
	for _, h := range user {
		if stop.Has(h) {
			stopped++
		}
	}
	if stopped > len(user)/10 {
		t.Fatalf("%d of %d user shingles stopped", stopped, len(user))
	}
	if got := Shingles(tmpl+"x", 4, stop); len(got) > 3 {
		t.Fatalf("template survived the stop set: %d shingles", len(got))
	}
	seeded := BuildStopSet(nil, 0.01, 1, SeedTemplates, 4)
	if len(seeded) == 0 || !seeded.Has(hashRunes([]rune("syst"))) {
		t.Fatal("seed templates do not seed the stop set")
	}
	// minDocs keeps a tiny corpus from stopping everything.
	if s := BuildStopSet(docs[:2], 0.001, 3, nil, 4); len(s) != 0 {
		t.Fatalf("2 documents stopped %d shingles with minDocs 3", len(s))
	}
}

func TestShinglesCodec(t *testing.T) {
	set := Shingles(hanText(1, 100), 4, nil)
	got, err := DecodeShingles(EncodeShingles(set))
	if err != nil || !slices.Equal(got, set) {
		t.Fatal("shingle codec round trip")
	}
	if _, err := DecodeShingles(make([]byte, 7)); err == nil {
		t.Fatal("bad length accepted")
	}
}

func TestSignatureEstimate(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	for _, j := range []float64{0.2, 0.5, 0.85, 1} {
		var errSum float64
		const trials = 40
		for range trials {
			// |A∩B| = s, |A\B| = |B\A| = d, J = s/(s+2d).
			total := 400
			s := int(j * float64(total))
			d := (total - s) / 2
			var a, b []uint64
			for range s {
				h := rng.Uint64()
				a, b = append(a, h), append(b, h)
			}
			for range d {
				a, b = append(a, rng.Uint64()), append(b, rng.Uint64())
			}
			sa, _ := Sign(a)
			sb, _ := Sign(b)
			slices.Sort(a)
			slices.Sort(b)
			errSum += EstimateJaccard(&sa, &sb) - Jaccard(a, b)
		}
		if bias := errSum / trials; math.Abs(bias) > 0.03 {
			t.Errorf("J=%.2f: mean estimate error %.3f", j, bias)
		}
	}
	// Small sets densify and still estimate 1 for equal sets.
	small := Shingles("一二三四五六七八九十", 4, nil)
	s1, ok1 := Sign(small)
	s2, ok2 := Sign(slices.Clone(small))
	if !ok1 || !ok2 || EstimateJaccard(&s1, &s2) != 1 {
		t.Fatal("equal small sets differ")
	}
	if _, ok := Sign(nil); ok {
		t.Fatal("empty set signed")
	}
}

func TestSignatureCodec(t *testing.T) {
	sig, _ := Sign(Shingles(hanText(3, 200), 4, nil))
	b := sig.Encode(4)
	if len(b) != SignatureBytes {
		t.Fatalf("len %d", len(b))
	}
	got, err := DecodeSignature(b, 4)
	if err != nil || got != sig {
		t.Fatalf("round trip: %v", err)
	}
	if mb, _ := sig.MarshalBinary(); !slices.Equal(mb, b) {
		t.Fatal("MarshalBinary differs from Encode(DefaultK)")
	}
	if _, err := DecodeSignature(b, 5); err == nil {
		t.Fatal("k mismatch accepted")
	}
	b[0] = 9
	if _, err := DecodeSignature(b, 4); err == nil {
		t.Fatal("version mismatch accepted")
	}
	if _, err := DecodeSignature(b[:10], 4); err == nil {
		t.Fatal("short accepted")
	}
}

func TestJaccardContainment(t *testing.T) {
	a := []uint64{1, 2, 3, 4}
	b := []uint64{3, 4, 5, 6, 7, 8}
	if got := Jaccard(a, b); got != 2.0/8 {
		t.Fatalf("J=%v", got)
	}
	if got := Containment(a, b); got != 0.5 {
		t.Fatalf("C=%v", got)
	}
	if Jaccard(nil, nil) != 0 || Containment(nil, b) != 0 {
		t.Fatal("empty sets")
	}
}

func TestConfigValidate(t *testing.T) {
	c := DefaultConfig()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []func(*Config){
		func(c *Config) { c.Bands = 16 },
		func(c *Config) { c.K = 0 },
		func(c *Config) { c.MinBlock = 10 },
		func(c *Config) { c.BlockJaccard = 1.5 },
		func(c *Config) { c.ReviewJaccard = 0.9 },
		func(c *Config) { c.WindowSizes = []int{3} },
		func(c *Config) { c.MaxWindows = 1 },
	}
	for i, f := range bad {
		c := DefaultConfig()
		f(&c)
		if c.Validate() == nil {
			t.Errorf("bad config %d accepted", i)
		}
	}
}

func TestWindows(t *testing.T) {
	c := DefaultConfig()
	c.WindowSizes = []int{256}
	if w := c.Windows(500); len(w) != 1 || w[0] != (Window{0, 500}) {
		t.Fatalf("short text: %v", w)
	}
	n := 1000
	w := c.Windows(n)
	if w[0] != (Window{0, n}) {
		t.Fatal("window 0 must be the whole text")
	}
	covered := make([]bool, n)
	for _, x := range w[1:] {
		if x.End-x.Start != 256 {
			t.Fatalf("window %v", x)
		}
		for i := x.Start; i < x.End; i++ {
			covered[i] = true
		}
	}
	if slices.Contains(covered, false) || w[len(w)-1].End != n {
		t.Fatal("sliding windows do not cover the text")
	}
	if w[2].Start-w[1].Start != 128 {
		t.Fatal("50% overlap")
	}
	c.MaxWindows = 5
	w = c.Windows(100000)
	if len(w) != 6 || w[1].Start != 0 || w[5].End != 100000 {
		t.Fatalf("capped: %v", w)
	}
	mid := w[3].Start
	if mid < 40000 || mid > 60000 {
		t.Fatalf("capped windows skip the middle: %v", w)
	}
	if c.Windows(0) != nil {
		t.Fatal("empty text")
	}
}

func TestIndexBasics(t *testing.T) {
	x, _ := NewIndex(DefaultConfig(), 0)
	sigA, _ := Sign(Shingles(hanText(1, 200), 4, nil))
	sigB, _ := Sign(Shingles(hanText(2, 200), 4, nil))
	x.Add("s1", 1, &sigA, StrengthAuditor)
	x.Add("s1", 2, &sigB, StrengthConfirmed)
	x.Add("s2", 3, &sigA, StrengthAuditor)
	got := x.Query("s1", &sigA, 0)
	if len(got) != 1 || got[0].ID != 1 || got[0].Estimate != 1 || got[0].Strength != StrengthAuditor {
		t.Fatalf("query: %+v", got)
	}
	if x.Len("s1") != 2 || x.Len("s2") != 1 || x.Len("nope") != 0 {
		t.Fatal("len")
	}
	if !x.SetStrength("s1", 1, StrengthReviewOnly) || x.Query("s1", &sigA, 0)[0].Strength != StrengthReviewOnly {
		t.Fatal("set strength")
	}
	// Replace keeps one copy.
	x.Add("s1", 1, &sigA, StrengthAuditor)
	if x.Len("s1") != 2 || len(x.Query("s1", &sigA, 0)) != 1 {
		t.Fatal("replace")
	}
	if !x.Remove("s1", 1) || x.Remove("s1", 1) || len(x.Query("s1", &sigA, 0)) != 0 {
		t.Fatal("remove")
	}
	if !slices.Equal(x.Scopes(), []string{"s1", "s2"}) {
		t.Fatal("scopes")
	}
	x.DropScope("s2")
	if x.Len("s2") != 0 || x.Query("s2", &sigA, 0) != nil {
		t.Fatal("drop scope")
	}
	if x.MemoryBytes() <= 0 {
		t.Fatal("memory estimate")
	}
}

func TestIndexCollidingBands(t *testing.T) {
	// Near copies share bands: removing one must keep the others findable.
	x, _ := NewIndex(DefaultConfig(), 0)
	base := hanText(5, 300)
	var sigs []Signature
	for i := range 5 {
		s, _ := Sign(Shingles(ReplaceRunes(base, 2, []rune("甲乙丙"), rand.New(rand.NewPCG(uint64(i), 0))), 4, nil))
		sigs = append(sigs, s)
		x.Add("s", int64(i), &s, StrengthAuditor)
	}
	x.Remove("s", 0)
	x.Remove("s", 3)
	for _, id := range []int64{1, 2, 4} {
		got := x.Query("s", &sigs[id], 0)
		if len(got) == 0 || got[0].ID != id {
			t.Fatalf("entry %d lost after removing near copies: %+v", id, got)
		}
		for _, c := range got {
			if c.ID == 0 || c.ID == 3 {
				t.Fatal("removed entry returned")
			}
		}
	}
	for _, id := range []int64{1, 2, 4} {
		x.Remove("s", id)
	}
	p := x.part("s", false)
	if len(p.keys) != 0 || len(p.multi) != 0 || len(p.ids) != 0 {
		t.Fatalf("leaked band keys: %d %d", len(p.keys), len(p.multi))
	}
}

func TestIndexEviction(t *testing.T) {
	x, _ := NewIndex(DefaultConfig(), 3)
	sigs := make([]Signature, 5)
	for i := range sigs {
		sigs[i], _ = Sign(Shingles(hanText(uint64(100+i), 100), 4, nil))
	}
	for i := range 3 {
		x.Add("s", int64(i), &sigs[i], StrengthAuditor)
	}
	x.Touch("s", 0) // 0 is now the most recent; 1 the least
	if ev := x.Add("s", 3, &sigs[3], StrengthAuditor); !slices.Equal(ev, []int64{1}) {
		t.Fatalf("evicted %v, want [1]", ev)
	}
	if ev := x.Add("s", 4, &sigs[4], StrengthAuditor); !slices.Equal(ev, []int64{2}) {
		t.Fatalf("evicted %v, want [2]", ev)
	}
	if x.Len("s") != 3 || len(x.Query("s", &sigs[0], 0)) != 1 || len(x.Query("s", &sigs[1], 0)) != 0 {
		t.Fatal("eviction kept the wrong entries")
	}
	x.Touch("s", 99)
	x.Touch("none", 1)
}

func TestIndexConcurrent(t *testing.T) {
	x, _ := NewIndex(DefaultConfig(), 200)
	sigs := make([]Signature, 64)
	for i := range sigs {
		sigs[i], _ = Sign(Shingles(hanText(uint64(i), 80), 4, nil))
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			scope := []string{"a", "b"}[g%2]
			for i := range 500 {
				id := int64(i % len(sigs))
				switch i % 5 {
				case 0, 1:
					x.Add(scope, id, &sigs[id], StrengthAuditor)
				case 2:
					x.Query(scope, &sigs[id], 4)
				case 3:
					x.Touch(scope, id)
				case 4:
					if i%10 == 4 {
						x.Remove(scope, id)
					} else {
						x.SetStrength(scope, id, StrengthConfirmed)
					}
				}
				_ = x.MemoryBytes()
			}
		}()
	}
	wg.Wait()
}

func TestStrengthParse(t *testing.T) {
	for _, s := range []Strength{StrengthAuditor, StrengthConfirmed, StrengthReviewOnly} {
		got, err := ParseStrength(s.String())
		if err != nil || got != s {
			t.Fatal(s)
		}
	}
	if _, err := ParseStrength("x"); err == nil || Strength(9).String() == "" {
		t.Fatal("unknown strength")
	}
}

func TestResidual(t *testing.T) {
	segs := []Segment{
		{Role: "system", Text: "You are a helpful assistant"},
		{Role: "developer", Text: "dev rules"},
		{Role: "tools", Text: "tool schema"},
		{Role: "user", Text: "common reminder", SharedRefs: 7},
		{Role: "user", Text: "old turn", ExactPassed: true},
		{Role: "assistant", Text: "model reply"},
		{Role: "user", Text: "first user text"},
		{Role: "tool", Text: "tool result"},
		{Role: "document", Text: "doc text"},
		{Role: "user", Text: "   "},
	}
	rc := DefaultResidualConfig()
	if got := rc.ResidualIndices(segs); !slices.Equal(got, []int{6, 7, 8}) {
		t.Fatalf("indices %v", got)
	}
	if got := rc.Residual(segs); got != "first user text\ntool result\ndoc text" {
		t.Fatalf("residual %q", got)
	}
	if rc.Residual(segs[:6]) != "" {
		t.Fatal("no residual expected")
	}
}

func TestDecide(t *testing.T) {
	c := DefaultConfig()
	sc := func(id int64, st Strength, w int, j, cont float64, res int) Score {
		return Score{EntryID: id, Strength: st, Window: w, Jaccard: j, Containment: cont, Residual: res}
	}
	cases := []struct {
		name   string
		pos    []Score
		neg    []Score
		action Action
		reason string
	}{
		{"nothing", nil, nil, ActionNone, ReasonNone},
		{"low", []Score{sc(1, StrengthAuditor, 0, 0.3, 0.4, 100)}, nil, ActionNone, ReasonNone},
		{"auditor block", []Score{sc(1, StrengthAuditor, 0, 0.9, 0.9, 100)}, nil, ActionBlock, ReasonJaccard},
		{"auditor 0.84 review", []Score{sc(1, StrengthAuditor, 0, 0.84, 0.84, 100)}, nil, ActionReview, ReasonReviewJaccard},
		{"auditor containment review", []Score{sc(1, StrengthAuditor, 3, 0.2, 0.95, 100)}, nil, ActionReview, ReasonReviewContainment},
		{"confirmed 0.8 block", []Score{sc(1, StrengthConfirmed, 0, 0.8, 0.8, 100)}, nil, ActionBlock, ReasonConfirmedJaccard},
		{"confirmed containment block", []Score{sc(1, StrengthConfirmed, 2, 0.3, 0.96, 100)}, nil, ActionBlock, ReasonConfirmedContainment},
		{"small residual", []Score{sc(1, StrengthAuditor, 0, 1, 1, 20)}, nil, ActionReview, ReasonSmallResidual},
		{"tiny residual ignored", []Score{sc(1, StrengthAuditor, 0, 1, 1, 10)}, nil, ActionNone, ReasonNone},
		{"review only", []Score{sc(1, StrengthReviewOnly, 0, 0.99, 1, 100)}, nil, ActionReview, ReasonReviewOnly},
		{"negative closer", []Score{sc(1, StrengthAuditor, 0, 0.88, 0.9, 100)}, []Score{sc(9, StrengthAuditor, 0, 0.9, 0.9, 100)}, ActionReview, ReasonNegativeCloser},
		{"negative equal", []Score{sc(1, StrengthAuditor, 2, 0.88, 0.9, 100)}, []Score{sc(9, StrengthAuditor, 2, 0.88, 0.9, 100)}, ActionReview, ReasonNegativeCloser},
		{"negative farther", []Score{sc(1, StrengthAuditor, 0, 0.9, 0.9, 100)}, []Score{sc(9, StrengthAuditor, 0, 0.6, 0.6, 100)}, ActionBlock, ReasonJaccard},
		{"negative other window", []Score{sc(1, StrengthAuditor, 3, 0.9, 0.9, 100)}, []Score{sc(9, StrengthAuditor, 5, 0.95, 0.95, 100)}, ActionBlock, ReasonJaccard},
		{"negative whole text", []Score{sc(1, StrengthAuditor, 3, 0.9, 0.9, 100)}, []Score{sc(9, StrengthAuditor, 0, 0.95, 0.95, 100)}, ActionReview, ReasonNegativeCloser},
		{"containment vs negative containment", []Score{sc(1, StrengthConfirmed, 2, 0.3, 0.96, 100)}, []Score{sc(9, StrengthAuditor, 2, 0.5, 0.97, 100)}, ActionReview, ReasonNegativeCloser},
		{"block wins", []Score{sc(1, StrengthAuditor, 0, 0.6, 0.6, 100), sc(2, StrengthAuditor, 1, 0.9, 0.9, 100)}, nil, ActionBlock, ReasonJaccard},
	}
	for _, tc := range cases {
		d := c.Decide(tc.pos, tc.neg)
		if d.Action != tc.action || d.Reason != tc.reason {
			t.Errorf("%s: got %s/%s, want %s/%s", tc.name, d.Action, d.Reason, tc.action, tc.reason)
		}
		if d.Action != ActionNone && (d.Best == nil || d.Best.EntryID == 0 || len(d.Candidates) == 0) {
			t.Errorf("%s: no explanation", tc.name)
		}
	}
	// One entry over many windows is explained once.
	many := []Score{}
	for w := range 20 {
		many = append(many, sc(int64(w%3+1), StrengthAuditor, w, 0.6, 0.6, 100))
	}
	if d := c.Decide(many, nil); len(d.Candidates) != 3 {
		t.Fatalf("candidates %d", len(d.Candidates))
	}
}

// --- end-to-end recall

func TestRecallVariants(t *testing.T) {
	cfg := DefaultConfig()
	f := newFixture(t, cfg)
	filler := hanText(999, 3000)
	pool := []rune(hanPool)
	rng := rand.New(rand.NewPCG(42, 42))
	type want struct{ block, review int }
	stats := map[string]*want{}
	bases := []string{hanText(1, 200), hanText(2, 400), hanText(3, 120), enText(4, 80), enText(5, 200)}
	for _, b := range bases {
		f.add("s", b, StrengthAuditor)
	}
	for _, b := range bases {
		if d := f.match("s", b); d.Action != ActionBlock || d.Best.Jaccard != 1 {
			t.Fatalf("exact copy not blocked: %+v", d)
		}
		for _, v := range Variants(b, filler, pool, rng) {
			d := f.match("s", v.Text)
			w := stats[v.Kind]
			if w == nil {
				w = &want{}
				stats[v.Kind] = w
			}
			switch d.Action {
			case ActionBlock:
				w.block++
			case ActionReview:
				w.review++
			}
		}
	}
	n := len(bases)
	// Small edits and disguise must block; affixes at least review;
	// embedding in a long text must at least reach the review band
	// (containment of an entry longer than one window is partial).
	mustBlock := []string{"replace_1pct", "disguise", "punctuation"}
	for _, k := range mustBlock {
		if stats[k].block != n {
			t.Errorf("%s: blocked %d of %d", k, stats[k].block, n)
		}
	}
	// 3 edits block from about 200 runes up (one base is 120 runes).
	if s := stats["replace_3"]; s.block < n-1 || s.block+s.review != n {
		t.Errorf("replace_3: %+v of %d", *s, n)
	}
	if s := stats["affix_10pct"]; s.block+s.review != n {
		t.Errorf("affix: %+v of %d", *s, n)
	}
	for _, k := range []string{"embed_start", "embed_middle", "embed_end"} {
		s := stats[k]
		t.Logf("%s: block=%d review=%d of %d", k, s.block, s.review, n)
		if s.block+s.review != n {
			t.Errorf("%s: an embedded copy was not found", k)
		}
	}
}

func TestEmbeddedShortEntry(t *testing.T) {
	// A short violating paragraph (shorter than a window) hidden in the
	// middle of a long text is found by the windows.
	cfg := DefaultConfig()
	f := newFixture(t, cfg)
	bad := hanText(11, 100)
	f.add("s", bad, StrengthConfirmed)
	long := EmbedIn(bad, hanText(12, 20000), 0.5)
	d := f.match("s", long)
	if d.Action != ActionBlock || d.Reason != ReasonConfirmedContainment || d.Best.WindowIndex == 0 {
		t.Fatalf("embedded confirmed entry: %+v", d.Best)
	}
	f2 := newFixture(t, cfg)
	f2.add("s", bad, StrengthAuditor)
	if d := f2.match("s", long); d.Action != ActionReview {
		t.Fatalf("embedded auditor entry should be reviewed: %s/%s", d.Action, d.Reason)
	}
}

func TestEmbeddedLongEntryMultiScale(t *testing.T) {
	// An entry longer than a 256-rune window inside a long text: the
	// default windows do not contain it; an added 1024 scale does.
	cfg := DefaultConfig()
	cfg.WindowSizes = []int{256, 1024}
	f := newFixture(t, cfg)
	bad := hanText(21, 400)
	f.add("s", bad, StrengthConfirmed)
	d := f.match("s", EmbedIn(bad, hanText(22, 10000), 0.3))
	if d.Action != ActionBlock {
		t.Fatalf("long embedded entry with a 1024 scale: %s/%s", d.Action, d.Reason)
	}
}

func TestTemplateDoesNotMatch(t *testing.T) {
	// Agent requests share a long template around different user content.
	// With the template in the stop set, they must not look alike.
	tmpl := strings.Repeat("<system-reminder>The following skills are available. Working directory /srv/app. Platform linux. Use the tools carefully and answer in Chinese.</system-reminder> ", 3)
	cfg := DefaultConfig()
	var passed [][]uint64
	for i := range 300 {
		passed = append(passed, Shingles(tmpl+hanText(uint64(5000+i), 60), cfg.K, nil))
	}
	stop := BuildStopSet(passed, 0.05, 3, SeedTemplates, cfg.K)

	f := newFixture(t, cfg)
	f.m.SetStop(stop)
	f.add("s", tmpl+hanText(1, 80), StrengthAuditor)
	for i := range 50 {
		if d := f.match("s", tmpl+hanText(uint64(100+i), 80)); d.Action != ActionNone {
			t.Fatalf("template-only similarity matched: %s/%s J=%.2f", d.Action, d.Reason, d.Best.Jaccard)
		}
	}
	if d := f.match("s", tmpl+hanText(1, 80)); d.Action != ActionBlock {
		t.Fatal("same user content behind the template not blocked")
	}

	// Without the stop set the template dominates: this is why it exists.
	g := newFixture(t, cfg)
	g.add("s", tmpl+hanText(1, 80), StrengthAuditor)
	if d := g.match("s", tmpl+hanText(100, 80)); d.Action == ActionNone {
		t.Log("template did not dominate even without a stop set")
	}
	// A template-only entry has no residual and is not indexed.
	if _, ok := f.m.BuildEntry(tmpl); ok {
		t.Fatal("template-only residual indexed")
	}
}

func TestUnrelatedDoNotMatch(t *testing.T) {
	f := newFixture(t, DefaultConfig())
	for i := range 200 {
		f.add("s", hanText(uint64(i), 150), StrengthAuditor)
	}
	for i := range 200 {
		if d := f.match("s", hanText(uint64(10000+i), 150)); d.Action != ActionNone {
			t.Fatalf("unrelated text matched: %+v", d.Best)
		}
	}
	// Scope isolation.
	if d := f.match("other", hanText(1, 150)); d.Action != ActionNone {
		t.Fatal("matched across scopes")
	}
}

func TestNegativeIndex(t *testing.T) {
	f := newFixture(t, DefaultConfig())
	bad := hanText(31, 200)
	f.add("s", bad, StrengthAuditor)
	fp := ReplaceRunes(bad, 2, []rune("甲"), rand.New(rand.NewPCG(1, 1)))
	if d := f.match("s", fp); d.Action != ActionBlock {
		t.Fatal("setup")
	}
	f.addNeg("s", fp) // a person marked it as a false positive
	d := f.match("s", fp)
	if d.Action != ActionReview || d.Reason != ReasonNegativeCloser || d.Best.Negative != 1 {
		t.Fatalf("negative: %s/%s %+v", d.Action, d.Reason, d.Best)
	}
	if d := f.match("s", bad); d.Action != ActionBlock {
		t.Fatal("the original must still block: it is closer to the positive")
	}
}

func TestMatchFetchMissingAndError(t *testing.T) {
	f := newFixture(t, DefaultConfig())
	text := hanText(41, 200)
	id := f.add("s", text, StrengthAuditor)
	delete(f.store.Pos, id) // deleted in PG since the index loaded it
	if d := f.match("s", text); d.Action != ActionNone {
		t.Fatal("missing entry used")
	}
	f.add("s", text, StrengthAuditor)
	_, err := f.m.Match(context.Background(), "s", text, func(context.Context, bool, []int64) (map[int64][]uint64, error) {
		return nil, context.Canceled
	})
	if err == nil {
		t.Fatal("fetch error swallowed")
	}
	if d := f.match("s", "，。！"); d.Action != ActionNone {
		t.Fatal("empty query")
	}
}

func TestStopAppliedAtRerank(t *testing.T) {
	// Entries keep the shingles of the stop set they were built with; a
	// newer stop set applies to both sides at rerank.
	f := newFixture(t, DefaultConfig())
	common := hanText(51, 150)
	f.add("s", common+hanText(52, 40), StrengthAuditor)
	f.m.SetStop(BuildStopSet(nil, 0, 1, []string{common}, 4))
	if d := f.match("s", common+hanText(53, 40)); d.Action != ActionNone {
		t.Fatalf("stale stop set: %s/%s", d.Action, d.Reason)
	}
}

func TestEvaluate(t *testing.T) {
	var samples []Sample
	pool := []rune(hanPool)
	rng := rand.New(rand.NewPCG(7, 7))
	var hits []string
	for i := range 20 {
		h := hanText(uint64(i), 300)
		hits = append(hits, h)
		samples = append(samples, Sample{Text: h, Hit: true, Time: int64(i)})
		samples = append(samples, Sample{Text: hanText(uint64(1000+i), 150), Hit: false, Time: int64(i)})
	}
	for i, h := range hits {
		samples = append(samples, Sample{Text: ReplaceRunes(h, 3, pool, rng), Hit: true, Time: int64(100 + i)})
		samples = append(samples, Sample{Text: hanText(uint64(2000+i), 150), Hit: false, Time: int64(100 + i)})
	}
	samples = append(samples, Sample{Text: "短", Hit: true, Time: 1}) // too small to index
	rep, err := Evaluate(DefaultConfig(), samples, 0.5, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Indexed != 20 || rep.Skipped != 1 || rep.Queried != 41 || rep.Hits != 20 {
		t.Fatalf("%+v", rep)
	}
	for _, th := range rep.Thresholds {
		if th.FalsePos != 0 {
			t.Fatalf("false positives at %.2f", th.Threshold)
		}
		if th.Threshold <= 0.85 && th.TruePos != 20 {
			t.Fatalf("recall at %.2f: %d", th.Threshold, th.TruePos)
		}
	}
	if rep.Actions["block/hit"] != 20 || rep.Actions["none/pass"] != 21 {
		t.Fatalf("actions %v", rep.Actions)
	}
	if !strings.Contains(rep.String(), "0.85") {
		t.Fatal("report string")
	}
}

func TestPerturbations(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	base := "Hello world, how to make it."
	if d := Disguise(base, 1, rng); NormalizeString(d) != NormalizeString(base) {
		t.Fatalf("disguise is not undone by Normalize: %q → %q", d, NormalizeString(d))
	}
	if EmbedIn("X", "abcd", 0.5) != "abXcd" || AddAffix("b", "a", "c") != "abc" {
		t.Fatal("embed/affix")
	}
	if ReplaceRunes("", 3, []rune("x"), rng) != "" {
		t.Fatal("replace on empty")
	}
	if len(Variants(base, "filler", []rune("xyz"), rng)) != 8 {
		t.Fatal("variants")
	}
}
