package account

import (
	"context"
	"strconv"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// KVResetCountNamespace stores per-account cached reset-credit counts
// (no expiry, never filled: only OpenAI knows the count).
const KVResetCountNamespace = "reset_count"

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

// StoreResetCount caches account id's available reset-credit count.
func (s *Service) StoreResetCount(ctx context.Context, id int64, n int) {
	s.logCacheError(KVResetCountNamespace, id, s.resets.Store(ctx, id, ResetCount{AvailableCount: n, UpdatedAt: s.now().Unix()}))
}

// DeleteResetCount evicts account id's cached reset-credit count after a consume attempt.
func (s *Service) DeleteResetCount(ctx context.Context, id int64) {
	s.logCacheError(KVResetCountNamespace, id, s.resets.Delete(ctx, id))
}

// LoadResetCounts reads cached reset counts for ids in a single batch KV call.
func (s *Service) LoadResetCounts(ctx context.Context, ids []int64) (map[string]ResetCount, error) {
	return loadCached(ctx, s.resets, ids)
}

// HandleResetSummary returns cached reset counts for the requested accounts
// without hitting ChatGPT; 503 when the cache cannot be read.
func (s *Service) HandleResetSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.serveSummary(req, func(ids []int64) (any, error) {
		counts, err := s.LoadResetCounts(ctx, ids)
		return ResetSummaryResponse{Accounts: counts}, err
	})
}

// serveSummary answers a summary route with load's answer for the requested
// ids, or 503 when load cannot read the cache (the console then keeps what
// it shows instead of forgetting it).
func (s *Service) serveSummary(req *pluginv1.HTTPRequest, load func(ids []int64) (any, error)) (*pluginv1.HTTPResponse, error) {
	ids, bad := s.readSummaryIDs(req)
	if bad != nil {
		return bad, nil
	}
	out, err := load(ids)
	if err != nil {
		return pluginsdk.Unavailable("read the cache / 读取缓存失败: " + err.Error()), nil
	}
	return pluginsdk.DataResponse(out), nil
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
