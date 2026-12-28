package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/valkey"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

func openRawTestGormDB(t *testing.T, env *hubTestEnv) *gorm.DB {
	t.Helper()
	cfg, err := gormpg.ParseConfig(env.dsn)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.RuntimeParams["search_path"] = env.schema
	db, sqlDB, err := gormpg.Open(cfg, gormpg.Options{
		Pool: gormpg.Settings{MaxConns: 2},
		Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
	})
	if err != nil {
		t.Fatalf("gormpg.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func TestSecurityRowBoundAADCrossRowSwapAndBootstrapKeyCleanup(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	db := openRawTestGormDB(t, env)

	// 1. Admin API keys must store empty key_enc (zero reversible plaintext in DB)
	//    and rotating bootstrap-admin rawOverride must revoke & delete previous bootstrap-admin rows!
	boot1 := "cxh_adm_111111111111111111111111111111111111111111111111"
	boot2 := "cxh_adm_222222222222222222222222222222222222222222222222"
	v1, _, err := env.st.CreateAdminAPIKey(ctx, "bootstrap-admin", boot1)
	if err != nil {
		t.Fatalf("CreateAdminAPIKey boot1: %v", err)
	}
	// Warm Valkey cache for boot1
	stCode, _, _ := env.doJSON(t, http.MethodGet, "/api/v1/overview", boot1, nil, nil)
	if stCode != http.StatusOK {
		t.Fatalf("boot1 GET /overview = %d, want 200", stCode)
	}

	var admRow1 store.APIKey
	if err := db.Where("id = ?", v1.ID).First(&admRow1).Error; err != nil {
		t.Fatalf("load admRow1: %v", err)
	}
	if len(admRow1.KeyEnc) != 0 {
		t.Fatalf("admin key_enc length = %d, want 0 (admin keys must never be reversibly encrypted)", len(admRow1.KeyEnc))
	}

	// Rotate bootstrap-admin to boot2 -> boot1 must be deleted & tombstoned immediately!
	v2, _, err := env.st.CreateAdminAPIKey(ctx, "bootstrap-admin", boot2)
	if err != nil || v2.ID == v1.ID {
		t.Fatalf("CreateAdminAPIKey boot2 = (%+v, %v)", v2, err)
	}
	stOld, _, _ := env.doJSON(t, http.MethodGet, "/api/v1/overview", boot1, nil, nil)
	if stOld != http.StatusUnauthorized {
		t.Fatalf("rotated old bootstrap-admin key status = %d, want 401", stOld)
	}
	stNew, _, _ := env.doJSON(t, http.MethodGet, "/api/v1/overview", boot2, nil, nil)
	if stNew != http.StatusOK {
		t.Fatalf("new bootstrap-admin key status = %d, want 200", stNew)
	}

	// 2. Row-bound AEAD AAD: cross-row ciphertext swapping between two GPT accounts / API keys MUST fail decryption!
	acc1, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:     "aad-acc-1",
		Email:    "aad1@example.com",
		ProxyURL: "http://u1:p1@198.51.100.11:8080",
		Tokens:   store.TokenPayload{AccessToken: "at_secret_row_1", RefreshToken: "rt_row_1"},
	})
	if err != nil {
		t.Fatalf("create acc1: %v", err)
	}
	acc2, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:     "aad-acc-2",
		Email:    "aad2@example.com",
		ProxyURL: "http://u2:p2@198.51.100.22:8080",
		Tokens:   store.TokenPayload{AccessToken: "at_secret_row_2", RefreshToken: "rt_row_2"},
	})
	if err != nil {
		t.Fatalf("create acc2: %v", err)
	}

	var row1, row2 store.GPTAccount
	_ = db.Where("id = ?", acc1.Account.ID).First(&row1).Error
	_ = db.Where("id = ?", acc2.Account.ID).First(&row2).Error

	// Legacy column-only AAD must NOT be able to open row-bound ciphertexts.
	ciph := env.st.Cipher()
	if _, lErr := ciph.Decrypt(row1.CredentialsEnc, []byte("codex_hub:gpt_accounts:credentials")); lErr == nil {
		t.Fatal("row1 credentials_enc unexpectedly decrypted under legacy column AAD!")
	}

	// Swap row2.CredentialsEnc onto row1 -> GetAccountRuntimeByID(acc1) MUST fail!
	_ = db.Model(&store.GPTAccount{}).Where("id = ?", row1.ID).Updates(map[string]any{"credentials_enc": row2.CredentialsEnc}).Error
	if _, swapErr := env.st.GetAccountRuntimeByID(ctx, row1.ID); swapErr == nil {
		t.Fatal("expected AEAD authentication failure when row2 credentials_enc is swapped into row1!")
	}
	// Restore credentials_enc and swap row2.ProxyEnc onto row1 -> MUST fail!
	_ = db.Model(&store.GPTAccount{}).Where("id = ?", row1.ID).Updates(map[string]any{
		"credentials_enc": row1.CredentialsEnc,
		"proxy_enc":       row2.ProxyEnc,
	}).Error
	if _, swapErr := env.st.GetAccountRuntimeByID(ctx, row1.ID); swapErr == nil {
		t.Fatal("expected AEAD authentication failure when row2 proxy_enc is swapped into row1!")
	}
	_ = db.Model(&store.GPTAccount{}).Where("id = ?", row1.ID).Updates(map[string]any{"proxy_enc": row1.ProxyEnc}).Error

	// Swap api_keys.key_enc from acc2's key onto acc1's key -> RevealAccountAPIKey(acc1) MUST fail!
	var k1, k2 store.APIKey
	_ = db.Where("account_id = ? AND status = ?", row1.ID, store.StatusActive).First(&k1).Error
	_ = db.Where("account_id = ? AND status = ?", row2.ID, store.StatusActive).First(&k2).Error
	_ = db.Model(&store.APIKey{}).Where("id = ?", k1.ID).Updates(map[string]any{"key_enc": k2.KeyEnc}).Error
	if _, revErr := env.st.RevealAccountAPIKey(ctx, row1.ID); revErr == nil {
		t.Fatal("expected AEAD authentication failure when k2.KeyEnc is swapped onto k1!")
	}

	// 3. Verify legacy column-AAD ciphertexts still decrypt via fallback AND are upgraded in-place by Migrate!
	legCreds, _ := ciph.Encrypt([]byte(`{"access_token":"at_legacy_ok"}`), []byte("codex_hub:gpt_accounts:credentials"))
	legProxy, _ := ciph.Encrypt([]byte("http://198.51.100.55:8080"), []byte("codex_hub:gpt_accounts:proxy"))
	legKey, _ := ciph.Encrypt([]byte(acc1.AccountAPIKey), []byte("codex_hub:api_keys:key"))
	legAdmEnc, _ := ciph.Encrypt([]byte(boot2), []byte("codex_hub:api_keys:key"))

	_ = db.Model(&store.GPTAccount{}).Where("id = ?", row1.ID).Updates(map[string]any{
		"credentials_enc": legCreds,
		"proxy_enc":       legProxy,
	}).Error
	_ = db.Model(&store.APIKey{}).Where("id = ?", k1.ID).Updates(map[string]any{"key_enc": legKey}).Error
	_ = db.Model(&store.APIKey{}).Where("id = ?", v2.ID).Updates(map[string]any{"key_enc": legAdmEnc}).Error

	// Fallback decrypt before Migrate works
	rtLeg, err := env.st.GetAccountRuntimeByID(ctx, row1.ID)
	if err != nil || rtLeg.Tokens.AccessToken != "at_legacy_ok" || rtLeg.AccountAPIKey != acc1.AccountAPIKey {
		t.Fatalf("legacy fallback decrypt failed: rt=%+v err=%v", rtLeg, err)
	}

	// Migrate upgrades legacy column-AAD ciphertexts to row-bound AAD and clears admin key_enc!
	if err := env.st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate legacy ciphertexts: %v", err)
	}
	_ = db.Where("id = ?", row1.ID).First(&row1).Error
	_ = db.Where("id = ?", k1.ID).First(&k1).Error
	_ = db.Where("id = ?", v2.ID).First(&admRow1).Error
	if len(admRow1.KeyEnc) != 0 {
		t.Fatalf("expected Migrate to scrub admin key_enc to empty, got %d bytes", len(admRow1.KeyEnc))
	}
	if _, lErr := ciph.Decrypt(row1.CredentialsEnc, []byte("codex_hub:gpt_accounts:credentials")); lErr == nil {
		t.Fatal("expected row1.CredentialsEnc to be upgraded off legacy column AAD")
	}
	if _, lErr := ciph.Decrypt(k1.KeyEnc, []byte("codex_hub:api_keys:key")); lErr == nil {
		t.Fatal("expected k1.KeyEnc to be upgraded off legacy column AAD")
	}
	rtUp, err := env.st.GetAccountRuntimeByID(ctx, row1.ID)
	if err != nil || rtUp.Tokens.AccessToken != "at_legacy_ok" || rtUp.ProxyURL != "http://198.51.100.55:8080" {
		t.Fatalf("GetAccountRuntimeByID after AAD upgrade failed: rt=%+v err=%v", rtUp, err)
	}
}

func TestSecurityLoginRateLimitTrustedProxiesDummyBcryptAndUniform401(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	db := openRawTestGormDB(t, env)

	// Insert a disabled user with known password -> login MUST return 401 invalid_credentials (never 403 user_disabled!)
	pwHash, _ := bcrypt.GenerateFromPassword([]byte("disabled-known-pw"), bcrypt.DefaultCost)
	disUser := store.User{
		Username:     "disabled_ops",
		PasswordHash: string(pwHash),
		Role:         store.RoleAdmin,
		Status:       store.StatusDisabled,
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}
	if err := db.Create(&disUser).Error; err != nil {
		t.Fatalf("create disabled_ops: %v", err)
	}

	// Build a server that trusts ONLY 10.250.0.1 (so 127.0.0.1 test client is untrusted and cannot spoof X-Forwarded-For!).
	strictSrv, err := httpapi.NewServer(ctx, httpapi.Config{
		Store:            env.st,
		Valkey:           env.vk,
		Enforcer:         env.enf,
		Engine:           env.eng,
		TrustedProxies:   []string{"10.250.0.1"},
		SkipSettingsSync: true,
	})
	if err != nil {
		t.Fatalf("NewServer strict TrustedProxies: %v", err)
	}
	defer func() { _ = strictSrv.Shutdown(ctx) }()
	ts := httptest.NewServer(strictSrv.Handler())
	defer ts.Close()

	postLogin := func(username, password, spoofedXFF string) (int, []byte) {
		raw, _ := json.Marshal(map[string]string{"username": username, "password": password})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/login", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if spoofedXFF != "" {
			req.Header.Set("X-Forwarded-For", spoofedXFF)
		}
		resp, dErr := http.DefaultClient.Do(req)
		if dErr != nil {
			t.Fatalf("POST /admin/login: %v", dErr)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	// 1. Disabled user with CORRECT password returns 401 invalid_credentials (identical to nonexistent user).
	codeDis, bodyDis := postLogin("disabled_ops", "disabled-known-pw", "198.51.100.1")
	codeMiss, bodyMiss := postLogin("nonexistent_user_xyz", "any-password", "198.51.100.2")
	if codeDis != http.StatusUnauthorized || gjson.GetBytes(bodyDis, "error.code").Str != "invalid_credentials" {
		t.Fatalf("disabled user login = %d %s, want 401 invalid_credentials", codeDis, bodyDis)
	}
	if codeMiss != http.StatusUnauthorized || gjson.GetBytes(bodyMiss, "error.code").Str != "invalid_credentials" {
		t.Fatalf("nonexistent user login = %d %s, want 401 invalid_credentials", codeMiss, bodyMiss)
	}

	// 2. Per-(ip, username) lockout after 5 failures even when rotating spoofed X-Forwarded-For headers!
	for i := 1; i <= valkey.LoginMaxUserFailures; i++ {
		st, _ := postLogin("admin", "bad-pw", fmt.Sprintf("203.0.113.%d", i))
		if st != http.StatusUnauthorized {
			t.Fatalf("attempt %d for admin = %d, want 401", i, st)
		}
	}
	st6, body6 := postLogin("admin", "e2e-admin-secret-pw", "203.0.113.99")
	if st6 != http.StatusTooManyRequests || gjson.GetBytes(body6, "error.code").Str != "rate_limited" {
		t.Fatalf("6th attempt for (ip, admin) = %d %s, want 429 rate_limited", st6, body6)
	}

	// 3. Per-IP lockout across distinct usernames after 25 total failures from the same IP!
	for i := 0; i < valkey.LoginMaxIPFailures; i++ {
		_, _ = postLogin(fmt.Sprintf("spray_user_%d", i), "bad-pw", fmt.Sprintf("198.51.100.%d", (i%200)+1))
	}
	stSpray, bodySpray := postLogin("fresh_username_never_tried", "bad-pw", "198.51.100.250")
	if stSpray != http.StatusTooManyRequests || gjson.GetBytes(bodySpray, "error.code").Str != "rate_limited" {
		t.Fatalf("IP spray beyond 25 failures = %d %s, want 429 rate_limited", stSpray, bodySpray)
	}

	// Fast-forward miniredis past 15m lockout window -> valid login succeeds again!
	env.mr.FastForward(16 * time.Minute)
	stOK, _ := postLogin("admin", "e2e-admin-secret-pw", "")
	if stOK != http.StatusOK {
		t.Fatalf("login after 15m lockout expiry = %d, want 200", stOK)
	}
}

func TestSecurityTombstone0msKeyRevocationSessionMaxAgeUserRoleAndLogout(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	db := openRawTestGormDB(t, env)
	adminTok := loginTestAdmin(t, env)

	accID, ak1 := importTestAccount(t, env, adminTok, nil)
	resolved1, err := env.st.ResolveAPIKey(ctx, ak1)
	if err != nil {
		t.Fatalf("ResolveAPIKey(ak1): %v", err)
	}

	// Warm Valkey cache for ak1, then rotate to ak2!
	stWarm, _, _ := env.doJSON(t, http.MethodGet, "/api/v1/account/info", ak1, nil, nil)
	if stWarm != http.StatusOK {
		t.Fatalf("warm ak1 = %d, want 200", stWarm)
	}
	rotSt, _, rotRaw := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/rotate-key", accID), adminTok, nil, nil)
	if rotSt != http.StatusOK {
		t.Fatalf("rotate-key = %d %s", rotSt, rotRaw)
	}
	ak2 := gjson.GetBytes(rotRaw, "data.account_api_key").Str

	// 1. Concurrent stale SetCachedAPIKey(NX) MUST NOT overwrite the "revoked" tombstone in Valkey!
	_ = env.vk.SetCachedAPIKey(ctx, ak1, valkey.CachedAPIKey{
		ID:        resolved1.ID,
		Name:      resolved1.Name,
		Kind:      crypto.KeyKindAccount,
		AccountID: accID,
		KeyPrefix: resolved1.KeyPrefix,
		Status:    store.StatusActive,
	}, 5*time.Minute)
	if _, cErr := env.vk.GetCachedAPIKey(ctx, ak1); !errors.Is(cErr, valkey.ErrNotFound) {
		t.Fatalf("SetCachedAPIKey overwrote revocation tombstone! err=%v", cErr)
	}

	// 2. 0ms dataplane active-key verification: even if Valkey is forcibly poisoned with stale active key ID,
	//    POST /v1/responses immediately rejects ak1 with 401 invalid_api_key!
	poisonJSON, _ := json.Marshal(valkey.CachedAPIKey{
		ID:        resolved1.ID,
		Name:      "poisoned-cache",
		Kind:      crypto.KeyKindAccount,
		AccountID: accID,
		KeyPrefix: resolved1.KeyPrefix,
		Status:    store.StatusActive,
	})
	_ = env.mr.DB(1).Set("cxhub:ak:"+crypto.HashToken(ak1), string(poisonJSON))
	stPoison, _, bodyPoison := env.doJSON(t, http.MethodPost, "/v1/responses", ak1, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "blocked in 0ms",
	})
	if stPoison != http.StatusUnauthorized || gjson.GetBytes(bodyPoison, "error.code").Str != "invalid_api_key" {
		t.Fatalf("dataplane with stale cached APIKeyID = %d %s, want 401 invalid_api_key", stPoison, bodyPoison)
	}

	// 3. 7-day absolute max session age enforced in valkey.GetSession even with fresh TTL.
	oldSessRaw := "s2h_11223344556677889900aabbccddeeff1122334455667788"
	oldSessBytes, _ := json.Marshal(valkey.SessionData{
		UserID:    1,
		Role:      store.RoleAdmin,
		CreatedAt: time.Now().UTC().Add(-(valkey.MaxSessionAge + time.Hour)),
	})
	_ = env.mr.DB(1).Set("cxhub:sess:"+crypto.HashToken(oldSessRaw), string(oldSessBytes))
	env.mr.DB(1).SetTTL("cxhub:sess:"+crypto.HashToken(oldSessRaw), 24*time.Hour)
	if _, sErr := env.vk.GetSession(ctx, oldSessRaw, time.Hour); !errors.Is(sErr, valkey.ErrNotFound) {
		t.Fatalf("GetSession >7d old err = %v, want ErrNotFound", sErr)
	}
	if env.mr.DB(1).Exists("cxhub:sess:" + crypto.HashToken(oldSessRaw)) {
		t.Fatal("expected >7d expired session key to be deleted from Valkey")
	}

	// 4. Live UserChecker role downgrade (admin -> viewer) & user deletion take effect immediately on existing s2h_ session!
	pwHash, _ := bcrypt.GenerateFromPassword([]byte("live-role-pw"), bcrypt.DefaultCost)
	staff := store.User{
		Username:     "live_staff",
		PasswordHash: string(pwHash),
		Role:         store.RoleAdmin,
		Status:       store.StatusActive,
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}
	if err := db.Create(&staff).Error; err != nil {
		t.Fatalf("create live_staff: %v", err)
	}
	stLogin, _, rawLogin := env.doJSON(t, http.MethodPost, "/api/v1/admin/login", "", nil, map[string]string{
		"username": "live_staff",
		"password": "live-role-pw",
	})
	if stLogin != http.StatusOK {
		t.Fatalf("live_staff login = %d %s", stLogin, rawLogin)
	}
	staffSess := gjson.GetBytes(rawLogin, "data.token").Str

	// Downgrade live_staff to viewer in DB -> write routes immediately return 403 while read routes return 200 (with masked keys)!
	_ = db.Model(&store.User{}).Where("id = ?", staff.ID).Updates(map[string]any{"role": store.RoleViewer}).Error
	stWrite, _, _ := env.doJSON(t, http.MethodPost, "/api/v1/api-keys", staffSess, nil, map[string]string{"name": "should-fail"})
	if stWrite != http.StatusForbidden {
		t.Fatalf("downgraded viewer POST /api-keys = %d, want 403", stWrite)
	}
	stRevealViewer, _, _ := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/reveal-key", accID), staffSess, nil, nil)
	if stRevealViewer != http.StatusForbidden {
		t.Fatalf("viewer POST /reveal-key = %d, want 403", stRevealViewer)
	}
	stRead, _, listBody := env.doJSON(t, http.MethodGet, "/api/v1/accounts", staffSess, nil, nil)
	if stRead != http.StatusOK || gjson.GetBytes(listBody, "data.items.0.account_api_key").Str != "" {
		t.Fatalf("viewer GET /accounts must mask account_api_key: %d %s", stRead, listBody)
	}

	// Admin POST /api/v1/accounts/:id/reveal-key returns active ak2!
	stRevealAdmin, _, revBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/reveal-key", accID), adminTok, nil, nil)
	if stRevealAdmin != http.StatusOK || gjson.GetBytes(revBody, "data.account_api_key").Str != ak2 {
		t.Fatalf("admin POST /reveal-key = %d %s, want %q", stRevealAdmin, revBody, ak2)
	}

	// Delete live_staff in DB -> next request with staffSess immediately returns 401 unauthorized!
	_ = db.Where("id = ?", staff.ID).Delete(&store.User{}).Error
	stDelUser, _, _ := env.doJSON(t, http.MethodGet, "/api/v1/accounts", staffSess, nil, nil)
	if stDelUser != http.StatusUnauthorized {
		t.Fatalf("deleted user session GET /accounts = %d, want 401", stDelUser)
	}

	// 5. POST /api/v1/admin/logout rejects cxh_ak_... with 403!
	stLogoutAK, _, _ := env.doJSON(t, http.MethodPost, "/api/v1/admin/logout", ak2, nil, nil)
	if stLogoutAK != http.StatusForbidden {
		t.Fatalf("cxh_ak_ on POST /admin/logout = %d, want 403", stLogoutAK)
	}
}

func TestSecurityHeadersCSPUsageContentTypeProxySSRFAndAdminDisableLock(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	// 1. Security headers + SPA CSP
	stRoot, hdrRoot, _ := env.doJSON(t, http.MethodGet, "/", "", nil, nil)
	if stRoot != http.StatusOK {
		t.Fatalf("GET / = %d", stRoot)
	}
	if hdrRoot.Get("X-Content-Type-Options") != "nosniff" ||
		hdrRoot.Get("X-Frame-Options") != "DENY" ||
		hdrRoot.Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(hdrRoot.Get("Content-Security-Policy"), "default-src 'self'") ||
		!strings.Contains(hdrRoot.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("missing security/CSP headers on GET /: %+v", hdrRoot)
	}

	_, hdrAPI, _ := env.doJSON(t, http.MethodGet, "/api/v1/overview", adminTok, nil, nil)
	if hdrAPI.Get("Cache-Control") != "no-store" || hdrAPI.Get("X-Frame-Options") != "DENY" ||
		hdrAPI.Get("X-Content-Type-Options") != "nosniff" || hdrAPI.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing no-store/security headers on /api/v1/overview: %+v", hdrAPI)
	}

	// 2. GET /api/v1/account/usage forces application/json; charset=utf-8 even if upstream sends text/html!
	htmlUsage := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"plan_type":"pro"}`))
	})
	env.upstream.usageOverride.Store(&htmlUsage)
	stUsage, hdrUsage, _ := env.doJSON(t, http.MethodGet, "/api/v1/account/usage", ak, nil, nil)
	env.upstream.usageOverride.Store(nil)
	if stUsage != http.StatusOK || hdrUsage.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("GET /account/usage Content-Type = %q (status=%d), want application/json; charset=utf-8", hdrUsage.Get("Content-Type"), stUsage)
	}

	// 3. Default AllowPrivateProxy=false rejects SSRF proxy targets across import, admin PATCH, self PATCH, oauth start, and device start!
	prodSrv, err := httpapi.NewServer(ctx, httpapi.Config{
		Store:             env.st,
		Valkey:            env.vk,
		Enforcer:          env.enf,
		Engine:            env.eng,
		AllowPrivateProxy: false,
		SkipSettingsSync:  true,
	})
	if err != nil {
		t.Fatalf("NewServer(AllowPrivateProxy=false): %v", err)
	}
	defer func() { _ = prodSrv.Shutdown(ctx) }()
	prodTS := httptest.NewServer(prodSrv.Handler())
	defer prodTS.Close()

	doProd := func(method, path, bearer string, body any) (int, []byte) {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, prodTS.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, dErr := http.DefaultClient.Do(req)
		if dErr != nil {
			t.Fatalf("%s %s: %v", method, path, dErr)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	ssrfProxies := []string{
		"http://127.0.0.1:8080",
		"http://[::1]:8080",
		"http://[::ffff:127.0.0.1]:8080",
		"http://localhost:8080",
		"http://internal.localhost:8080",
		"http://169.254.169.254:80",
		"http://100.100.100.200:80",
		"http://[fd00:ec2::254]:80",
		"http://10.0.0.5:3128",
		"http://172.16.5.4:3128",
		"http://192.168.1.1:1080",
		"http://100.64.1.2:8080",
		"http://0.0.0.0:8080",
		"socks5://valkey:6379",
		"http://postgres:5432",
	}
	jwtTok := makeSyntheticJWT("ssrf@example.com", "org-ssrf", "plus", "2027-06-01T00:00:00Z", "s1", env.upstream.now.Unix(), env.upstream.now.Add(time.Hour).Unix())
	for _, badProxy := range ssrfProxies {
		if st, _ := doProd(http.MethodPost, "/api/v1/accounts/import", adminTok, map[string]any{
			"access_token": jwtTok,
			"proxy_url":    badProxy,
		}); st != http.StatusBadRequest {
			t.Fatalf("import allowed SSRF proxy %q (status=%d)", badProxy, st)
		}
		if st, _ := doProd(http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, map[string]any{
			"proxy_url": badProxy,
		}); st != http.StatusBadRequest {
			t.Fatalf("admin PATCH allowed SSRF proxy %q (status=%d)", badProxy, st)
		}
	}
	for _, ep := range []struct {
		method string
		path   string
		tok    string
	}{
		{http.MethodPatch, "/api/v1/account/self", ak},
		{http.MethodPost, "/api/v1/oauth/codex/start", adminTok},
		{http.MethodPost, "/api/v1/oauth/device/start", adminTok},
	} {
		if st, _ := doProd(ep.method, ep.path, ep.tok, map[string]any{"proxy_url": "http://169.254.169.254:80"}); st != http.StatusBadRequest {
			t.Fatalf("%s %s allowed IMDS proxy (status=%d)", ep.method, ep.path, st)
		}
	}
	// Cloud IMDS 100.100.100.200 must even be blocked when AllowPrivateProxy=true!
	if err := crypto.ValidateProxyURLPolicy("http://100.100.100.200:80", true); err == nil {
		t.Fatal("expected 100.100.100.200 cloud IMDS to be blocked unconditionally")
	}

	// 4. Hub-admin disable lock: admin disable sets status_reason="admin:disabled", blocking self PATCH!
	stBan, _, rawBan := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"status": "disabled",
	})
	if stBan != http.StatusOK || gjson.GetBytes(rawBan, "data.status_reason").Str != "admin:disabled" {
		t.Fatalf("admin disable = %d %s, want status_reason=admin:disabled", stBan, rawBan)
	}
	stSelfBypass, _, rawSelfBypass := env.doJSON(t, http.MethodPatch, "/api/v1/account/self", ak, nil, map[string]any{
		"status": "active",
	})
	if stSelfBypass != http.StatusForbidden || gjson.GetBytes(rawSelfBypass, "error.code").Str != "account_disabled" {
		t.Fatalf("self PATCH after admin ban = %d %s, want 403 account_disabled", stSelfBypass, rawSelfBypass)
	}
}

func TestSecurityDataplaneGatewaySigHeaderScrubErrorNeutralizationMultipartAndDirectWSCap(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	_, admKey, err := env.st.CreateAdminAPIKey(ctx, "gw-sig-admin", "")
	if err != nil {
		t.Fatalf("CreateAdminAPIKey: %v", err)
	}

	// 1. Neutralized /v1/* error messages (must NEVER leak codex-hub, sup2api, cxh_ak_, or X-Codex-Hub-*)!
	checkNeutral := func(label string, body []byte) {
		t.Helper()
		lower := strings.ToLower(string(body))
		for _, forbidden := range []string{"codex-hub", "sup2api", "cxh_ak_", "x-codex-hub-"} {
			if strings.Contains(lower, forbidden) {
				t.Fatalf("%s leaked internal identifier %q in /v1/* error: %s", label, forbidden, body)
			}
		}
	}
	_, _, bStream := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{"model": "gpt-5.4-codex", "input": "x", "stream": false})
	checkNeutral("stream=false", bStream)
	_, _, bAdmNoHdr := env.doJSON(t, http.MethodPost, "/v1/responses", admKey, nil, map[string]any{"model": "gpt-5.4-codex", "input": "x"})
	checkNeutral("admin without account id", bAdmNoHdr)
	_, _, bBadID := env.doJSON(t, http.MethodPost, "/v1/responses", admKey, map[string]string{"X-Codex-Hub-Account-Id": "bad"}, map[string]any{"model": "gpt-5.4-codex", "input": "x"})
	checkNeutral("invalid account id", bBadID)

	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	_, badWSResp, badWSErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":       []string{"Bearer " + ak},
			"X-Codex-Hub-WS-Init": []string{"!!!not-base64!!!"},
		},
	})
	if badWSErr == nil || badWSResp == nil {
		t.Fatalf("expected invalid WS-Init 400 error, got err=%v resp=%v", badWSErr, badWSResp)
	}
	badWSBody, _ := io.ReadAll(badWSResp.Body)
	_ = badWSResp.Body.Close()
	checkNeutral("invalid WS-Init", badWSBody)

	// 2. X-Sub2api-* stripping + unsigned X-Codex-Hub-Is-Probe / probe-* smuggling rejection vs valid X-Codex-Hub-Gateway-Sig!
	stUnsigned, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, map[string]string{
		"X-Sub2api-Internal-Secret": "must-never-leak",
		"X-Codex-Hub-Endpoint":      "/v1/spoofed",
		"X-Codex-Hub-Is-Probe":      "1",
		"X-Codex-Hub-Session-FP":    "probe-attacker-123",
		"X-Codex-Hub-Api-Key-Id":    "999999",
	}, map[string]any{"model": "gpt-5.4-codex", "input": "unsigned probe attempt"})
	if stUnsigned != http.StatusOK {
		t.Fatalf("unsigned POST /v1/responses = %d, want 200", stUnsigned)
	}
	upReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !ok {
		t.Fatal("missing upstream /responses request")
	}
	if upReq.Headers.Get("X-Sub2api-Internal-Secret") != "" {
		t.Fatalf("X-Sub2api-* header leaked upstream: %+v", upReq.Headers)
	}
	// Wait briefly for async outcome persistence -> unsigned probe MUST be counted as a real request (TotalRequests == 1)!
	deadline := time.Now().Add(2 * time.Second)
	var afterUnsigned *store.AccountView
	for time.Now().Before(deadline) {
		afterUnsigned, _ = env.st.GetAccountViewByID(ctx, accID)
		if afterUnsigned != nil && afterUnsigned.TotalRequests == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if afterUnsigned == nil || afterUnsigned.TotalRequests != 1 {
		t.Fatalf("unsigned X-Codex-Hub-Is-Probe smuggled past accounting! TotalRequests = %v, want 1", afterUnsigned)
	}

	// Now sign with valid X-Codex-Hub-Gateway-Sig -> isProbe=true is honored, TotalRequests remains 1!
	validSig := httpapi.ComputeGatewaySig(admKey, ak, true)
	stSigned, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, map[string]string{
		"X-Codex-Hub-Is-Probe":   "1",
		httpapi.HeaderGatewaySig: validSig,
	}, map[string]any{"model": "gpt-5.4-codex", "input": "signed gateway probe"})
	if stSigned != http.StatusOK {
		t.Fatalf("signed probe POST /v1/responses = %d, want 200", stSigned)
	}
	time.Sleep(60 * time.Millisecond)
	afterSigned, _ := env.st.GetAccountViewByID(ctx, accID)
	if afterSigned == nil || afterSigned.TotalRequests != 1 {
		t.Fatalf("valid signed probe inflated TotalRequests to %d, want 1", afterSigned.TotalRequests)
	}

	// 3. Multipart /v1/images/edits with >5 files rejected BEFORE reading file contents!
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("prompt", "too many files")
	for i := 0; i < 6; i++ {
		fw, _ := mw.CreateFormFile("images[]", fmt.Sprintf("img_%d.png", i))
		_, _ = fw.Write([]byte("fake-png-bytes"))
	}
	_ = mw.Close()
	mpReq, _ := http.NewRequest(http.MethodPost, env.httpSrv.URL+"/v1/images/edits", &mpBuf)
	mpReq.Header.Set("Authorization", "Bearer "+ak)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	mpResp, err := http.DefaultClient.Do(mpReq)
	if err != nil {
		t.Fatalf("POST /v1/images/edits >5 files: %v", err)
	}
	mpBody, _ := io.ReadAll(mpResp.Body)
	_ = mpResp.Body.Close()
	if mpResp.StatusCode != http.StatusBadRequest || gjson.GetBytes(mpBody, "error.code").Str != "invalid_image_request" {
		t.Fatalf("multipart 6 images = %d %s, want 400 invalid_image_request", mpResp.StatusCode, mpBody)
	}

	// 4. Direct WS pre-101 connection cap (no double-registration!) + first-frame timeout!
	_, _, _ = env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
		"ws_max_connections":       1,
	})
	wsSrv, err := httpapi.NewServer(ctx, httpapi.Config{
		Store:               env.st,
		Valkey:              env.vk,
		Enforcer:            env.enf,
		Engine:              env.eng,
		WSFirstFrameTimeout: 150 * time.Millisecond,
		AllowPrivateProxy:   true,
		SkipSettingsSync:    true,
	})
	if err != nil {
		t.Fatalf("NewServer WS test: %v", err)
	}
	defer func() { _ = wsSrv.Shutdown(ctx) }()
	wsTS := httptest.NewServer(wsSrv.Handler())
	defer wsTS.Close()
	directWSURL := "ws" + strings.TrimPrefix(wsTS.URL, "http") + "/v1/responses"

	// Dial Direct WS #1 (idle, sending no first frame): concurrent Direct WS #2 MUST fail BEFORE 101 with HTTP 429!
	idleConn, _, err := websocket.Dial(ctx, directWSURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + ak}},
	})
	if err != nil {
		t.Fatalf("dial idleConn: %v", err)
	}
	defer idleConn.CloseNow()

	capConn, capResp, capErr := websocket.Dial(ctx, directWSURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + ak}},
	})
	if capErr == nil {
		_ = capConn.CloseNow()
		t.Fatal("expected 2nd direct WS connection to be rejected before 101 upgrade!")
	}
	if capResp == nil || capResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("2nd direct WS pre-101 status = %+v (err=%v), want 429", capResp, capErr)
	}
	_ = capResp.Body.Close()

	// Wait for idleConn to exceed WSFirstFrameTimeout (150ms) -> server closes idleConn and releases slot!
	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	defer readCancel()
	if _, _, rErr := idleConn.Read(readCtx); rErr == nil {
		t.Fatal("expected idle direct WS without first frame to be closed by first-frame timeout!")
	}

	// After timeout cleanup, a fresh Direct WS connection succeeds and sends Turn 1 (verifying bindUpstream doesn't double-register!).
	time.Sleep(40 * time.Millisecond)
	activeConn, _, err := websocket.Dial(ctx, directWSURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + ak}},
	})
	if err != nil {
		t.Fatalf("dial activeConn after idle timeout cleanup: %v", err)
	}
	defer activeConn.CloseNow()
	if err := activeConn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4-codex","input":"hello"}`)); err != nil {
		t.Fatalf("write Turn 1 on activeConn: %v", err)
	}
	for range 2 {
		if _, _, rErr := activeConn.Read(readCtx); rErr != nil {
			t.Fatalf("read Turn 1 on activeConn: %v", rErr)
		}
	}
}
