package app

import (
	"encoding/json"
	"sync"
)

// grantsCache keeps, per plugin, the grants of one local version last read
// at an authorization revision (plugin_auth_revisions, migration 0136):
// triggers raise the revision in every transaction that writes a grant, so
// grants read after a revision hold every write up to it. Safe for
// concurrent use; a nil cache caches nothing.
type grantsCache struct {
	mu      sync.Mutex
	entries map[string]grantsEntry // by plugin key
}

type grantsEntry struct {
	version  string
	revision int64
	granted  map[string]json.RawMessage
}

// granted returns the grants of key@version cached at revision, else what
// read returns, cached when it succeeds. revision must have been read
// before read runs; 0 (unknown) is never cached.
func (c *grantsCache) granted(key, version string, revision int64, read func() (map[string]json.RawMessage, error)) (map[string]json.RawMessage, error) {
	if c == nil || revision == 0 {
		return read()
	}
	c.mu.Lock()
	e, ok := c.entries[key]
	c.mu.Unlock()
	if ok && e.version == version && e.revision == revision {
		return e.granted, nil
	}
	granted, err := read()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Concurrent checks: keep the entry of the newer revision.
	if old, ok := c.entries[key]; !ok || old.version != version || old.revision <= revision {
		if c.entries == nil {
			c.entries = map[string]grantsEntry{}
		}
		c.entries[key] = grantsEntry{version: version, revision: revision, granted: granted}
	}
	return granted, nil
}
