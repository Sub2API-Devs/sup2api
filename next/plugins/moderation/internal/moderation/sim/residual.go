package sim

import "strings"

// Segment is one segment of a request as the residual extraction sees it.
type Segment struct {
	// Role is the extractor's role: user, assistant, system, developer,
	// tool (tool results), tools (tool definitions), document.
	Role string
	Text string
	// ExactPassed: the exact verdict cache has a live pass for the segment.
	ExactPassed bool
	// SharedRefs: how many hit sets of the exact cache point at the segment
	// (its hit pointers).
	SharedRefs int
}

// ResidualConfig selects the segments that make a residual.
type ResidualConfig struct {
	// Roles are the user-controlled roles kept.
	Roles []string
	// SharedRefs: a segment pointed at by this many hit sets or more is a
	// common segment (a template shared by unrelated hits) and is dropped.
	// The exact cache keeps at most 8 pointers per segment (maxSegHits).
	SharedRefs int
}

// DefaultResidualConfig keeps user turns, tool results and documents and
// drops segments shared by 6 or more hit sets.
func DefaultResidualConfig() ResidualConfig {
	return ResidualConfig{Roles: []string{"user", "tool", "document"}, SharedRefs: 6}
}

// ResidualIndices returns the indices of the segments a residual keeps:
// user-controlled roles only (no system, developer, assistant or tool
// definitions), not passed by the exact cache, not common to many hit sets,
// not blank.
func (rc ResidualConfig) ResidualIndices(segs []Segment) []int {
	var out []int
	for i, s := range segs {
		if s.ExactPassed || (rc.SharedRefs > 0 && s.SharedRefs >= rc.SharedRefs) || strings.TrimSpace(s.Text) == "" {
			continue
		}
		for _, r := range rc.Roles {
			if s.Role == r {
				out = append(out, i)
				break
			}
		}
	}
	return out
}

// Residual is the text indexed for a hit (and queried for a request): the
// kept segments joined by newlines, in request order. Empty when nothing is
// left (the hit then stays with the exact cache only).
func (rc ResidualConfig) Residual(segs []Segment) string {
	idx := rc.ResidualIndices(segs)
	parts := make([]string, len(idx))
	for i, j := range idx {
		parts[i] = segs[j].Text
	}
	return strings.Join(parts, "\n")
}
