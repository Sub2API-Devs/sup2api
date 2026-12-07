package sim

import (
	"context"
	"math/rand/v2"
	"runtime"
	"testing"
)

// benchFixture builds a matcher whose scope "s" holds n random entries
// plus one real entry (id 0) made from hit, so that a query touching hit
// pays for a rerank.
func benchFixture(b *testing.B, n int, hit string) *fixture {
	b.Helper()
	f := newFixture(b, DefaultConfig())
	rng := rand.New(rand.NewPCG(9, 9))
	hs := make([]uint64, 150)
	for i := range n {
		for j := range hs {
			hs[j] = rng.Uint64()
		}
		sig, _ := Sign(hs)
		f.m.Pos.Add("s", int64(1_000_000+i), &sig, StrengthAuditor)
	}
	if hit != "" {
		f.add("s", hit, StrengthAuditor)
	}
	return f
}

func benchMatch(b *testing.B, entries int, query, hit string) {
	f := benchFixture(b, entries, hit)
	ctx := context.Background()
	b.SetBytes(int64(len(query)))
	b.ResetTimer()
	var d Decision
	for b.Loop() {
		var err error
		d, err = f.m.Match(ctx, "s", query, f.store.Fetch)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(d.Windows), "windows")
}

// BenchmarkMatch2k: normalize + sign + query a 2,000-rune request against
// 50,000 entries, nothing similar.
func BenchmarkMatch2k(b *testing.B) {
	benchMatch(b, 50_000, hanText(1, 2000), "")
}

// BenchmarkMatch2kHit: the same with a near copy indexed (rerank included).
func BenchmarkMatch2kHit(b *testing.B) {
	q := hanText(1, 2000)
	benchMatch(b, 50_000, q, ReplaceRunes(q, 5, []rune("甲乙"), rand.New(rand.NewPCG(1, 1))))
}

// BenchmarkMatch100k: a 100,000-rune request (windows capped per size).
func BenchmarkMatch100k(b *testing.B) {
	benchMatch(b, 50_000, hanText(2, 100_000), "")
}

// BenchmarkMatch100kHit: a 100,000-rune request with an indexed paragraph
// embedded in its middle.
func BenchmarkMatch100kHit(b *testing.B) {
	bad := hanText(3, 200)
	benchMatch(b, 50_000, EmbedIn(bad, hanText(2, 100_000), 0.5), bad)
}

// BenchmarkBuildEntry2k: sign a 2,000-rune residual for indexing.
func BenchmarkBuildEntry2k(b *testing.B) {
	m, _ := NewMatcher(DefaultConfig(), 0)
	text := hanText(4, 2000)
	for b.Loop() {
		m.BuildEntry(text)
	}
}

// BenchmarkIndexMemory measures the heap of 100,000 entries in one scope
// and compares it with the MemoryBytes estimate.
func BenchmarkIndexMemory(b *testing.B) {
	const n = 100_000
	rng := rand.New(rand.NewPCG(5, 5))
	sigs := make([]Signature, n)
	hs := make([]uint64, 150)
	for i := range sigs {
		for j := range hs {
			hs[j] = rng.Uint64()
		}
		sigs[i], _ = Sign(hs)
	}
	for b.Loop() {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		x, _ := NewIndex(DefaultConfig(), 0)
		for i := range sigs {
			x.Add("s", int64(i), &sigs[i], StrengthAuditor)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		heap := float64(after.HeapAlloc - before.HeapAlloc)
		b.ReportMetric(heap/(1<<20), "heapMiB")
		b.ReportMetric(heap/n, "B/entry")
		b.ReportMetric(float64(x.MemoryBytes())/(1<<20), "estMiB")
		runtime.KeepAlive(x)
	}
}
