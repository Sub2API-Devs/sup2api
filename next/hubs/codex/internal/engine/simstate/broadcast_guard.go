package simstate

import (
	"encoding/json"
	"strings"
)

type metaRevProbe struct {
	Revision uint64 `json:"rev"`
}

type poolSeqProbe struct {
	SessionSeq uint64 `json:"s_seq"`
	TurnSeq    uint64 `json:"t_seq"`
}

type stateGenProbe struct {
	RebindGeneration uint64 `json:"rebind_gen"`
	TokenGeneration  uint64 `json:"token_gen"`
}

type encRingTsProbe struct {
	UpdatedAtMs int64 `json:"updated_at_ms"`
}

// AcceptBroadcast rejects out-of-order or stale cluster Pub/Sub payloads before
// they can regress local L1 entries ([P1] F-03):
//   - thr:meta:*: reject if existing.Revision > incoming.Revision
//   - cli:pool:*: reject if existing.SessionSeq > incoming.SessionSeq or
//     (existing.SessionSeq == incoming.SessionSeq && existing.TurnSeq > incoming.TurnSeq)
//   - cli:state:*: reject if existing.TokenGeneration > incoming.TokenGeneration
func AcceptBroadcast(key string, existingL1, incoming []byte) bool {
	if len(existingL1) == 0 || len(incoming) == 0 {
		return true
	}
	switch {
	case strings.HasPrefix(key, "thr:meta:"):
		var cur, inc metaRevProbe
		if json.Unmarshal(existingL1, &cur) != nil || json.Unmarshal(incoming, &inc) != nil {
			return true
		}
		return cur.Revision <= inc.Revision

	case strings.HasPrefix(key, "cli:pool:"):
		var cur, inc poolSeqProbe
		if json.Unmarshal(existingL1, &cur) != nil || json.Unmarshal(incoming, &inc) != nil {
			return true
		}
		if cur.SessionSeq > inc.SessionSeq {
			return false
		}
		if cur.SessionSeq == inc.SessionSeq && cur.TurnSeq > inc.TurnSeq {
			return false
		}
		return true

	case strings.HasPrefix(key, "cli:state:"):
		var cur, inc stateGenProbe
		if json.Unmarshal(existingL1, &cur) != nil || json.Unmarshal(incoming, &inc) != nil {
			return true
		}
		if cur.RebindGeneration != inc.RebindGeneration {
			return cur.RebindGeneration < inc.RebindGeneration
		}
		return cur.TokenGeneration <= inc.TokenGeneration

	case strings.HasPrefix(key, PrefixAccountEncRing):
		var cur, inc encRingTsProbe
		if json.Unmarshal(existingL1, &cur) != nil || json.Unmarshal(incoming, &inc) != nil {
			return true
		}
		return cur.UpdatedAtMs <= inc.UpdatedAtMs

	default:
		return true
	}
}
