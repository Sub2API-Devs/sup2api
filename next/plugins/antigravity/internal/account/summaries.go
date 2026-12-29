package account

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strconv"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	// SubscriptionSummaryPath returns cached plan, project_id, egress, and family group summaries.
	SubscriptionSummaryPath = "/subscription/summary"
)

// BatchAccountsRequest is the JSON body of POST /subscription/summary and POST /issue/summary.
type BatchAccountsRequest struct {
	AccountIDs []int64 `json:"account_ids"`
}

// SubscriptionSummaryResponse answers POST /subscription/summary.
type SubscriptionSummaryResponse struct {
	Accounts map[string]AccountSummary `json:"accounts"`
}

type summaryBatchTarget struct {
	localID  int64
	remoteID int64
	rawKey   string
	keyHash  string
	fallback AccountSummary
}

// StoreSummary caches sum for account id in Host.KV.
func (s *Service) StoreSummary(ctx context.Context, id int64, sum AccountSummary) {
	if id <= 0 || !sum.known() {
		return
	}
	if sum.UpdatedAt <= 0 {
		sum.UpdatedAt = s.now().Unix()
	}
	if err := s.summaries.Load().Store(ctx, id, sum); err != nil {
		s.log().Warn("antigravity: store summary cache", "account_id", id, "error", err.Error())
	}
}

// DeleteSummary evicts account id's cached summary.
func (s *Service) DeleteSummary(ctx context.Context, id int64) {
	if err := s.summaries.Load().Delete(ctx, id); err != nil {
		s.log().Warn("antigravity: delete summary cache", "account_id", id, "error", err.Error())
	}
}

func (s *Service) peekCachedSummary(ctx context.Context, id int64) AccountSummary {
	h := s.host()
	if h == nil || h.KV() == nil || id <= 0 {
		return AccountSummary{}
	}
	raw, found, err := h.KV().Get(ctx, KVSummaryNamespace, accountKey(id))
	var sum AccountSummary
	if err != nil || !found || json.Unmarshal(raw, &sum) != nil {
		return AccountSummary{}
	}
	return sum
}

// HandleSubscriptionSummary serves POST /subscription/summary.
func (s *Service) HandleSubscriptionSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	ids, bad := s.validateBatchReadRequest(ctx, req)
	if bad != nil {
		return bad, nil
	}
	if len(ids) == 0 {
		return pluginsdk.DataResponse(SubscriptionSummaryResponse{Accounts: map[string]AccountSummary{}}), nil
	}
	vals, err := s.summaries.Load().GetMany(ctx, ids)
	if err != nil && len(vals) == 0 {
		return pluginsdk.Unavailable("read subscription summaries / 读取订阅摘要失败: " + err.Error()), nil
	}
	out := make(map[string]AccountSummary, len(vals))
	for id, v := range vals {
		if v.known() {
			out[accountKey(id)] = v
		}
	}
	return pluginsdk.DataResponse(SubscriptionSummaryResponse{Accounts: out}), nil
}

func (s *Service) validateBatchReadRequest(ctx context.Context, req *pluginv1.HTTPRequest) ([]int64, *pluginv1.HTTPResponse) {
	if bad := s.hub.SignedIn(req); bad != nil {
		return nil, bad
	}
	var in BatchAccountsRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return nil, errInvalidJSON()
	}
	if len(in.AccountIDs) > manifest.MaxAccountBatch {
		return nil, pluginsdk.BadRequest("account_ids", "too_many", "too many account_ids / 单次请求的账号数量超出上限")
	}
	ids := dedupPositiveIDs(in.AccountIDs)
	if len(ids) == 0 {
		return nil, nil // no account is touched
	}
	if denied := pluginsdk.RequireAccounts(ctx, s.host(), req, manifest.AccountsRead, ids...); denied != nil {
		return nil, denied
	}
	return ids, nil
}

func dedupPositiveIDs(in []int64) []int64 {
	out := make([]int64, 0, len(in))
	seen := make(map[int64]bool, len(in))
	for _, id := range in {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (s *Service) fillSummaries(ctx context.Context, ids []int64) (map[int64]AccountSummary, error) {
	out := make(map[int64]AccountSummary, len(ids))
	h := s.host()
	if h == nil || len(ids) == 0 {
		return out, nil
	}
	bindings := s.LoadHubBindingsMany(ctx, ids)
	targets := make([]summaryBatchTarget, 0, len(ids))
	for _, id := range ids {
		acc, err := h.Account(ctx, id)
		if err != nil {
			s.log().Debug("antigravity: read account for summary", "account_id", id, "error", err.Error())
		}
		creds, _ := ParseCredentials(acc.GetCredentialsJson())
		bind := bindings[id]
		rawKey := subhubclient.CleanSecret(creds.AccountAPIKey)
		targets = append(targets, summaryBatchTarget{
			localID:  id,
			remoteID: cmp.Or(creds.RemoteAccountID, bind.RemoteAccountID),
			rawKey:   rawKey,
			keyHash:  cmp.Or(subhubclient.NormalizeKeyHash(rawKey), bind.KeyHash),
			fallback: creds.Summary(),
		})
	}
	s.fetchHubSummariesBatch(ctx, targets, s.now().Unix(), out)
	maps.DeleteFunc(out, func(_ int64, v AccountSummary) bool { return !v.known() })
	return out, nil
}

func (s *Service) fetchHubSummariesBatch(
	ctx context.Context,
	targets []summaryBatchTarget,
	nowUnix int64,
	out map[int64]AccountSummary,
) {
	applyFallback := func(t summaryBatchTarget) {
		if t.fallback.known() {
			fb := t.fallback
			fb.UpdatedAt = nowUnix
			out[t.localID] = fb
		}
	}
	hubBase, hubKey := s.hub.Connection()
	payload, hasKeys := buildSummariesPayload(targets)
	if hubBase == "" || hubKey == "" || !hasKeys {
		for _, t := range targets {
			applyFallback(t)
		}
		return
	}
	r, err := s.hub.Send(ctx, subhubclient.Request{
		Method:     http.MethodPost,
		URL:        hubBase + subhubclient.HubAccountsSummariesPath,
		Bearer:     hubKey,
		Payload:    payload,
		Background: true,
	})
	if !hubSucceeded(r, err) {
		for _, t := range targets {
			applyFallback(t)
		}
		return
	}
	data := hubData(r.GetBody())
	byID, byKey := data.Get("by_id"), data.Get("by_key")
	for _, t := range targets {
		item := lookupSummaryObject(byID, byKey, t.remoteID, t.keyHash)
		if !item.IsObject() {
			applyFallback(t)
			continue
		}
		view := parseRemoteAccountView(item, t.remoteID)
		if view.RemoteAccountID > 0 {
			s.StoreHubBinding(ctx, t.localID, view.RemoteAccountID, t.rawKey)
		}
		sum := summaryFromRemoteView(view, nowUnix)
		if sum.known() {
			out[t.localID] = sum
		} else {
			applyFallback(t)
		}
	}
}

func buildSummariesPayload(targets []summaryBatchTarget) (map[string]any, bool) {
	var remIDs []int64
	var rawKeys, hashes []string
	seenID, seenKey, seenHash := map[int64]bool{}, map[string]bool{}, map[string]bool{}
	for _, t := range targets {
		if t.remoteID > 0 && !seenID[t.remoteID] {
			seenID[t.remoteID] = true
			remIDs = append(remIDs, t.remoteID)
		}
		if t.rawKey != "" && !seenKey[t.rawKey] {
			seenKey[t.rawKey] = true
			rawKeys = append(rawKeys, t.rawKey)
		}
		if t.keyHash != "" && !seenHash[t.keyHash] {
			seenHash[t.keyHash] = true
			hashes = append(hashes, t.keyHash)
		}
	}
	if len(remIDs) == 0 && len(rawKeys) == 0 && len(hashes) == 0 {
		return nil, false
	}
	body := map[string]any{}
	if len(remIDs) > 0 {
		body["account_ids"] = remIDs
	}
	if len(rawKeys) > 0 {
		body["account_api_keys"] = rawKeys
	}
	if len(hashes) > 0 {
		body["key_hashes"] = hashes
	}
	return body, true
}

func lookupSummaryObject(byID, byKey gjson.Result, remoteID int64, keyHash string) gjson.Result {
	if remoteID > 0 && byID.IsObject() {
		if item := byID.Get(strconv.FormatInt(remoteID, 10)); item.IsObject() {
			return item
		}
	}
	if keyHash != "" && byKey.IsObject() {
		if item := byKey.Get(keyHash); item.IsObject() {
			return item
		}
	}
	return gjson.Result{}
}
