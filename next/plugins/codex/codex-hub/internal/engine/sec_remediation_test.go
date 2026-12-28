package engine

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

type testAESSealer struct {
	aead cipher.AEAD
}

func newTestAESSealer(t *testing.T) *testAESSealer {
	t.Helper()
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		t.Fatal(err)
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(blk)
	if err != nil {
		t.Fatal(err)
	}
	return &testAESSealer{aead: aead}
}

func (s *testAESSealer) Encrypt(plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return s.aead.Seal(nonce, nonce, plaintext, aad), nil
}

func (s *testAESSealer) Decrypt(ciphertext, aad []byte) ([]byte, error) {
	ns := s.aead.NonceSize()
	if len(ciphertext) < ns {
		return nil, errors.New("short ciphertext")
	}
	return s.aead.Open(nil, ciphertext[:ns], ciphertext[ns:], aad)
}

type inspectableOAuthStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newInspectableOAuthStore() *inspectableOAuthStore {
	return &inspectableOAuthStore{data: make(map[string][]byte)}
}

func (s *inspectableOAuthStore) SaveOAuthSession(_ context.Context, kind, sessionID string, payload []byte, _ time.Duration) error {
	s.mu.Lock()
	s.data[kind+":"+sessionID] = bytes.Clone(payload)
	s.mu.Unlock()
	return nil
}

func (s *inspectableOAuthStore) LoadOAuthSession(_ context.Context, kind, sessionID string) ([]byte, bool, error) {
	s.mu.Lock()
	raw, ok := s.data[kind+":"+sessionID]
	s.mu.Unlock()
	return bytes.Clone(raw), ok, nil
}

func (s *inspectableOAuthStore) DeleteOAuthSession(_ context.Context, kind, sessionID string) error {
	s.mu.Lock()
	delete(s.data, kind+":"+sessionID)
	s.mu.Unlock()
	return nil
}

func (s *inspectableOAuthStore) rawEntry(kind, sessionID string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.data[kind+":"+sessionID]
	return bytes.Clone(raw), ok
}

type testInspectableLocker struct {
	mu    sync.Mutex
	held  map[string]bool
	names []string
}

func newTestInspectableLocker() *testInspectableLocker {
	return &testInspectableLocker{held: make(map[string]bool)}
}

func (l *testInspectableLocker) TryLock(_ context.Context, name string, _ time.Duration) (func(context.Context), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names = append(l.names, name)
	if l.held[name] {
		return nil, false, nil
	}
	l.held[name] = true
	return func(context.Context) {
		l.mu.Lock()
		delete(l.held, name)
		l.mu.Unlock()
	}, true, nil
}

func (l *testInspectableLocker) AcquireLock(_ context.Context, name, _ string, _ time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held[name] {
		return false, nil
	}
	l.held[name] = true
	return true, nil
}

func (l *testInspectableLocker) RenewLock(_ context.Context, name, _ string, _ time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held[name], nil
}

func (l *testInspectableLocker) ReleaseLock(_ context.Context, name, _ string) error {
	l.mu.Lock()
	delete(l.held, name)
	l.mu.Unlock()
	return nil
}

func TestRedactTextAndLocalHostTransportErrorScrubAllPatterns(t *testing.T) {
	t.Parallel()

	raw := "adm=cxh_adm_1234567890abcdef ak=cxh_ak_abcdef12345678 sess=s2h_9876543210fedcba " +
		"jwt=eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c " +
		"rt=rt_0123456789.abcdef_xyz " +
		"enc1=http%3A%2F%2Falice%3Ap4ssw0rd%4010.0.0.1%3A8080 " +
		"enc2=postgres%3A%2F%2Fdbuser:dbpass%40pg.internal:5432 " +
		"kv=password=MyS3cr3t!Pass&ok=1"

	got := RedactText(raw)
	for _, wantMarker := range []string{
		"[redacted-key]",
		"[redacted-jwt]",
		"[redacted-rt]",
		"[redacted]@",
		"password=[redacted]",
	} {
		if !strings.Contains(got, wantMarker) {
			t.Fatalf("expected marker %q in redacted output %q", wantMarker, got)
		}
	}
	for _, leaked := range []string{
		"cxh_adm_1234567890abcdef",
		"cxh_ak_abcdef12345678",
		"s2h_9876543210fedcba",
		"eyJhbGciOiJSUzI1NiJ9",
		"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
		"rt_0123456789.abcdef_xyz",
		"alice",
		"p4ssw0rd",
		"dbuser",
		"dbpass",
		"MyS3cr3t!Pass",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("RedactText leaked %q in %q", leaked, got)
		}
	}

	// Verify localHostClient.SendAccountRequest redacts proxyURL, authHeader, and tokens on TransportError.
	mem := NewMemoryAccountBackend()
	mem.Put(AccountRuntimeInfo{
		ID:       7,
		AuthType: TypeOAuth,
		ProxyURL: "http://proxy_secret_user:proxy_secret_pass@127.0.0.1:1",
	})
	br, err := bridge.Start(context.Background(), bridge.Config{
		ForceDirect:       true,
		AllowPrivate:      true,
		AllowPrivateProxy: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer br.Close()

	lh, err := NewLocalHost(LocalHostConfig{
		Bridge:   br,
		Accounts: mem,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lh.Close()

	client := &localHostClient{host: lh}
	bearerJWT := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJhY2N0LTcifQ.signature_secret_value"
	resp, err := client.SendAccountRequest(context.Background(), &pluginv1.SendAccountRequestRequest{
		AccountId: 7,
		Method:    http.MethodGet,
		Url:       "http://127.0.0.1:1/fail?tok=" + bearerJWT,
		Headers: map[string]string{
			"Authorization": "Bearer " + bearerJWT,
		},
	})
	if err != nil {
		t.Fatalf("SendAccountRequest returned unexpected gRPC error: %v", err)
	}
	if resp.GetTransportError() == "" {
		t.Fatal("expected non-empty TransportError")
	}
	for _, secret := range []string{"proxy_secret_user", "proxy_secret_pass", bearerJWT, "signature_secret_value"} {
		if strings.Contains(resp.GetTransportError(), secret) {
			t.Fatalf("TransportError leaked %q: %q", secret, resp.GetTransportError())
		}
	}
}

func TestReadBoundedBodyAndStrictImagesEditPath(t *testing.T) {
	t.Parallel()

	okData, err := readBoundedBody(bytes.NewReader([]byte("hello")), 5)
	if err != nil || string(okData) != "hello" {
		t.Fatalf("readBoundedBody exact cap failed: data=%q err=%v", okData, err)
	}
	if _, err := readBoundedBody(bytes.NewReader([]byte("hello!")), 5); err == nil {
		t.Fatal("expected readBoundedBody to reject payload exceeding cap")
	}

	// [S3-F1] When endpointPath != "", untrusted metaEndpoint must never override it.
	if isImagesEditPath("/v1/images/generations", "/v1/images/edits") {
		t.Fatal("isImagesEditPath must not fall back to untrusted meta.Endpoint when endpointPath is non-empty")
	}
	if !isImagesEditPath("/v1/images/edits", "/v1/images/generations") {
		t.Fatal("expected /v1/images/edits endpointPath to return true")
	}
	if !isImagesEditPath("", "/v1/images/edits") {
		t.Fatal("expected empty endpointPath to use metaEndpoint")
	}
}

func TestOAuthSessionSealerAndSingleUsePKCEExchange(t *testing.T) {
	t.Parallel()

	var tokenStatus atomic.Int32
	tokenStatus.Store(http.StatusOK)

	makeFakeJWT := func(payload string) string {
		hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
		pl := base64.RawURLEncoding.EncodeToString([]byte(payload))
		return hdr + "." + pl + ".sig12345678"
	}
	fakeAT := makeFakeJWT(`{"email":"sec2@example.com","exp":1900000000,"https://api.openai.com/auth":{"chatgpt_account_id":"org_1","chatgpt_plan_type":"pro"}}`)

	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			st := int(tokenStatus.Load())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			if st == http.StatusOK {
				_, _ = w.Write([]byte(`{"access_token":"` + fakeAT + `","refresh_token":"rt_fresh_token_12345","id_token":"` + fakeAT + `","expires_in":3600}`))
			} else {
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"code expired"}`))
			}
		case "/api/accounts/deviceauth/usercode":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"device_auth_id":"dev_123","user_code":"ABCD-EFGH","interval":5}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer authSrv.Close()

	store := newInspectableOAuthStore()
	sealer := newTestAESSealer(t)
	locker := newTestInspectableLocker()

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: authSrv.URL, ChatGPT: authSrv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true, AllowPrivateProxy: true},
		OAuthSessions:        store,
		SessionSealer:        sealer,
		Locker:               locker,
		DisableProactiveLoop: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	extractState := func(authorizeURL string) string {
		u, uErr := url.Parse(authorizeURL)
		if uErr != nil {
			t.Fatal(uErr)
		}
		return u.Query().Get("state")
	}

	// 1. Sealed Valkey payload hides ProxyURL userinfo, AccountAPIKey, and PKCE verifier.
	start1, err := eng.StartCodexOAuth(context.Background(), OAuthStartInput{
		ProxyURL:      "http://priv_proxy_u:priv_proxy_p@127.0.0.1:9999",
		AccountAPIKey: "cxh_ak_top_secret_account_key_999",
	})
	if err != nil {
		t.Fatalf("StartCodexOAuth: %v", err)
	}
	rawStored, ok := store.rawEntry("codex_session", start1.SessionID)
	if !ok {
		t.Fatal("expected sealed codex_session entry in store")
	}
	if !strings.HasPrefix(string(rawStored), "enc:v1:") {
		t.Fatalf("expected enc:v1: prefix, got %q", rawStored)
	}
	for _, secret := range []string{"priv_proxy_u", "priv_proxy_p", "cxh_ak_top_secret_account_key_999", "code_verifier", "state"} {
		if strings.Contains(string(rawStored), secret) {
			t.Fatalf("Valkey OAuth session leaked plaintext %q in %q", secret, rawStored)
		}
	}

	// Device OAuth session is also sealed.
	devStart, err := eng.StartDeviceOAuth(context.Background(), OAuthStartInput{
		AccountAPIKey: "cxh_ak_device_secret_key_888",
	})
	if err != nil {
		t.Fatalf("StartDeviceOAuth: %v", err)
	}
	rawDev, ok := store.rawEntry("device_session", devStart.SessionID)
	if !ok || !strings.HasPrefix(string(rawDev), "enc:v1:") || strings.Contains(string(rawDev), "cxh_ak_device_secret_key_888") {
		t.Fatalf("expected sealed device_session without plaintext key, got %q", rawDev)
	}

	// Cross-session AAD swap must fail decryption!
	startSwap, err := eng.StartCodexOAuth(context.Background(), OAuthStartInput{})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.SaveOAuthSession(context.Background(), "codex_session", startSwap.SessionID, rawStored, time.Minute)
	if _, swapErr := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   startSwap.SessionID,
		CallbackURL: "http://localhost:1455/auth/callback?code=code_ok&state=" + extractState(start1.AuthorizeURL),
	}); swapErr == nil {
		t.Fatal("expected AAD mismatch across swapped session IDs to fail decryption")
	}

	// 2. Concurrent lock held on "oauth:codex:" + sessionID rejects racing exchange with 409.
	unlockHeld, acquired, _ := locker.TryLock(context.Background(), "oauth:codex:"+start1.SessionID, 30*time.Second)
	if !acquired {
		t.Fatal("expected test lock acquisition to succeed")
	}
	_, busyErr := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   start1.SessionID,
		CallbackURL: "http://localhost:1455/auth/callback?code=code_ok&state=" + extractState(start1.AuthorizeURL),
	})
	var flowErr *OAuthFlowError
	if !errors.As(busyErr, &flowErr) || flowErr.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when per-session lock is held, got %v", busyErr)
	}
	unlockHeld(context.Background())

	// 3. state_mismatch burns the session immediately so it cannot be replayed.
	_, mismatchErr := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   start1.SessionID,
		CallbackURL: "http://localhost:1455/auth/callback?code=code_ok&state=wrong_state_value",
	})
	if !errors.As(mismatchErr, &flowErr) || flowErr.Code != "state_mismatch" {
		t.Fatalf("expected state_mismatch error, got %v", mismatchErr)
	}
	_, replayAfterMismatch := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   start1.SessionID,
		CallbackURL: "http://localhost:1455/auth/callback?code=code_ok&state=" + extractState(start1.AuthorizeURL),
	})
	if !errors.As(replayAfterMismatch, &flowErr) || flowErr.Code != "session_expired" {
		t.Fatalf("expected session_expired after state_mismatch burned session, got %v", replayAfterMismatch)
	}

	// 4. Failed upstream code redemption also burns the session before redeemOAuthAuthorizationCode.
	start2, err := eng.StartCodexOAuth(context.Background(), OAuthStartInput{})
	if err != nil {
		t.Fatal(err)
	}
	tokenStatus.Store(http.StatusBadRequest)
	if _, failErr := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   start2.SessionID,
		CallbackURL: "http://localhost:1455/auth/callback?code=code_bad&state=" + extractState(start2.AuthorizeURL),
	}); failErr == nil {
		t.Fatal("expected upstream 400 token exchange to fail")
	}
	tokenStatus.Store(http.StatusOK)
	_, replayAfterFail := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   start2.SessionID,
		CallbackURL: "http://localhost:1455/auth/callback?code=code_bad&state=" + extractState(start2.AuthorizeURL),
	})
	if !errors.As(replayAfterFail, &flowErr) || flowErr.Code != "session_expired" {
		t.Fatalf("expected session_expired after failed exchange burned session, got %v", replayAfterFail)
	}

	// 5. Valid exchange succeeds once (preserving sealed AccountAPIKey) and rejects replay.
	start3, err := eng.StartCodexOAuth(context.Background(), OAuthStartInput{
		AccountAPIKey: "cxh_ak_preserved_sealed_key_777",
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   start3.SessionID,
		CallbackURL: "http://localhost:1455/auth/callback?code=code_good&state=" + extractState(start3.AuthorizeURL),
	})
	if err != nil {
		t.Fatalf("valid ExchangeCodexOAuth failed: %v", err)
	}
	if payload.AccountAPIKey != "cxh_ak_preserved_sealed_key_777" || payload.Email != "sec2@example.com" {
		t.Fatalf("unexpected exchanged payload: %+v", payload)
	}
	_, replayAfterSuccess := eng.ExchangeCodexOAuth(context.Background(), CodexOAuthExchangeInput{
		SessionID:   start3.SessionID,
		CallbackURL: "http://localhost:1455/auth/callback?code=code_good&state=" + extractState(start3.AuthorizeURL),
	})
	if !errors.As(replayAfterSuccess, &flowErr) || flowErr.Code != "session_expired" {
		t.Fatalf("expected session_expired on PKCE replay, got %v", replayAfterSuccess)
	}
}
