package account

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// KVHubBindingNamespace maps local sup2api account IDs to remote codex-hub account IDs and key hashes.
	KVHubBindingNamespace = "hub_binding"
)

// HubBinding records a sup2api account's bound remote codex-hub account_id and account_api_key SHA-256.
type HubBinding struct {
	RemoteAccountID int64  `json:"remote_account_id,omitempty"`
	KeyHash         string `json:"key_hash,omitempty"`
}

func validHubAdminConfig(st *persona.Settings) (hubBase, hubKey string, ok bool) {
	if st == nil {
		return "", "", false
	}
	normURL, err := persona.NormalizeBaseURL(st.HubBaseURL)
	key := strings.TrimSpace(st.HubAPIKey)
	if err != nil || normURL == "" || key == "" || key == MaskedSecret {
		return "", "", false
	}
	return normURL, key, true
}

// StoreHubBinding updates hub_binding/<accountID> cleanly, avoiding cross-account leakage on key rebind.
func (s *Service) StoreHubBinding(ctx context.Context, accountID, remoteID int64, rawAccountKey string) {
	if s == nil || accountID <= 0 {
		return
	}
	var kh string
	if trimmed := strings.TrimSpace(rawAccountKey); trimmed != "" && trimmed != MaskedSecret {
		kh = hashAccountKey(trimmed)
	}
	if remoteID <= 0 && kh == "" {
		return
	}
	prev, hadPrev := s.LoadHubBinding(ctx, accountID)
	if hadPrev {
		sameKey := kh == "" || prev.KeyHash == "" || prev.KeyHash == kh
		if remoteID <= 0 && sameKey {
			remoteID = prev.RemoteAccountID
		}
		if kh == "" && (remoteID <= 0 || remoteID == prev.RemoteAccountID) {
			kh = prev.KeyHash
		}
	}
	s.writeHubBinding(ctx, accountID, HubBinding{
		RemoteAccountID: max(remoteID, 0),
		KeyHash:         kh,
	})
}

func (s *Service) writeHubBinding(ctx context.Context, accountID int64, b HubBinding) {
	kv, err := s.kv()
	if err != nil {
		return
	}
	s.writeHubBindingToKV(ctx, kv, accountID, b)
}

func (s *Service) writeHubBindingToKV(ctx context.Context, kv pluginsdk.KV, accountID int64, b HubBinding) {
	if kv == nil {
		return
	}
	raw, _ := json.Marshal(b)
	if err := kv.Set(ctx, KVHubBindingNamespace, accountKey(accountID), raw, 0); err != nil {
		s.log().Warn("codex: store hub_binding", "account_id", accountID, "error", err.Error())
	}
}

// LoadHubBinding reads hub_binding/<accountID> from KV.
func (s *Service) LoadHubBinding(ctx context.Context, accountID int64) (HubBinding, bool) {
	if s == nil || accountID <= 0 {
		return HubBinding{}, false
	}
	kv, err := s.kv()
	if err != nil {
		return HubBinding{}, false
	}
	raw, found, err := kv.Get(ctx, KVHubBindingNamespace, accountKey(accountID))
	if err != nil || !found || len(raw) == 0 {
		return HubBinding{}, false
	}
	var b HubBinding
	if json.Unmarshal(raw, &b) != nil {
		return HubBinding{}, false
	}
	return b, b.RemoteAccountID > 0 || b.KeyHash != ""
}

// LoadHubBindingsMany reads hub_binding entries for ids in a single batch KVGetMany call.
func (s *Service) LoadHubBindingsMany(ctx context.Context, ids []int64) map[int64]HubBinding {
	out := make(map[int64]HubBinding, len(ids))
	if s == nil || len(ids) == 0 {
		return out
	}
	kv, err := s.kv()
	if err != nil {
		return out
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = accountKey(id)
	}
	vals, err := pluginsdk.KVGetMany(ctx, kv, KVHubBindingNamespace, keys)
	if err != nil {
		return out
	}
	for i, v := range vals {
		if !v.Found || len(v.Value) == 0 {
			continue
		}
		var b HubBinding
		if json.Unmarshal(v.Value, &b) == nil && (b.RemoteAccountID > 0 || b.KeyHash != "") {
			out[ids[i]] = b
		}
	}
	return out
}

func (s *Service) fetchHubJSONHeaders(
	ctx context.Context,
	method, urlStr, bearer string,
	extraHeaders map[string]string,
	payload any,
) (*pluginv1.ExecutionHTTPResponse, error) {
	return s.sendHubJSONHeaders(ctx, method, urlStr, bearer, extraHeaders, payload, false)
}

func (s *Service) sendHubJSONHeaders(
	ctx context.Context,
	method, urlStr, bearer string,
	extraHeaders map[string]string,
	payload any,
	background bool,
) (*pluginv1.ExecutionHTTPResponse, error) {
	return sendHubJSONHeadersWithHost(ctx, s.host(), method, urlStr, bearer, extraHeaders, payload, background)
}

func sendHubJSONHeadersWithHost(
	ctx context.Context,
	h pluginsdk.Host,
	method, urlStr, bearer string,
	extraHeaders map[string]string,
	payload any,
	background bool,
) (*pluginv1.ExecutionHTTPResponse, error) {
	hdrs := map[string]string{
		"Accept": "application/json",
	}
	for k, v := range extraHeaders {
		if k != "" && v != "" {
			hdrs[k] = v
		}
	}
	if strings.TrimSpace(bearer) != "" {
		hdrs["Authorization"] = "Bearer " + bearer
	}
	var bodyBytes []byte
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		bodyBytes = b
		hdrs["Content-Type"] = "application/json"
	}
	return pluginsdk.SendPluginRequest(ctx, h, &pluginv1.SendPluginRequestRequest{
		Method:     method,
		Url:        urlStr,
		Headers:    hdrs,
		Body:       bodyBytes,
		Background: background,
	})
}

func verifyKeyHashHeaders(rawKey, fallbackHash string) map[string]string {
	var h string
	if clean := cleanUnmaskedSecret(rawKey); clean != "" {
		h = hashAccountKey(clean)
	} else if trimmed := strings.ToLower(strings.TrimSpace(fallbackHash)); len(trimmed) == sha256.Size*2 {
		h = trimmed
	}
	if h == "" {
		return nil
	}
	return map[string]string{HeaderHubVerifyKeyHash: h}
}

func isRetryableHubResponse(r *pluginv1.ExecutionHTTPResponse, err error) bool {
	if err != nil {
		code := status.Code(err)
		return code != codes.Unimplemented && code != codes.InvalidArgument
	}
	if r == nil {
		return true
	}
	st := int(r.GetStatus())
	return st == 0 || st == http.StatusTooManyRequests || st >= http.StatusInternalServerError
}
