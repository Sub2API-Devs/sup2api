package account

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// KVResetCountNamespace stores per-account cached reset-credit counts.
	KVResetCountNamespace = "reset_count"
	// ResetCountTTL bounds how long a cached reset count lives without refresh.
	ResetCountTTL = 7 * 24 * time.Hour
)

// ResetCount holds one account's cached available reset count and Unix-second timestamp.
type ResetCount struct {
	AvailableCount int   `json:"available_count"`
	UpdatedAt      int64 `json:"updated_at"`
}

// ResetSummaryRequest is the body of POST /reset-credits/summary.
type ResetSummaryRequest struct {
	AccountIDs []int64 `json:"account_ids"`
}

// ResetSummaryResponse answers POST /reset-credits/summary, keyed by account ID string.
type ResetSummaryResponse struct {
	Accounts map[string]ResetCount `json:"accounts"`
}

func resetCountKey(id int64) string {
	return strconv.FormatInt(id, 10)
}

// StoreResetCount caches account id's available reset-credit count in KV.
func (s *Service) StoreResetCount(ctx context.Context, id int64, n int) {
	err := s.saveCached(ctx, KVResetCountNamespace, resetCountKey(id), ResetCount{
		AvailableCount: n,
		UpdatedAt:      s.now().Unix(),
	}, ResetCountTTL)
	if err != nil {
		s.log().Warn("codex: cache the reset count", "account_id", id, "error", err.Error())
	}
}

// DeleteResetCount evicts account id's cached reset-credit count after a consume attempt.
func (s *Service) DeleteResetCount(ctx context.Context, id int64) {
	s.deleteEntry(ctx, KVResetCountNamespace, resetCountKey(id))
}

// LoadResetCounts reads cached reset counts for ids in a single batch KV call.
func (s *Service) LoadResetCounts(ctx context.Context, ids []int64) map[string]ResetCount {
	out := map[string]ResetCount{}
	h := s.host()
	if h == nil || len(ids) == 0 {
		return out
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = resetCountKey(id)
	}
	values, err := pluginsdk.KVGetMany(ctx, h.KV(), KVResetCountNamespace, keys)
	if err != nil {
		s.log().Warn("codex: read cached reset counts", "accounts", len(ids), "error", err.Error())
		return out
	}
	failed := 0
	for i, v := range values {
		if !v.Found {
			continue
		}
		var c ResetCount
		if json.Unmarshal(v.Value, &c) != nil {
			failed++
			continue
		}
		out[keys[i]] = c
	}
	if failed > 0 {
		s.log().Warn("codex: decode cached reset counts", "failed", failed, "of", len(ids))
	}
	return out
}

// HandleResetSummary returns cached reset counts for the requested accounts without hitting ChatGPT.
func (s *Service) HandleResetSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in ResetSummaryRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	ids := positiveUniqueIDs(in.AccountIDs)
	if len(ids) > manifest.MaxAccountBatch {
		return pluginsdk.BadRequest("account_ids", "max", "at most "+strconv.Itoa(manifest.MaxAccountBatch)+" accounts per request / 每次最多 "+strconv.Itoa(manifest.MaxAccountBatch)+" 个账号"), nil
	}
	if s.host() == nil {
		return errNotReady(), nil
	}
	return pluginsdk.DataResponse(ResetSummaryResponse{Accounts: s.LoadResetCounts(ctx, ids)}), nil
}

func positiveUniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
