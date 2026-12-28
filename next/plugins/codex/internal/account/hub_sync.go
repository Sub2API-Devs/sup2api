package account

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const settingsPushTimeout = 5 * time.Second

// PushSettingsToHub sends st.HubSettingsPayload() to PUT <hubBase>/api/v1/settings.
func (s *Service) PushSettingsToHub(ctx context.Context, hubBase, hubKey string, st *persona.Settings) error {
	return s.pushSettingsWithHost(ctx, s.host(), hubBase, hubKey, st)
}

func (s *Service) pushSettingsWithHost(ctx context.Context, h pluginsdk.Host, hubBase, hubKey string, st *persona.Settings) error {
	if s == nil || h == nil || hubBase == "" || hubKey == "" {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, settingsPushTimeout)
	defer cancel()
	r, err := sendHubJSONWithHost(pctx, h, http.MethodPut, hubBase+HubSettingsPath, hubKey, st.HubSettingsPayload(), false)
	if err != nil {
		return err
	}
	if r == nil || r.GetStatus() == 0 {
		tErr := ""
		if r != nil {
			tErr = r.GetTransportError()
		}
		return fmt.Errorf("codex-hub unreachable: %s", snippetText(tErr, hubKey))
	}
	if r.GetStatus() < 200 || r.GetStatus() > 299 {
		return fmt.Errorf("HTTP %d: %s", r.GetStatus(), snippetText(string(r.GetBody()), hubKey))
	}
	return nil
}

// OnSettingsConfigured resets cached remote state and pulls authoritative global settings
// synchronously from codex-hub without overwriting remote state or spawning retry goroutines.
// If ValidateSettings just deferred an explicit remote settings push for a newly saved hub_base_url,
// that one-shot push is flushed first now that the host allowlists hub_base_url.
func (s *Service) OnSettingsConfigured(ctx context.Context, st *persona.Settings) {
	if s == nil {
		return
	}
	s.resetRemoteSettingsCache()
	s.invalidatePolicySync()
	hubBase, hubKey, ok := validHubAdminConfig(st)
	if !ok || s.host() == nil {
		s.clearPendingRemotePush()
		return
	}
	if pending := s.takePendingRemotePush(hubBase, hubKey); pending != nil {
		if err := s.pushSettingsWithHost(ctx, s.host(), hubBase, hubKey, pending); err == nil {
			s.StoreRemoteSettings(pending)
		}
	}
	_, _, _ = s.fetchAndCacheRemoteSettings(ctx)
}

func hasHostAccountDeltaFields(ev AccountEvent) bool {
	if ev.Type == EventAccountCreated {
		return true
	}
	return ev.Changed("name") || ev.Changed("status") || ev.Changed("proxy_id") || ev.Changed("proxy")
}

func (s *Service) syncAccountOnEvent(ctx context.Context, ev AccountEvent) error {
	h := s.host()
	if h == nil || ev.AccountID <= 0 {
		return nil
	}
	if ev.Type == EventAccountUpdated && !hasHostAccountDeltaFields(ev) && !ev.Changed("credentials") {
		return nil
	}
	acc, err := h.Account(ctx, ev.AccountID)
	if status.Code(err) == codes.NotFound || status.Code(err) == codes.Unimplemented {
		return nil
	}
	if err != nil {
		return err
	}
	if acc == nil || (acc.GetId() > 0 && acc.GetId() != ev.AccountID) {
		return nil
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	if sub := creds.Subscription(); sub.known() && (ev.Type == EventAccountCreated || ev.Changed("credentials")) {
		s.StoreSubscription(ctx, ev.AccountID, sub)
	}

	prevBind, _ := s.LoadHubBinding(ctx, ev.AccountID)
	rawKey := cleanUnmaskedSecret(creds.AccountAPIKey)
	var newKeyHash string
	if rawKey != "" {
		newKeyHash = hashAccountKey(rawKey)
	}
	sameKey := newKeyHash == "" || prevBind.KeyHash == "" || prevBind.KeyHash == newKeyHash
	remoteID := creds.RemoteAccountID
	if remoteID <= 0 && sameKey {
		remoteID = prevBind.RemoteAccountID
	}
	effHash := newKeyHash
	if effHash == "" && sameKey {
		effHash = prevBind.KeyHash
	}
	if remoteID > 0 || effHash != "" {
		s.writeHubBindingToKV(ctx, h.KV(), ev.AccountID, HubBinding{
			RemoteAccountID: remoteID,
			KeyHash:         effHash,
		})
	}

	patch := buildHostDeltaAccountPatch(acc, ev)
	if len(patch) == 0 {
		return nil
	}
	st := s.settings()
	hubBase, _ := persona.NormalizeBaseURL(st.HubBaseURL)
	if hubBase == "" {
		return nil
	}
	hubKey := cleanUnmaskedSecret(st.HubAPIKey)
	resolvedID, syncErr := s.patchHubAccountChecked(ctx, h, hubBase, hubKey, remoteID, rawKey, effHash, patch, true)
	if syncErr != nil {
		return syncErr
	}
	if resolvedID > 0 && resolvedID != remoteID {
		s.writeHubBindingToKV(ctx, h.KV(), ev.AccountID, HubBinding{
			RemoteAccountID: resolvedID,
			KeyHash:         effHash,
		})
	}
	return nil
}

func buildHostDeltaAccountPatch(acc *pluginv1.Account, ev AccountEvent) map[string]any {
	patch := make(map[string]any, 4)
	isCreate := ev.Type == EventAccountCreated
	if isCreate || ev.Changed("name") {
		if name := strings.TrimSpace(acc.GetName()); name != "" {
			patch["name"] = name
		}
	}
	if isCreate || ev.Changed("status") {
		switch st := strings.ToLower(strings.TrimSpace(acc.GetProperties().GetStatus())); st {
		case "active", "disabled":
			patch["status"] = st
		}
	}
	if isCreate {
		if proxyURL := FormatAccountProxyURL(acc.GetProxy()); proxyURL != "" {
			patch["proxy_url"] = proxyURL
		}
		return patch
	}
	if ev.Changed("proxy_id") || ev.Changed("proxy") {
		if proxyURL := FormatAccountProxyURL(acc.GetProxy()); proxyURL != "" {
			patch["proxy_url"] = proxyURL
		} else {
			patch["clear_proxy"] = true
		}
	}
	return patch
}

func (s *Service) patchHubAccountChecked(
	ctx context.Context,
	h pluginsdk.Host,
	hubBase, hubAdminKey string,
	remoteID int64,
	accountAPIKey, fallbackKeyHash string,
	patch map[string]any,
	background bool,
) (int64, error) {
	cleanAcctKey := cleanUnmaskedSecret(accountAPIKey)
	proxyURL, _ := patch["proxy_url"].(string)
	verifyHdrs := verifyKeyHashHeaders(cleanAcctKey, fallbackKeyHash)
	if remoteID > 0 && hubAdminKey != "" {
		urlStr := hubBase + HubAccountsPrefix + strconv.FormatInt(remoteID, 10)
		r, err := sendHubJSONHeadersWithHost(ctx, h, http.MethodPatch, urlStr, hubAdminKey, verifyHdrs, patch, background)
		if status.Code(err) == codes.Unimplemented {
			return remoteID, nil
		}
		if err == nil && r != nil && r.GetStatus() >= 200 && r.GetStatus() <= 299 {
			data := unwrapHubData(r.GetBody())
			return max(cmp.Or(data.Get("account_id").Int(), data.Get("id").Int(), remoteID), 0), nil
		}
		if isRetryableHubResponse(r, err) {
			return remoteID, fmt.Errorf("codex: patch remote account %d: %s", remoteID, formatHubWarning(r, err, hubAdminKey, cleanAcctKey, proxyURL))
		}
		if r == nil || r.GetStatus() != http.StatusNotFound || cleanAcctKey == "" {
			return remoteID, nil
		}
	}
	if cleanAcctKey == "" {
		return remoteID, nil
	}
	r, err := sendHubJSONWithHost(ctx, h, http.MethodPatch, hubBase+HubAccountSelfPath, cleanAcctKey, patch, background)
	if status.Code(err) == codes.Unimplemented {
		return remoteID, nil
	}
	if isRetryableHubResponse(r, err) {
		return remoteID, fmt.Errorf("codex: patch self account: %s", formatHubWarning(r, err, hubAdminKey, cleanAcctKey, proxyURL))
	}
	if r == nil || r.GetStatus() < 200 || r.GetStatus() > 299 {
		return remoteID, nil
	}
	data := unwrapHubData(r.GetBody())
	return max(cmp.Or(data.Get("account_id").Int(), data.Get("id").Int(), remoteID), 0), nil
}

func (s *Service) syncAccountStatusToHub(ctx context.Context, accountID int64, accountStatus string) error {
	if accountStatus != "active" && accountStatus != "disabled" {
		return nil
	}
	h := s.host()
	hubBase, _ := persona.NormalizeBaseURL(s.settings().HubBaseURL)
	if hubBase == "" || h == nil {
		return nil
	}
	hubKey := cleanUnmaskedSecret(s.settings().HubAPIKey)
	patch := map[string]any{"status": accountStatus}
	bind, _ := s.LoadHubBinding(ctx, accountID)
	if bind.RemoteAccountID > 0 && bind.KeyHash != "" && hubKey != "" {
		urlStr := hubBase + HubAccountsPrefix + strconv.FormatInt(bind.RemoteAccountID, 10)
		r, err := sendHubJSONHeadersWithHost(ctx, h, http.MethodPatch, urlStr, hubKey, verifyKeyHashHeaders("", bind.KeyHash), patch, true)
		if status.Code(err) == codes.Unimplemented || (err == nil && r != nil && r.GetStatus() >= 200 && r.GetStatus() <= 299) {
			return nil
		}
		if isRetryableHubResponse(r, err) {
			return fmt.Errorf("codex: sync status for remote account %d: %s", bind.RemoteAccountID, formatHubWarning(r, err, hubKey))
		}
		if r != nil && r.GetStatus() != http.StatusNotFound {
			return nil
		}
	}
	acc, err := h.Account(ctx, accountID)
	if status.Code(err) == codes.NotFound || status.Code(err) == codes.Unimplemented {
		return nil
	}
	if err != nil {
		return err
	}
	if acc == nil {
		return nil
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	remID := cmp.Or(creds.RemoteAccountID, bind.RemoteAccountID)
	resolvedID, syncErr := s.patchHubAccountChecked(ctx, h, hubBase, hubKey, remID, creds.AccountAPIKey, bind.KeyHash, patch, true)
	if syncErr != nil {
		return syncErr
	}
	if resolvedID > 0 || creds.AccountAPIKey != "" {
		s.StoreHubBinding(ctx, accountID, resolvedID, creds.AccountAPIKey)
	}
	return nil
}

func (s *Service) deleteAccountFromHub(ctx context.Context, accountID int64) error {
	bind, ok := s.LoadHubBinding(ctx, accountID)
	if !ok || bind.RemoteAccountID <= 0 {
		s.deleteEntry(ctx, KVHubBindingNamespace, accountKey(accountID))
		return nil
	}
	hubBase, hubKey, valid := validHubAdminConfig(s.settings())
	if !valid || s.host() == nil {
		s.deleteEntry(ctx, KVHubBindingNamespace, accountKey(accountID))
		return nil
	}
	urlStr := hubBase + HubAccountsPrefix + strconv.FormatInt(bind.RemoteAccountID, 10)
	r, err := sendHubJSONHeadersWithHost(ctx, s.host(), http.MethodDelete, urlStr, hubKey, verifyKeyHashHeaders("", bind.KeyHash), nil, true)
	if status.Code(err) == codes.Unimplemented {
		s.deleteEntry(ctx, KVHubBindingNamespace, accountKey(accountID))
		return nil
	}
	if isRetryableHubResponse(r, err) {
		return fmt.Errorf("codex: delete remote account %d: %s", bind.RemoteAccountID, formatHubWarning(r, err, hubKey))
	}
	st := int(r.GetStatus())
	code, _ := extractHubError(r.GetBody())
	if (st >= 200 && st <= 299) || st == http.StatusNotFound || (st == http.StatusConflict && (code == "" || code == "account_key_mismatch")) {
		s.deleteEntry(ctx, KVHubBindingNamespace, accountKey(accountID))
	}
	return nil
}
