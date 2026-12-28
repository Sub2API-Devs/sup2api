package account

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

var testQuotaHeaders = []manifest.QuotaHeader{
	{
		WindowMinutes:   "x-codex-primary-window-minutes",
		Utilization:     "x-codex-primary-used-percent",
		UtilizationUnit: "percent",
		Reset:           "x-codex-primary-reset-at",
	},
	{
		WindowMinutes:   "x-codex-secondary-window-minutes",
		Utilization:     "x-codex-secondary-used-percent",
		UtilizationUnit: "percent",
		Reset:           "x-codex-secondary-reset-at",
	},
}

type memTestKV struct {
	mu   sync.Mutex
	data map[string]map[string][]byte
}

func newMemTestKV() *memTestKV {
	return &memTestKV{data: make(map[string]map[string][]byte)}
}

func (k *memTestKV) Get(_ context.Context, ns, key string) ([]byte, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	val, ok := k.data[ns][key]
	return bytes.Clone(val), ok, nil
}

func (k *memTestKV) Set(_ context.Context, ns, key string, value []byte, _ time.Duration) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.data[ns] == nil {
		k.data[ns] = make(map[string][]byte)
	}
	k.data[ns][key] = bytes.Clone(value)
	return nil
}

func (k *memTestKV) Delete(_ context.Context, ns, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.data[ns], key)
	return nil
}

func (k *memTestKV) List(_ context.Context, ns, prefix, cursor string, _ int) ([]string, string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var keys []string
	for key := range k.data[ns] {
		if key > cursor && (prefix == "" || len(key) >= len(prefix) && key[:len(prefix)] == prefix) {
			keys = append(keys, key)
		}
	}
	return keys, "", nil
}

func (k *memTestKV) CompareAndSwap(_ context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	cur, found := k.data[ns][key]
	if found != req.ExpectFound || (found && !bytes.Equal(cur, req.Expect)) {
		return pluginsdk.KVCASResult{Swapped: false, Found: found, Current: bytes.Clone(cur)}, nil
	}
	if req.Delete {
		delete(k.data[ns], key)
		return pluginsdk.KVCASResult{Swapped: true, Found: false}, nil
	}
	if k.data[ns] == nil {
		k.data[ns] = make(map[string][]byte)
	}
	cp := bytes.Clone(req.Value)
	k.data[ns][key] = cp
	return pluginsdk.KVCASResult{Swapped: true, Found: true, Current: bytes.Clone(cp)}, nil
}

type stubAccountHost struct {
	kv *memTestKV
}

func (h *stubAccountHost) Info() pluginsdk.HostInfo { return pluginsdk.HostInfo{NodeID: "test-node"} }
func (h *stubAccountHost) Logger() *slog.Logger     { return slog.New(slog.DiscardHandler) }
func (h *stubAccountHost) Log(context.Context, slog.Level, string, map[string]string) error {
	return nil
}
func (h *stubAccountHost) KV() pluginsdk.KV                              { return h.kv }
func (h *stubAccountHost) Locks() pluginsdk.Locks                        { return nil }
func (h *stubAccountHost) Publish(context.Context, string, []byte) error { return nil }
func (h *stubAccountHost) SealSecret(context.Context, string, []byte) ([]byte, error) {
	return nil, nil
}
func (h *stubAccountHost) OpenSecret(context.Context, string, []byte) ([]byte, error) {
	return nil, nil
}
func (h *stubAccountHost) PriceUsage(context.Context, pluginsdk.PriceUsage) (*pluginsdk.PriceQuote, error) {
	return &pluginsdk.PriceQuote{}, nil
}
func (h *stubAccountHost) DSN(context.Context) (*pluginsdk.DSNInfo, error) { return nil, nil }
func (h *stubAccountHost) DB(context.Context) (*gorm.DB, error)            { return nil, nil }
func (h *stubAccountHost) AuthzCheck(context.Context, int64, string) (bool, error) {
	return true, nil
}
func (h *stubAccountHost) LedgerCredit(context.Context, pluginsdk.LedgerChange) (*pluginsdk.LedgerResult, error) {
	return nil, nil
}
func (h *stubAccountHost) LedgerDebit(context.Context, pluginsdk.LedgerChange) (*pluginsdk.LedgerResult, error) {
	return nil, nil
}
func (h *stubAccountHost) ListAccounts(context.Context, pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	return nil, "", nil
}
func (h *stubAccountHost) Account(context.Context, int64) (*pluginv1.Account, error) { return nil, nil }
func (h *stubAccountHost) SendPluginRequest(context.Context, *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	return nil, nil
}
func (h *stubAccountHost) ResolveProxyTicket(context.Context, string) (*pluginv1.AccountProxy, error) {
	return nil, nil
}
func (h *stubAccountHost) Tasks() pluginsdk.Tasks               { return nil }
func (h *stubAccountHost) Client() pluginv1.HostServiceClient   { return nil }
func (h *stubAccountHost) Egress() pluginv1.EgressServiceClient { return nil }
func (h *stubAccountHost) EgressInstalled() bool                { return false }

func makeAccountJWT(email, acctID, plan, subUntil string, iat, exp int64) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	authObj := map[string]any{"chatgpt_account_id": acctID, "chatgpt_plan_type": plan}
	if subUntil != "" {
		authObj["chatgpt_subscription_active_until"] = subUntil
	}
	payload, _ := json.Marshal(map[string]any{
		"email":                       email,
		"iat":                         iat,
		"exp":                         exp,
		"https://api.openai.com/auth": authObj,
	})
	return hdr + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func TestParseResetCreditsSortingAndCountFallback(t *testing.T) {
	raw := []byte(`{
		"credits": [
			{"id":"c-open","title":"Open","status":"available","granted_at":"2026-11-01T00:00:00Z"},
			{"id":"c-later","title":"Later","status":"available","granted_at":"2026-11-01T00:00:00Z","expires_at":"2027-03-01T00:00:00Z"},
			{"id":"c-soon","title":"Soon","status":"available","granted_at":"2026-11-01T00:00:00Z","expires_at":"2027-01-15T00:00:00Z"},
			{"id":"c-used","title":"Used","status":"redeemed","granted_at":"2026-10-01T00:00:00Z"}
		]
	}`)
	res, err := ParseResetCredits(raw)
	if err != nil {
		t.Fatalf("ParseResetCredits: %v", err)
	}
	if res.AvailableCount != 3 || len(res.Credits) != 4 {
		t.Fatalf("unexpected count/len: %+v", res)
	}
	if res.Credits[0].ID != "c-soon" || res.Credits[1].ID != "c-later" {
		t.Fatalf("expected soonest-expiry-first ordering, got %+v", res.Credits)
	}
}

func TestParseQuotaAndParseRefreshFreeDowngrade(t *testing.T) {
	now := time.Unix(1_770_000_000, 0).UTC()
	quotaBody := []byte(`{
		"plan_type": "team",
		"rate_limit": {
			"allowed": true,
			"limit_reached": false,
			"primary_window": {"used_percent": 15.0, "limit_window_seconds": 18000, "reset_at": 1770010000},
			"secondary_window": {"used_percent": 40.0, "limit_window_seconds": 604800, "reset_at": 1770500000}
		},
		"rate_limit_reset_credits": {"available_count": 3},
		"credits": {"has_credits": true, "unlimited": false, "balance": "25.00"}
	}`)
	qOut, err := ParseQuotaResponse(&pluginv1.ParseQuotaResponseRequest{
		Account: &pluginv1.Account{Id: 12, Type: TypeOAuth},
		Status:  http.StatusOK,
		Body:    quotaBody,
	}, now)
	if err != nil {
		t.Fatalf("ParseQuotaResponse: %v", err)
	}
	if qOut.ObservedPlanType != "team" || qOut.ResetCreditsCount == nil || *qOut.ResetCreditsCount != 3 ||
		qOut.Credits == nil || qOut.Credits.Balance != "25" && qOut.Credits.Balance != "25.00" ||
		qOut.Result.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR {
		t.Fatalf("unexpected QuotaOutcome: %+v", qOut)
	}

	// BIZ-08: Refresh response with downgraded "free" ID token lacking subscription_active_until clears field to nil/empty.
	oldCredsJSON := `{"access_token":"old-at","refresh_token":"old-rt","plan_type":"plus","subscription_active_until":"2027-02-01T00:00:00Z"}`
	freeJWT := makeAccountJWT("user@openai.com", "acct-12", "free", "", now.Unix(), now.Add(time.Hour).Unix())
	refBody, _ := json.Marshal(TokenResponse{
		AccessToken:  freeJWT,
		RefreshToken: "new-rt",
		IDToken:      freeJWT,
		ExpiresIn:    3600,
	})
	rOut, err := ParseRefreshResponse(&pluginv1.ParseRefreshResponseRequest{
		Account: &pluginv1.Account{Id: 12, Type: TypeOAuth, CredentialsJson: oldCredsJSON},
		Status:  http.StatusOK,
		Body:    refBody,
	}, now)
	if err != nil {
		t.Fatalf("ParseRefreshResponse: %v", err)
	}
	if rOut.Subscription.Plan != "free" || rOut.Subscription.ActiveUntil != "" {
		t.Fatalf("expected free subscription with empty ActiveUntil, got %+v", rOut.Subscription)
	}
	var patch map[string]any
	if err := json.Unmarshal([]byte(rOut.Result.GetCredentialsPatchJson()), &patch); err != nil {
		t.Fatal(err)
	}
	val, exists := patch["subscription_active_until"]
	if !exists || val != nil {
		t.Fatalf("expected subscription_active_until: null in patch to clear column, got exists=%v val=%v", exists, val)
	}
}

func TestClassifyErrorShieldsAndSingleOwnerAutoReset(t *testing.T) {
	curNow := time.Unix(1_770_100_000, 0).UTC()
	host := &stubAccountHost{kv: newMemTestKV()}
	zeroDelay := time.Duration(0)
	var consumedCount atomic.Int32
	blockConsume := make(chan struct{})

	svc := NewService(ServiceConfig{
		Host:           func() pluginsdk.Host { return host },
		Settings:       persona.DefaultSettings,
		Now:            func() time.Time { return curNow },
		AutoResetDelay: &zeroDelay,
		ExecuteResetConsume: func(ctx context.Context, accountID int64, redeemRequestID string) (AutoResetConsumeResult, error) {
			<-blockConsume
			consumedCount.Add(1)
			return AutoResetConsumeResult{Outcome: OutcomeReset, WindowsReset: 2}, nil
		},
	})
	defer svc.Shutdown(context.Background())

	ctx := context.Background()

	// 1. Image-only 429 does NOT disable the account when text windows are under 100%.
	imgResp, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account:    &pluginv1.Account{Id: 1, Type: TypeOAuth},
		Status:     http.StatusTooManyRequests,
		Headers:    map[string]string{"x-codex-active-limit": "image_gen", "x-codex-primary-window-minutes": "300", "x-codex-primary-used-percent": "20"},
		BodyPrefix: []byte(`{"error":{"message":"image limit","reset_after_seconds":45}}`),
	}, testQuotaHeaders)
	if err != nil || imgResp.GetAutomaticState() != nil {
		t.Fatalf("image 429 should not auto-disable account: resp=%+v err=%v", imgResp, err)
	}

	// 2. Credits shield: generic 429 with usable Credits returns to caller without cooldown/disable when auto_credits_mode=on.
	credResp, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: &pluginv1.Account{Id: 2, Type: TypeOAuth, SettingsJson: `{"auto_credits_mode":"on"}`},
		Status:  http.StatusTooManyRequests,
		Headers: map[string]string{
			"x-codex-primary-window-minutes": "300",
			"x-codex-primary-used-percent":   "100",
			"x-codex-primary-reset-at":       "1770110000",
			"x-codex-credits-has-credits":    "true",
			"x-codex-credits-balance":        "12.00",
		},
		BodyPrefix: []byte(`{"error":{"message":"rate limit"}}`),
	}, testQuotaHeaders)
	if err != nil || credResp.GetAutomaticState() != nil || credResp.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED {
		t.Fatalf("credits shield failed: resp=%+v err=%v", credResp, err)
	}

	// 3. HTTP 403 request_authorization_denied: body returns to client, x-error-json fails over.
	b64Err := base64.StdEncoding.EncodeToString([]byte(`{"error":{"code":"request_authorization_denied"}}`))
	f403Hdr, _ := ClassifyError(&pluginv1.ClassifyErrorRequest{
		Status:  http.StatusForbidden,
		Headers: map[string]string{"x-error-json": b64Err},
	}, testQuotaHeaders, curNow)
	f403Body, _ := ClassifyError(&pluginv1.ClassifyErrorRequest{
		Status:     http.StatusForbidden,
		BodyPrefix: []byte(`{"error":{"code":"request_authorization_denied"}}`),
	}, testQuotaHeaders, curNow)
	if f403Hdr.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
		f403Body.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT {
		t.Fatalf("403 request_authorization_denied mismatch: hdr=%v body=%v", f403Hdr.GetAction(), f403Body.GetAction())
	}

	// 4. Single-owner auto_reset + ShouldShieldRateLimit429 (inflight + 15s post-done grace).
	reset7d := curNow.Add(5 * 24 * time.Hour).Unix()
	arResp, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: &pluginv1.Account{Id: 7, Type: TypeOAuth, SettingsJson: `{"auto_reset_mode":"on"}`},
		Status:  http.StatusTooManyRequests,
		Headers: map[string]string{
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       "1770532000",
		},
		BodyPrefix: []byte(`{"error":{"code":"usage_limit_reached","resets_at":1770532000}}`),
	}, testQuotaHeaders)
	_ = reset7d
	if err != nil || arResp.GetAutomaticState() != nil || arResp.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER {
		t.Fatalf("auto_reset should suppress ACTION_DISABLE into 15s failover cooldown: %+v err=%v", arResp, err)
	}
	if !svc.ShouldShieldRateLimit429(ctx, 7) {
		t.Fatal("expected ShouldShieldRateLimit429=true while auto_reset is inflight")
	}

	close(blockConsume)
	_ = svc.WaitAsync(ctx)
	if consumedCount.Load() != 1 {
		t.Fatalf("expected single-owner ExecuteResetConsume called once, got %d", consumedCount.Load())
	}

	// Still shielded within 15s post-done grace window.
	curNow = curNow.Add(10 * time.Second)
	if !svc.ShouldShieldRateLimit429(ctx, 7) {
		t.Fatal("expected ShouldShieldRateLimit429=true within 15s post-done grace window")
	}
	// Shield expires after 15s post-done grace window.
	curNow = curNow.Add(6 * time.Second)
	if svc.ShouldShieldRateLimit429(ctx, 7) {
		t.Fatal("expected ShouldShieldRateLimit429=false after 15s post-done grace window")
	}
}
