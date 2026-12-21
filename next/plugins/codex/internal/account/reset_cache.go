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

func accountKey(id int64) string {
	return strconv.FormatInt(id, 10)
}

// StoreResetCount caches account id's available reset-credit count in KV.
func (s *Service) StoreResetCount(ctx context.Context, id int64, n int) {
	err := s.saveCached(ctx, KVResetCountNamespace, accountKey(id), ResetCount{
		AvailableCount: n,
		UpdatedAt:      s.now().Unix(),
	}, ResetCountTTL)
	if err != nil {
		s.log().Warn("codex: cache the reset count", "account_id", id, "error", err.Error())
	}
}

// DeleteResetCount evicts account id's cached reset-credit count after a consume attempt.
func (s *Service) DeleteResetCount(ctx context.Context, id int64) {
	s.deleteEntry(ctx, KVResetCountNamespace, accountKey(id))
}

// LoadResetCounts reads cached reset counts for ids in a single batch KV call.
func (s *Service) LoadResetCounts(ctx context.Context, ids []int64) map[string]ResetCount {
	return loadCachedMany[ResetCount](ctx, s, KVResetCountNamespace, ids)
}

// HandleResetSummary returns cached reset counts for the requested accounts without hitting ChatGPT.
func (s *Service) HandleResetSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	ids, bad := s.readSummaryIDs(req)
	if bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(ResetSummaryResponse{Accounts: s.LoadResetCounts(ctx, ids)}), nil
}

// readSummaryIDs decodes a summary route's {"account_ids": [...]} body into
// positive unique ids, refusing callers without a console user, oversized
// batches and an unready host.
func (s *Service) readSummaryIDs(req *pluginv1.HTTPRequest) ([]int64, *pluginv1.HTTPResponse) {
	if req.GetCaller().GetUserId() <= 0 {
		return nil, pluginsdk.Unauthenticated()
	}
	var in ResetSummaryRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return nil, errInvalidJSON()
	}
	ids := positiveUniqueIDs(in.AccountIDs)
	if len(ids) > manifest.MaxAccountBatch {
		return nil, pluginsdk.BadRequest("account_ids", "max", "at most "+strconv.Itoa(manifest.MaxAccountBatch)+" accounts per request / 每次最多 "+strconv.Itoa(manifest.MaxAccountBatch)+" 个账号")
	}
	if s.host() == nil {
		return nil, errNotReady()
	}
	return ids, nil
}

// loadCachedMany reads one KV namespace's JSON entries for ids in a single
// batch call, keyed by account ID string; unreadable entries are skipped.
func loadCachedMany[T any](ctx context.Context, s *Service, ns string, ids []int64) map[string]T {
	out := map[string]T{}
	h := s.host()
	if h == nil || len(ids) == 0 {
		return out
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = accountKey(id)
	}
	values, err := pluginsdk.KVGetMany(ctx, h.KV(), ns, keys)
	if err != nil {
		s.log().Warn("codex: read cached account entries", "namespace", ns, "accounts", len(ids), "error", err.Error())
		return out
	}
	failed := 0
	for i, v := range values {
		if !v.Found {
			continue
		}
		var c T
		if json.Unmarshal(v.Value, &c) != nil {
			failed++
			continue
		}
		out[keys[i]] = c
	}
	if failed > 0 {
		s.log().Warn("codex: decode cached account entries", "namespace", ns, "failed", failed, "of", len(ids))
	}
	return out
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
