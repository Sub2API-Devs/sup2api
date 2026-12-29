package httpapi

import (
	"context"
	"net/http"
	"slices"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const maxSummaryBatch = 1000

// SummariesRequest names the accounts a gateway asks about, by ID, key or key hash.
type SummariesRequest struct {
	AccountIDs     []int64  `json:"account_ids"`
	AccountAPIKeys []string `json:"account_api_keys"`
	KeyHashes      []string `json:"key_hashes"`
}

// SummarySource finds accounts of the view type V. Unknown ones are left out.
type SummarySource[V any] interface {
	ListAccountSummariesByIDs(ctx context.Context, ids []int64) ([]V, error)
	ListAccountsByKeyHashes(ctx context.Context, keysOrHashes []string) (map[string]V, error)
}

// Summaries are the accounts of a SummariesRequest.
type Summaries[V any] struct {
	IDs   []int64 // in the order asked for, then those found by key, ascending
	ByID  map[int64]V
	ByKey map[string]V // by key hash
}

// LoadSummaries finds the accounts of req. More than 1000 accounts or keys are refused with a *hubcore.HubError.
func LoadSummaries[V any](ctx context.Context, src SummarySource[V], req SummariesRequest, idOf func(V) int64) (*Summaries[V], error) {
	keys := slices.Concat(req.AccountAPIKeys, req.KeyHashes)
	if len(keys) > maxSummaryBatch || len(req.AccountIDs) > maxSummaryBatch {
		return nil, &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Code: "batch_too_large",
			Message: "Too many accounts or keys in one batch / 单次查询账号或密钥数量超出上限"}
	}
	byKey, err := src.ListAccountsByKeyHashes(ctx, keys)
	if err != nil {
		return nil, err
	}
	views, err := src.ListAccountSummariesByIDs(ctx, req.AccountIDs)
	if err != nil {
		return nil, err
	}
	out := &Summaries[V]{ByID: make(map[int64]V, len(views)+len(byKey)), ByKey: byKey}
	for _, v := range views {
		out.ByID[idOf(v)] = v
	}
	for _, id := range req.AccountIDs {
		if _, found := out.ByID[id]; found && !slices.Contains(out.IDs, id) {
			out.IDs = append(out.IDs, id)
		}
	}
	asked := len(out.IDs)
	for _, v := range byKey {
		if _, found := out.ByID[idOf(v)]; !found {
			out.ByID[idOf(v)] = v
			out.IDs = append(out.IDs, idOf(v))
		}
	}
	slices.Sort(out.IDs[asked:])
	return out, nil
}

// RespondSummaries writes the accounts as show presents them.
func RespondSummaries[V, D any](c *gin.Context, s *Summaries[V], show func(V) D) {
	items, byID, byKey := make([]D, 0, len(s.IDs)), make(map[string]D, len(s.IDs)), make(map[string]D, len(s.ByKey))
	for _, id := range s.IDs {
		item := show(s.ByID[id])
		items, byID[strconv.FormatInt(id, 10)] = append(items, item), item
	}
	for hash, v := range s.ByKey {
		byKey[hash] = show(v)
	}
	RespondData(c, http.StatusOK, gin.H{"items": items, "by_id": byID, "by_key": byKey})
}
