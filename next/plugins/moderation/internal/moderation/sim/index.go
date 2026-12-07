package sim

import (
	"fmt"
	"slices"
	"sync"
	"unsafe"
)

// Strength is how much an entry can do.
type Strength uint8

const (
	// StrengthAuditor: the content was blocked by an auditor; blocks a near
	// copy at BlockJaccard.
	StrengthAuditor Strength = iota + 1
	// StrengthConfirmed: a person confirmed the block; blocks at the lower
	// ConfirmedJaccard or by containment.
	StrengthConfirmed
	// StrengthReviewOnly: demoted (a false positive was traced to it, or the
	// auditor's score was marginal); only ever produces a review.
	StrengthReviewOnly
)

// String is the value of the strength column.
func (s Strength) String() string {
	switch s {
	case StrengthAuditor:
		return "auditor"
	case StrengthConfirmed:
		return "confirmed"
	case StrengthReviewOnly:
		return "review_only"
	}
	return fmt.Sprintf("strength(%d)", uint8(s))
}

// ParseStrength parses the strength column.
func ParseStrength(s string) (Strength, error) {
	switch s {
	case "auditor":
		return StrengthAuditor, nil
	case "confirmed":
		return StrengthConfirmed, nil
	case "review_only":
		return StrengthReviewOnly, nil
	}
	return 0, fmt.Errorf("sim: unknown strength %q", s)
}

// Candidate is an entry an LSH lookup returned.
type Candidate struct {
	ID       int64
	Strength Strength
	// Estimate is the signature estimate of the Jaccard similarity.
	Estimate float64
}

// Index is the in-memory LSH index of one node: one partition per scope
// (epoch + flow + fingerprint, the exact cache's scope), each holding at
// most capacity entries; adding to a full partition evicts the entry hit
// least recently (Touch marks a hit; adding counts as one). Safe for
// concurrent use: lookups of one partition run in parallel, writes lock
// only their partition.
//
// The index is a cache of the PostgreSQL entries: it holds signatures and
// strengths, not shingles; exact reranking fetches shingles from the
// caller.
type Index struct {
	bands, rows int
	capacity    int

	mu    sync.RWMutex
	parts map[string]*partition
}

// NewIndex returns an empty index. capacity <= 0 means unbounded.
func NewIndex(cfg Config, capacity int) (*Index, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Index{bands: cfg.Bands, rows: cfg.Rows, capacity: capacity, parts: map[string]*partition{}}, nil
}

const none int32 = -1

type slot struct {
	sig        Signature
	id         int64
	prev, next int32 // recency list, head = most recent
	strength   Strength
	used       bool
}

type partition struct {
	mu    sync.RWMutex
	slots []slot
	free  []int32
	ids   map[int64]int32
	keys  map[uint64]int32   // band key → first slot
	multi map[uint64][]int32 // band key → further slots (near copies)
	head  int32
	tail  int32
}

func newPartition() *partition {
	return &partition{ids: map[int64]int32{}, keys: map[uint64]int32{}, multi: map[uint64][]int32{}, head: none, tail: none}
}

// bandKey hashes the rows of one band, the band number included so that
// all bands share one map.
func (x *Index) bandKey(sig *Signature, band int) uint64 {
	h := mix64(uint64(band)<<32 | 0x9e3779b9)
	for _, v := range sig[band*x.rows : (band+1)*x.rows] {
		h = mix64(h ^ uint64(v))
	}
	return h
}

func (x *Index) part(scope string, create bool) *partition {
	x.mu.RLock()
	p := x.parts[scope]
	x.mu.RUnlock()
	if p != nil || !create {
		return p
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if p = x.parts[scope]; p == nil {
		p = newPartition()
		x.parts[scope] = p
	}
	return p
}

// Add inserts or replaces an entry and marks it as the most recent. It
// returns the ids evicted to make room (normally none).
func (x *Index) Add(scope string, id int64, sig *Signature, strength Strength) []int64 {
	p := x.part(scope, true)
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.ids[id]; ok {
		x.remove(p, s)
	}
	var evicted []int64
	for x.capacity > 0 && len(p.ids) >= x.capacity && p.tail != none {
		evicted = append(evicted, p.slots[p.tail].id)
		x.remove(p, p.tail)
	}
	var s int32
	if n := len(p.free); n > 0 {
		s, p.free = p.free[n-1], p.free[:n-1]
	} else {
		p.slots = append(p.slots, slot{})
		s = int32(len(p.slots) - 1)
	}
	p.slots[s] = slot{sig: *sig, id: id, strength: strength, used: true, prev: none, next: none}
	p.ids[id] = s
	p.pushFront(s)
	for b := 0; b < x.bands; b++ {
		k := x.bandKey(sig, b)
		if _, ok := p.keys[k]; ok {
			p.multi[k] = append(p.multi[k], s)
		} else {
			p.keys[k] = s
		}
	}
	return evicted
}

// Remove deletes an entry; it reports whether it was there.
func (x *Index) Remove(scope string, id int64) bool {
	p := x.part(scope, false)
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.ids[id]
	if ok {
		x.remove(p, s)
	}
	return ok
}

func (x *Index) remove(p *partition, s int32) {
	sl := &p.slots[s]
	for b := 0; b < x.bands; b++ {
		k := x.bandKey(&sl.sig, b)
		more := p.multi[k]
		if first, ok := p.keys[k]; ok && first == s {
			if n := len(more); n > 0 {
				p.keys[k] = more[n-1]
				more = more[:n-1]
			} else {
				delete(p.keys, k)
			}
		} else if i := slices.Index(more, s); i >= 0 {
			more = slices.Delete(more, i, i+1)
		}
		if len(more) == 0 {
			delete(p.multi, k)
		} else {
			p.multi[k] = more
		}
	}
	p.unlink(s)
	delete(p.ids, sl.id)
	*sl = slot{prev: none, next: none}
	p.free = append(p.free, s)
}

// SetStrength changes an entry's strength (demotion to review_only,
// promotion to confirmed); it reports whether the entry was there.
func (x *Index) SetStrength(scope string, id int64, strength Strength) bool {
	p := x.part(scope, false)
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.ids[id]
	if ok {
		p.slots[s].strength = strength
	}
	return ok
}

// Touch marks an entry as hit now, protecting it from eviction.
func (x *Index) Touch(scope string, id int64) {
	p := x.part(scope, false)
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.ids[id]; ok {
		p.unlink(s)
		p.pushFront(s)
	}
}

// Query returns the entries sharing at least one band with sig, best
// signature estimate first, at most limit (limit <= 0: all).
func (x *Index) Query(scope string, sig *Signature, limit int) []Candidate {
	p := x.part(scope, false)
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	var seen map[int32]struct{}
	var out []Candidate
	add := func(s int32) {
		if seen == nil {
			seen = map[int32]struct{}{}
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		sl := &p.slots[s]
		out = append(out, Candidate{ID: sl.id, Strength: sl.strength, Estimate: EstimateJaccard(sig, &sl.sig)})
	}
	for b := 0; b < x.bands; b++ {
		k := x.bandKey(sig, b)
		if s, ok := p.keys[k]; ok {
			add(s)
			for _, m := range p.multi[k] {
				add(m)
			}
		}
	}
	slices.SortFunc(out, func(a, b Candidate) int {
		if a.Estimate != b.Estimate {
			if a.Estimate > b.Estimate {
				return -1
			}
			return 1
		}
		return compareID(a.ID, b.ID)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func compareID(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Len is the number of entries of a scope.
func (x *Index) Len(scope string) int {
	p := x.part(scope, false)
	if p == nil {
		return 0
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.ids)
}

// DropScope removes a whole scope (the scope's epoch changed).
func (x *Index) DropScope(scope string) {
	x.mu.Lock()
	delete(x.parts, scope)
	x.mu.Unlock()
}

// Scopes lists the scopes with a partition.
func (x *Index) Scopes() []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make([]string, 0, len(x.parts))
	for s := range x.parts {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// Per-item costs of the memory estimate, calibrated against
// BenchmarkIndexMemory (Go swiss maps average a little over half full
// between growths; the constants include that slack).
const (
	mapItemBytes   = 27 // one map[uint64]int32 / map[int64]int32 item
	multiItemBytes = 64 // one map[uint64][]int32 item with its backing array
)

// EntryBytes is the estimated memory of one entry: its slot, its id map
// item and one band-map item per band.
func (x *Index) EntryBytes() int64 {
	return int64(unsafe.Sizeof(slot{})) + mapItemBytes + int64(x.bands)*mapItemBytes
}

// MemoryBytes estimates the memory the index holds: per entry EntryBytes,
// plus the colliding band keys and the free slots. Use it for the memory
// budget (plan: 64 MiB per scope by default).
func (x *Index) MemoryBytes() int64 {
	x.mu.RLock()
	parts := make([]*partition, 0, len(x.parts))
	for _, p := range x.parts {
		parts = append(parts, p)
	}
	x.mu.RUnlock()
	var total int64
	for _, p := range parts {
		p.mu.RLock()
		total += int64(len(p.ids))*x.EntryBytes() + int64(len(p.free))*int64(unsafe.Sizeof(slot{})) + int64(len(p.multi))*multiItemBytes
		p.mu.RUnlock()
	}
	return total
}

func (p *partition) pushFront(s int32) {
	sl := &p.slots[s]
	sl.prev, sl.next = none, p.head
	if p.head != none {
		p.slots[p.head].prev = s
	}
	p.head = s
	if p.tail == none {
		p.tail = s
	}
}

func (p *partition) unlink(s int32) {
	sl := &p.slots[s]
	if sl.prev != none {
		p.slots[sl.prev].next = sl.next
	} else {
		p.head = sl.next
	}
	if sl.next != none {
		p.slots[sl.next].prev = sl.prev
	} else {
		p.tail = sl.prev
	}
	sl.prev, sl.next = none, none
}
