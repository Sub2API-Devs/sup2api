package app

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

// grantsCache reads again when the version or revision moved, never caches
// revision 0 or a failed read, keeps the newer revision when concurrent
// checks race, and caches nothing when nil.
func TestGrantsCache(t *testing.T) {
	reads := 0
	read := func() (map[string]json.RawMessage, error) {
		reads++
		return map[string]json.RawMessage{"kv": json.RawMessage(`{}`)}, nil
	}
	fail := func() (map[string]json.RawMessage, error) { reads++; return nil, errors.New("down") }
	c := &grantsCache{}
	steps := []struct {
		version string
		rev     int64
		read    func() (map[string]json.RawMessage, error)
		reads   int
	}{
		{"1.0.0", 3, read, 1},
		{"1.0.0", 3, read, 1}, // hit
		{"1.0.0", 4, fail, 2}, // moved, failed: not cached
		{"1.0.0", 4, read, 3},
		{"1.0.0", 4, read, 3},
		{"1.1.0", 4, read, 4}, // another version
		{"1.1.0", 0, read, 5}, // unknown
		{"1.1.0", 0, read, 6},
	}
	for i, s := range steps {
		_, _ = c.granted("p", s.version, s.rev, s.read)
		if reads != s.reads {
			t.Fatalf("step %d: %d reads, want %d", i, reads, s.reads)
		}
	}
	// An older revision read late does not replace a newer entry.
	_, _ = c.granted("p", "1.1.0", 3, read)
	if e := c.entries["p"]; e.revision != 4 {
		t.Fatalf("entry revision = %d, want 4", e.revision)
	}
	var none *grantsCache
	if _, err := none.granted("p", "1.0.0", 3, read); err != nil || reads != 8 {
		t.Fatalf("nil cache: err %v, reads %d", err, reads)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			_, _ = c.granted("q", "1.0.0", int64(i+1), func() (map[string]json.RawMessage, error) { return nil, nil })
		})
	}
	wg.Wait()
	if e := c.entries["q"]; e.revision != 8 {
		t.Fatalf("after concurrent checks the entry is at revision %d, want 8", e.revision)
	}
}
