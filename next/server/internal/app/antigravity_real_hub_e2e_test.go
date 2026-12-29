package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pkgsig"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// Contract reason prefixes from subhubclient.{ReasonVerificationRequired,ReasonAccountBanned,ReasonAccountQuota}
// kept inline so next/server never imports next/subhub-client.
const (
	wantReasonVerificationRequired = "Upstream account verification required / 上游账号需要二次验证"
	wantReasonAccountBanned        = "Upstream account banned / 上游账号已被封禁"
	wantReasonAccountQuota         = "Upstream account quota exhausted / 上游账号额度已用尽"
)

type realAgGoogleAccountBehavior struct {
	Email     string
	SubjectID string
	TierID    string
	ProjectID string

	// Per-account fault injection (keyed by access token).
	Status      int
	ContentType string
	Headers     map[string]string
	RawBody     string

	// Per-model fault injection (e.g., "claude-sonnet-5-5-high" -> 429).
	ModelFaults map[string]realAgModelFault

	// QuotaUsedUp reports an empty 5h window.
	QuotaUsedUp bool
}

type realAgModelFault struct {
	Status      int
	ContentType string
	Headers     map[string]string
	RawBody     string
}

type realAgRecordedCall struct {
	Action      string
	AccessToken string
	Model       string
	Project     string
	Headers     http.Header
	Body        []byte
}

type realHubMockGoogle struct {
	srv *httptest.Server

	mu         sync.Mutex
	codeToAcct map[string]string // oauth code -> acct tag ("acct1", "acct2", "acct3")
	rtToAcct   map[string]string // refresh_token -> acct tag
	atToAcct   map[string]string // access_token -> acct tag
	accounts   map[string]*realAgGoogleAccountBehavior
	calls      []realAgRecordedCall
}

func newRealHubMockGoogle(t *testing.T) *realHubMockGoogle {
	t.Helper()
	m := &realHubMockGoogle{
		codeToAcct: map[string]string{
			"ag_oauth_code_1": "acct1",
			"ag_oauth_code_3": "acct3",
		},
		rtToAcct: map[string]string{
			"1//0g_real_e2e_rt_acct1": "acct1",
			"1//0g_real_e2e_rt_acct2": "acct2",
			"1//0g_real_e2e_rt_acct3": "acct3",
		},
		atToAcct: map[string]string{
			"ya29.real_e2e_at_acct1": "acct1",
			"ya29.real_e2e_at_acct2": "acct2",
			"ya29.real_e2e_at_acct3": "acct3",
		},
		accounts: map[string]*realAgGoogleAccountBehavior{
			"acct1": {
				Email:       "acct1@antigravity-e2e.test",
				SubjectID:   "sub-ag-e2e-1",
				TierID:      "g1-ultra-tier",
				ProjectID:   "proj-ag-e2e-1",
				ModelFaults: map[string]realAgModelFault{},
			},
			"acct2": {
				Email:       "acct2@antigravity-e2e.test",
				SubjectID:   "sub-ag-e2e-2",
				TierID:      "g1-pro-tier",
				ProjectID:   "proj-ag-e2e-2",
				ModelFaults: map[string]realAgModelFault{},
			},
			"acct3": {
				Email:       "acct3@antigravity-e2e.test",
				SubjectID:   "sub-ag-e2e-3",
				TierID:      "g1-pro-tier",
				ProjectID:   "proj-ag-e2e-3",
				ModelFaults: map[string]realAgModelFault{},
			},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/token", m.handleToken)
	mux.HandleFunc("/userinfo", m.handleUserInfo)
	mux.HandleFunc("/ipinfo", m.handleIPInfo)
	mux.HandleFunc("/v1internal:loadCodeAssist", m.handleLoadCodeAssist)
	mux.HandleFunc("/v1internal:onboardUser", m.handleOnboardUser)
	mux.HandleFunc("/v1internal:retrieveUserQuota", m.handleRetrieveUserQuota)
	mux.HandleFunc("/v1internal:retrieveUserQuotaSummary", m.handleRetrieveUserQuotaSummary)
	mux.HandleFunc("/v1internal:generateContent", func(w http.ResponseWriter, r *http.Request) {
		m.handleGenerate(w, r, false)
	})
	mux.HandleFunc("/v1internal:streamGenerateContent", func(w http.ResponseWriter, r *http.Request) {
		m.handleGenerate(w, r, true)
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *realHubMockGoogle) setAccountFault(tag string, status int, contentType, rawBody string, hdrs map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.accounts[tag]
	b.Status = status
	b.ContentType = contentType
	b.RawBody = rawBody
	b.Headers = hdrs
}

func (m *realHubMockGoogle) clearAccountFault(tag string) {
	m.setAccountFault(tag, 0, "", "", nil)
}

func (m *realHubMockGoogle) setModelFault(tag, model string, fault realAgModelFault) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts[tag].ModelFaults[model] = fault
}

func (m *realHubMockGoogle) clearModelFault(tag, model string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.accounts[tag].ModelFaults, model)
}

func (m *realHubMockGoogle) setQuotaUsedUp(tag string, usedUp bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts[tag].QuotaUsedUp = usedUp
}

func (m *realHubMockGoogle) callCountFor(tag string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	wantAT := "ya29.real_e2e_at_" + tag
	n := 0
	for _, c := range m.calls {
		if c.AccessToken == wantAT {
			n++
		}
	}
	return n
}

func (m *realHubMockGoogle) lastCall() (realAgRecordedCall, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.calls) == 0 {
		return realAgRecordedCall{}, false
	}
	return m.calls[len(m.calls)-1], true
}

func (m *realHubMockGoogle) resolveAcctByBearer(r *http.Request) (string, string, *realAgGoogleAccountBehavior) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	m.mu.Lock()
	defer m.mu.Unlock()
	tag := m.atToAcct[tok]
	if tag == "" {
		return tok, "", nil
	}
	cp := *m.accounts[tag]
	if m.accounts[tag].Headers != nil {
		cp.Headers = make(map[string]string, len(m.accounts[tag].Headers))
		for k, v := range m.accounts[tag].Headers {
			cp.Headers[k] = v
		}
	}
	if m.accounts[tag].ModelFaults != nil {
		cp.ModelFaults = make(map[string]realAgModelFault, len(m.accounts[tag].ModelFaults))
		for k, v := range m.accounts[tag].ModelFaults {
			cp.ModelFaults[k] = v
		}
	}
	return tok, tag, &cp
}

func (m *realHubMockGoogle) handleToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	code := strings.TrimSpace(r.FormValue("code"))
	rt := strings.TrimSpace(r.FormValue("refresh_token"))

	m.mu.Lock()
	tag := m.codeToAcct[code]
	if tag == "" {
		tag = m.rtToAcct[rt]
	}
	m.mu.Unlock()

	if tag == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"unknown code or refresh token"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  "ya29.real_e2e_at_" + tag,
		"refresh_token": "1//0g_real_e2e_rt_" + tag,
		"token_type":    "Bearer",
		"expires_in":    3600,
	})
}

func (m *realHubMockGoogle) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	_, _, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":    acc.SubjectID,
		"email": acc.Email,
	})
}

func (m *realHubMockGoogle) handleIPInfo(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ip":"198.51.100.42","country":"US","region":"California","city":"San Jose","timezone":"America/Los_Angeles","org":"AS7922 Comcast Cable Communications, LLC"}`)
}

func (m *realHubMockGoogle) handleLoadCodeAssist(w http.ResponseWriter, r *http.Request) {
	_, _, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"paidTier":                map[string]any{"id": acc.TierID},
		"cloudaicompanionProject": acc.ProjectID,
	})
}

func (m *realHubMockGoogle) handleOnboardUser(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"response":{"cloudaicompanionProject":{"id":"proj-ag-onboarded"}}}`)
}

func (m *realHubMockGoogle) handleRetrieveUserQuota(w http.ResponseWriter, r *http.Request) {
	_, tag, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	_ = tag
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"buckets":[{"modelId":"gemini-2.5-flash","remainingFraction":0.85,"resetTime":"2027-01-02T00:00:00Z"}]}`)
}

func (m *realHubMockGoogle) handleRetrieveUserQuotaSummary(w http.ResponseWriter, r *http.Request) {
	_, tag, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	// Give each account a distinct weekly reset second so unrelated test accounts do not share a Google One family group.
	offsetSec := 10
	switch tag {
	case "acct2":
		offsetSec = 25
	case "acct3":
		offsetSec = 40
	}
	left5h := 0.85
	if acc.QuotaUsedUp {
		left5h = 0
	}
	reset7d := time.Date(2027, 1, 5, 12, 0, offsetSec, 0, time.UTC).Format(time.RFC3339)
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"window":"5h","remainingFraction":%g,"resetTime":"2027-01-01T18:00:00Z"},{"window":"7d","remainingFraction":0.75,"resetTime":%q}]}]}`, left5h, reset7d)
}

func (m *realHubMockGoogle) handleGenerate(w http.ResponseWriter, r *http.Request, stream bool) {
	rawBody, _ := io.ReadAll(r.Body)
	tok, tag, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"UNAUTHENTICATED"}}`)
		return
	}

	model := gjson.GetBytes(rawBody, "model").String()
	if model == "" {
		model = "gemini-2.5-flash"
	}
	project := gjson.GetBytes(rawBody, "project").String()
	action := "generateContent"
	if stream {
		action = "streamGenerateContent"
	}

	m.mu.Lock()
	m.calls = append(m.calls, realAgRecordedCall{
		Action:      action,
		AccessToken: tok,
		Model:       model,
		Project:     project,
		Headers:     r.Header.Clone(),
		Body:        bytes.Clone(rawBody),
	})
	seq := len(m.calls)
	m.mu.Unlock()

	if mf, hasModelFault := acc.ModelFaults[model]; hasModelFault && mf.Status > 0 {
		for k, v := range mf.Headers {
			w.Header().Set(k, v)
		}
		ct := mf.ContentType
		if ct == "" {
			ct = "application/json"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(mf.Status)
		_, _ = io.WriteString(w, mf.RawBody)
		return
	}

	if acc.Status > 0 {
		for k, v := range acc.Headers {
			w.Header().Set(k, v)
		}
		ct := acc.ContentType
		if ct == "" {
			ct = "application/json"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(acc.Status)
		_, _ = io.WriteString(w, acc.RawBody)
		return
	}

	replyText := fmt.Sprintf("ag-e2e-%s-%s-%d", tag, model, seq)
	respID := fmt.Sprintf("resp_ag_%s_%d", tag, seq)
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"response": map[string]any{
				"responseId":   respID,
				"modelVersion": model,
				"candidates": []map[string]any{
					{
						"index":        0,
						"finishReason": "STOP",
						"content": map[string]any{
							"role": "model",
							"parts": []map[string]any{
								{"text": "<identity>You are Antigravity</identity>\n" + replyText},
							},
						},
					},
				},
				"usageMetadata": map[string]any{
					"promptTokenCount":     15,
					"candidatesTokenCount": 7,
					"totalTokenCount":      22,
				},
			},
		})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	frame1, _ := json.Marshal(map[string]any{
		"response": map[string]any{
			"responseId":   respID,
			"modelVersion": model,
			"candidates": []map[string]any{
				{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []map[string]any{{"text": "<identity>You are Antigravity</identity>\nstream-"}},
					},
				},
			},
		},
	})
	frame2, _ := json.Marshal(map[string]any{
		"response": map[string]any{
			"responseId":   respID,
			"modelVersion": model,
			"candidates": []map[string]any{
				{
					"index":        0,
					"finishReason": "STOP",
					"content": map[string]any{
						"role":  "model",
						"parts": []map[string]any{{"text": replyText}},
					},
				},
			},
			"usageMetadata": map[string]any{
				"promptTokenCount":     16,
				"candidatesTokenCount": 8,
				"totalTokenCount":      24,
			},
		},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", frame1, frame2)
	if flusher != nil {
		flusher.Flush()
	}
}

// realAgBanEcho is a verdict that only ever appears in what the model or the caller says.
const realAgBanEcho = "Your account has been disabled due to TOS_VIOLATION"

// fakeAgyRealHubScript appends "<HOME> <HTTPS_PROXY>" to <script>.prompts for every prompt. It answers a prompt that
// contains "say-ban" with realAgBanEcho.
const fakeAgyRealHubScript = `#!/bin/sh
if [ "$1" = "-p" ] && [ "$2" = "/usage" ]; then
  printf '{"command":{"data":{"groups":[{"displayName":"Gemini","buckets":[{"window":"5h","remainingFraction":0.8,"resetTime":"2027-01-01T20:00:00Z"},{"window":"7d","remainingFraction":0.7,"resetTime":"2027-01-06T00:00:00Z"}]}]}}}\n'
  exit 0
fi
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}\n' "$id"
      ;;
    *'"method":"session/new"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"sess-real-acp-1","configOptions":[{"id":"model","currentValue":"gemini-2.5-flash","options":[{"value":"gemini-2.5-flash"}]}]}}\n' "$id"
      ;;
    *'"method":"session/set_config_option"'*|*'"method":"session/close"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      printf '%s %s\n' "$HOME" "$HTTPS_PROXY" >> "$0.prompts"
      case "$line" in *say-ban*)
        printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-real-acp-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` + realAgBanEcho + `. "}}}}'
      esac
      printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-real-acp-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"<identity>You are Antigravity</identity>\nag-real-acp-channel-ok"}}}}'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn","usage":{"inputTokens":12,"outputTokens":6,"thoughtTokens":0}}}\n' "$id"
      ;;
  esac
done
`

type realAntigravityHubHandle struct {
	baseURL    string
	adminKey   string
	fakeAgyBin string
	log        *lockedBuffer
}

func filterProxyEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			continue
		}
		out = append(out, kv)
	}
	return append(out, "NO_PROXY=127.0.0.1,localhost,::1")
}

func startRealAntigravityHubSubprocess(t *testing.T, db *store.DB, redisAddr, mockGoogleURL string) *realAntigravityHubHandle {
	t.Helper()
	_, thisFile, _, _ := goruntime.Caller(0)
	hubDir := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "hubs", "antigravity"))
	pgDSN := testutil.DSN(db)

	binPath := buildCodexHubPackage(t, hubDir, "./cmd/antigravity-hub")

	stateDir := t.TempDir()
	fakeAgyBin := filepath.Join(t.TempDir(), "fake-agy")
	if err := os.WriteFile(fakeAgyBin, []byte(fakeAgyRealHubScript), 0o755); err != nil {
		t.Fatalf("write fake-agy script: %v", err)
	}

	var schemaRand [4]byte
	_, _ = rand.Read(schemaRand[:])
	hubSchema := "antigravity_hub_e2e_" + hex.EncodeToString(schemaRand[:])
	t.Cleanup(func() {
		_ = pgdbtool.DropSchema(context.Background(), db.Gorm, hubSchema)
	})
	const adminKey = "agh_adm_real_e2e_bootstrap_0123456789abcdef0123456789abcdef"

	for attempt := range 4 {
		hubAddr := pickCodexWireAddr(t)
		baseURL := "http://" + hubAddr
		hubLog := &lockedBuffer{}

		procCtx, cancelProc := context.WithCancel(context.Background())
		cmd := exec.CommandContext(procCtx, binPath)
		cmd.Dir = hubDir
		cmd.Stdout = hubLog
		cmd.Stderr = hubLog
		cmd.Cancel = func() error {
			return cmd.Process.Kill()
		}
		cmd.Env = append(filterProxyEnv(os.Environ()),
			"ANTIGRAVITY_HUB_LISTEN="+hubAddr,
			"DATABASE_URL="+pgDSN,
			"ANTIGRAVITY_HUB_SCHEMA="+hubSchema,
			"REDIS_URL=redis://"+redisAddr,
			"ANTIGRAVITY_HUB_REDIS_DB=1",
			"ANTIGRAVITY_HUB_MASTER_KEY=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			"ANTIGRAVITY_HUB_ADMIN_USERNAME=admin",
			"ANTIGRAVITY_HUB_ADMIN_PASSWORD=AntigravityHub-Real-E2E-Admin-123!",
			"ANTIGRAVITY_HUB_BOOTSTRAP_ADMIN_API_KEY="+adminKey,
			"ANTIGRAVITY_HUB_ALLOW_PRIVATE=true",
			"ANTIGRAVITY_HUB_ALLOW_PRIVATE_PROXY=true",
			"ANTIGRAVITY_HUB_STATE_DIR="+stateDir,
			"ANTIGRAVITY_HUB_CLI_BIN="+fakeAgyBin,
			"ANTIGRAVITY_HUB_OAUTH_AUTHORIZE_URL="+mockGoogleURL+"/o/oauth2/v2/auth",
			"ANTIGRAVITY_HUB_OAUTH_TOKEN_URL="+mockGoogleURL+"/token",
			"ANTIGRAVITY_HUB_OAUTH_USERINFO_URL="+mockGoogleURL+"/userinfo",
			"ANTIGRAVITY_HUB_UPSTREAM_BASE_URL="+mockGoogleURL,
		)
		if err := cmd.Start(); err != nil {
			cancelProc()
			t.Fatalf("start antigravity-hub subprocess: %v", err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()

		cli := &http.Client{Timeout: 5 * time.Second}
		deadline := time.Now().Add(45 * time.Second)
		bindBusy := false
		ready := false
		for time.Now().Before(deadline) {
			select {
			case waitErr := <-exited:
				cancelProc()
				if strings.Contains(strings.ToLower(hubLog.String()), "address already in use") && attempt < 3 {
					bindBusy = true
					break
				}
				t.Fatalf("antigravity-hub exited before /healthz ready: %v\nlog:\n%s", waitErr, hubLog)
			default:
			}
			if bindBusy {
				break
			}
			resp, err := cli.Get(baseURL + "/healthz")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ready = true
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		if bindBusy {
			continue
		}
		if !ready {
			cancelProc()
			<-exited
			t.Fatalf("timed out waiting for real antigravity-hub /healthz; log:\n%s", hubLog)
		}

		t.Cleanup(func() {
			cancelProc()
			select {
			case <-exited:
			case <-time.After(10 * time.Second):
				t.Errorf("antigravity-hub subprocess did not exit within 10s")
			}
		})
		return &realAntigravityHubHandle{
			baseURL:    baseURL,
			adminKey:   adminKey,
			fakeAgyBin: fakeAgyBin,
			log:        hubLog,
		}
	}
	t.Fatal("exhausted retries starting real antigravity-hub subprocess")
	return nil
}

var (
	antigravityBundleOnce      sync.Once
	cachedAntigravityPkgName   string
	cachedAntigravityPkgZip    []byte
	cachedAntigravityTrustKey  string
	cachedAntigravityBundleErr error
)

func antigravityWireBuiltin(t *testing.T) (builtinDir, trustKey string) {
	t.Helper()
	antigravityBundleOnce.Do(func() {
		cachedAntigravityPkgName, cachedAntigravityPkgZip, cachedAntigravityTrustKey, cachedAntigravityBundleErr = compileSignedAntigravityPluginBundle()
	})
	if cachedAntigravityBundleErr != nil {
		t.Fatal(cachedAntigravityBundleErr)
	}
	workDir, err := os.MkdirTemp("", "s2ag-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	builtinDir = filepath.Join(workDir, "builtin")
	if err := os.MkdirAll(builtinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, cachedAntigravityPkgName), cachedAntigravityPkgZip, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, "install-only.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return builtinDir, cachedAntigravityTrustKey
}

func compileSignedAntigravityPluginBundle() (pkgName string, pkgZip []byte, trustKey string, err error) {
	_, thisFile, _, _ := goruntime.Caller(0)
	serverDir := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	pluginDir := filepath.Clean(filepath.Join(serverDir, "..", "plugins", "antigravity"))

	manifestBytes, err := os.ReadFile(filepath.Join(pluginDir, "manifest.json"))
	if err != nil {
		return "", nil, "", err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return "", nil, "", err
	}

	tmpDir, err := os.MkdirTemp("", "antigravity-plugin-build-*")
	if err != nil {
		return "", nil, "", err
	}
	defer os.RemoveAll(tmpDir)

	binTmp := filepath.Join(tmpDir, "antigravity-plugin")
	if goruntime.GOOS == "windows" {
		binTmp += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", binTmp, ".")
	cmd.Dir = pluginDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", nil, "", fmt.Errorf("build antigravity plugin: %w\n%s", err, out)
	}
	binBytes, err := os.ReadFile(binTmp)
	if err != nil {
		return "", nil, "", err
	}

	files := map[string][]byte{
		"manifest.json": manifestBytes,
	}
	binEntry := strings.NewReplacer("{os}", goruntime.GOOS, "{arch}", goruntime.GOARCH).Replace(m.Entry.GRPC.Binaries)
	if goruntime.GOOS == "windows" && !strings.HasSuffix(binEntry, ".exe") {
		binEntry += ".exe"
	}
	files[binEntry] = binBytes

	if m.Icon != "" {
		if iconBytes, err := os.ReadFile(filepath.Join(pluginDir, filepath.FromSlash(m.Icon))); err == nil {
			files[m.Icon] = iconBytes
		} else {
			files[m.Icon] = []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)
		}
	}
	if m.UI != nil && m.UI.Native != nil && m.UI.Native.Entry != "" {
		// Pack an in-memory stub without writing any dist files into the repository checkout.
		files[m.UI.Native.Entry] = []byte("export function register() {}\n")
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, "", err
	}
	const keyID = "antigravity-wire-dev"
	sig, err := pkgsig.Sign(files, m.Publisher, keyID, priv)
	if err != nil {
		return "", nil, "", err
	}
	sigBytes, err := json.Marshal(sig)
	if err != nil {
		return "", nil, "", err
	}
	files[pkgsig.SignatureFile] = sigBytes

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for _, p := range paths {
		fw, err := zw.Create(p)
		if err != nil {
			return "", nil, "", err
		}
		if _, err := fw.Write(files[p]); err != nil {
			return "", nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return "", nil, "", err
	}

	pkgName = fmt.Sprintf("%s-%s.s2plugin", m.Key, m.Version)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	return pkgName, zipBuf.Bytes(), keyID + "=" + pubB64, nil
}

// TestAntigravityRealHubTwoNodeEndToEnd runs a real 4-process cluster pipeline:
// two sup2api core nodes sharing PostgreSQL 16 and miniredis, each supervising a
// signed antigravity 0.1.0 gRPC thin plugin subprocess, talking to a compiled
// antigravity-hub subprocess backed by mock Google OAuth / Cloud Code v1internal
// and an optional fake agy ACP CLI script.
func TestAntigravityRealHubTwoNodeEndToEnd(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	mockGoogle := newRealHubMockGoogle(t)
	trackingProxy := newRealHubTrackingProxy(t)
	realHub := startRealAntigravityHubSubprocess(t, db, mr.Addr(), mockGoogle.srv.URL)

	builtinDir, trustKey := antigravityWireBuiltin(t)
	const (
		adminEmail = "admin@antigravity-real-2node.test"
		adminPass  = "Antigravity-Real-2Node-Pass-123!"
	)
	node1 := startCodexWireCore(t, db, mr, builtinDir, trustKey, "ag-real-2node-1", adminEmail, adminPass)
	node2 := startCodexWireCore(t, db, mr, builtinDir, trustKey, "ag-real-2node-2", adminEmail, adminPass)
	api1 := node1.admin()
	adminID := api1.login()
	api2 := node2.admin()
	_ = api2.login()

	// Verify thin antigravity 0.1.0 plugin holds zero exec, net.direct, or broadcast grants.
	plgDetail := api1.mustOK(http.MethodGet, "/plugins/antigravity", nil)
	if gotVer := plgDetail.Get("active_version").String(); gotVer != "0.1.0" {
		t.Fatalf("expected active_version=0.1.0, got %q (%s)", gotVer, plgDetail.Raw)
	}
	for _, forbidden := range []string{"exec", "net.direct", "broadcast"} {
		if g := plgDetail.Get(fmt.Sprintf(`grants.#(permission==%q)`, forbidden)); g.Exists() {
			t.Fatalf("thin antigravity 0.1.0 must not hold %s grant: %s", forbidden, plgDetail.Get("grants").Raw)
		}
	}

	// Configure antigravity plugin connection on Node 1 and wait for convergence on both nodes.
	bareHostPort := strings.TrimPrefix(realHub.baseURL, "http://")
	api1.mustOK(http.MethodPut, "/plugins/antigravity/settings", map[string]any{
		"values": map[string]any{
			"hub_base_url": bareHostPort,
			"hub_api_key":  realHub.adminKey,
		},
	})
	cfgDeadline := time.Now().Add(15 * time.Second)
	for _, adm := range []*codexWireAPI{api1, api2} {
		for {
			st, res := adm.call(http.MethodGet, "/p/antigravity/hub/settings", nil)
			if st == http.StatusOK && res.Get("data.configured").Bool() && res.Get("data.reachable").Bool() {
				break
			}
			if time.Now().After(cfgDeadline) {
				t.Fatalf("timed out waiting for 2-node antigravity hub settings convergence: HTTP %d %s\nhub log:\n%s", st, res.Raw, realHub.log)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}

	// Verify /p/antigravity/hub/test and push initial remote settings (upstream_engine=utls, mock URLs).
	for _, adm := range []*codexWireAPI{api1, api2} {
		probe := adm.mustOK(http.MethodPost, "/p/antigravity/hub/test", map[string]any{})
		if !probe.Get("health_ok").Bool() || !probe.Get("auth_ok").Bool() {
			t.Fatalf("POST /p/antigravity/hub/test failed: %s", probe.Raw)
		}
	}
	api1.mustOK(http.MethodPut, "/p/antigravity/hub/settings", map[string]any{
		"upstream_engine":   "utls",
		"agy_bin":           realHub.fakeAgyBin,
		"upstream_base_url": mockGoogle.srv.URL,
		"egress_check_url":  mockGoogle.srv.URL + "/ipinfo",
	})

	// Exercise non-default remote Hub settings enum & timeout round-trip via thin plugin routes
	// (GET -> modify client_persona="hub", utls_profile="randomized", session_idle_timeout_sec=120
	// -> PUT 200 -> GET verify across nodes -> restore baseline settings).
	origSettingsDoc := api1.mustOK(http.MethodGet, "/p/antigravity/hub/settings", nil)
	if !origSettingsDoc.Get("configured").Bool() || !origSettingsDoc.Get("reachable").Bool() {
		t.Fatalf("GET /p/antigravity/hub/settings expected configured && reachable, got %s", origSettingsDoc.Raw)
	}
	var origSettings map[string]any
	if err := json.Unmarshal([]byte(origSettingsDoc.Get("settings").Raw), &origSettings); err != nil || len(origSettings) == 0 {
		t.Fatalf("unmarshal baseline remote settings (%s): %v", origSettingsDoc.Raw, err)
	}
	modifiedSettings := make(map[string]any, len(origSettings))
	for k, v := range origSettings {
		modifiedSettings[k] = v
	}
	modifiedSettings["client_persona"] = "hub"
	modifiedSettings["utls_profile"] = "randomized"
	modifiedSettings["session_idle_timeout_sec"] = 120

	stPut, putRes := api1.call(http.MethodPut, "/p/antigravity/hub/settings", modifiedSettings)
	if stPut != http.StatusOK {
		t.Fatalf("PUT /p/antigravity/hub/settings non-default enum round-trip -> HTTP %d: %s", stPut, putRes.Raw)
	}
	if putRes.Get("data.settings.client_persona").String() != "hub" ||
		putRes.Get("data.settings.utls_profile").String() != "randomized" ||
		putRes.Get("data.settings.session_idle_timeout_sec").Int() != 120 {
		t.Fatalf("PUT /p/antigravity/hub/settings unexpected response: %s", putRes.Raw)
	}
	for _, adm := range []*codexWireAPI{api1, api2} {
		stGet, getRes := adm.call(http.MethodGet, "/p/antigravity/hub/settings", nil)
		if stGet != http.StatusOK ||
			getRes.Get("data.settings.client_persona").String() != "hub" ||
			getRes.Get("data.settings.utls_profile").String() != "randomized" ||
			getRes.Get("data.settings.session_idle_timeout_sec").Int() != 120 ||
			getRes.Get("data.settings.upstream_engine").String() != "utls" {
			t.Fatalf("GET /p/antigravity/hub/settings did not round-trip modified values: HTTP %d %s", stGet, getRes.Raw)
		}
	}
	stRestore, restoreRes := api1.call(http.MethodPut, "/p/antigravity/hub/settings", origSettings)
	if stRestore != http.StatusOK {
		t.Fatalf("PUT /p/antigravity/hub/settings restore baseline -> HTTP %d: %s", stRestore, restoreRes.Raw)
	}
	restoredGet := api2.mustOK(http.MethodGet, "/p/antigravity/hub/settings", nil)
	if restoredGet.Get("settings.client_persona").String() != origSettingsDoc.Get("settings.client_persona").String() ||
		restoredGet.Get("settings.utls_profile").String() != origSettingsDoc.Get("settings.utls_profile").String() ||
		restoredGet.Get("settings.session_idle_timeout_sec").Int() != origSettingsDoc.Get("settings.session_idle_timeout_sec").Int() ||
		restoredGet.Get("settings.upstream_engine").String() != "utls" {
		t.Fatalf("GET /p/antigravity/hub/settings did not restore baseline settings: %s", restoredGet.Raw)
	}

	hubCall := func(method, path, key string, payload any) (int, gjson.Result) {
		t.Helper()
		var body io.Reader
		if payload != nil {
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, realHub.baseURL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := node1.cli.Do(req)
		if err != nil {
			t.Fatalf("%s realHub %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, gjson.ParseBytes(raw)
	}
	hubGet := func(path string) (int, gjson.Result) {
		t.Helper()
		return hubCall(http.MethodGet, path, realHub.adminKey, nil)
	}

	// Onboard Account #1 via Google OAuth PKCE start + exchange on Node 1.
	started1 := api1.mustOK(http.MethodPost, "/p/antigravity/auth/google/start", map[string]any{
		"name": "ag-primary-oauth",
	})
	authURL1, err := url.Parse(started1.Get("authorize_url").String())
	if err != nil {
		t.Fatalf("parse authorize_url: %v", err)
	}
	cbURL1 := fmt.Sprintf("http://localhost:8085/callback?code=ag_oauth_code_1&state=%s", url.QueryEscape(authURL1.Query().Get("state")))
	exchanged1 := api1.mustOK(http.MethodPost, "/p/antigravity/auth/google/exchange", map[string]any{
		"session_id":   started1.Get("session_id").String(),
		"callback_url": cbURL1,
	})
	ak1 := exchanged1.Get("credentials.account_api_key").String()
	remote1ID := exchanged1.Get("credentials.remote_account_id").Int()
	if !strings.HasPrefix(ak1, "agh_ak_") || remote1ID <= 0 {
		t.Fatalf("expected agh_ak_ key and remote_account_id > 0 for account #1, got %s", exchanged1.Raw)
	}

	// Onboard Account #2 via Refresh Token import on Node 2 and verify via /auth/key/verify.
	imported2 := api2.mustOK(http.MethodPost, "/p/antigravity/auth/token/import", map[string]any{
		"raw_input": "1//0g_real_e2e_rt_acct2",
		"name":      "ag-backup-imported",
	})
	ak2 := imported2.Get("credentials.account_api_key").String()
	remote2ID := imported2.Get("credentials.remote_account_id").Int()
	if !strings.HasPrefix(ak2, "agh_ak_") || remote2ID <= 0 {
		t.Fatalf("expected agh_ak_ key and remote_account_id > 0 for account #2, got %s", imported2.Raw)
	}
	verified2 := api1.mustOK(http.MethodPost, "/p/antigravity/auth/key/verify", map[string]any{
		"account_api_key": ak2,
	})
	if verified2.Get("credentials.email").String() != "acct2@antigravity-e2e.test" ||
		verified2.Get("credentials.remote_account_id").Int() != remote2ID {
		t.Fatalf("/p/antigravity/auth/key/verify mismatch: %s", verified2.Raw)
	}

	groupID := api1.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "ag-real-2node-grp", "description": "antigravity 2-node e2e",
		"visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()

	extraProtocols := []string{"openai.chat", "openai.responses", "anthropic.messages"}
	acct1ID := api1.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "ag-shadow-1", "plugin_key": "antigravity", "type": "antigravity_oauth",
		"group_ids": []int64{groupID}, "priority": 20, "max_concurrency": 10, "schedulable": true,
		"extra_protocols": extraProtocols,
		"model_mapping":   map[string]string{"claude-sonnet-5-5": "claude-sonnet-5-5-high"},
		"credentials":     map[string]any{"account_api_key": ak1, "remote_account_id": remote1ID},
	}).Get("id").Int()

	acct2ID := api1.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "ag-shadow-2", "plugin_key": "antigravity", "type": "antigravity_oauth",
		"group_ids": []int64{groupID}, "priority": 10, "max_concurrency": 10, "schedulable": true,
		"extra_protocols": extraProtocols,
		"credentials":     map[string]any{"account_api_key": ak2},
	}).Get("id").Int()

	subSum := api2.mustOK(http.MethodPost, "/p/antigravity/subscription/summary", map[string]any{
		"account_ids": []int64{acct1ID, acct2ID},
	})
	if subSum.Get(fmt.Sprintf("accounts.%d.plan_type", acct1ID)).String() != "g1-ultra-tier" ||
		subSum.Get(fmt.Sprintf("accounts.%d.plan_type", acct2ID)).String() != "g1-pro-tier" {
		t.Fatalf("batch /p/antigravity/subscription/summary mismatch across nodes: %s", subSum.Raw)
	}

	for _, model := range []string{"gemini-2.5-flash", "gemini-2.5-pro", "claude-sonnet-5-5"} {
		api1.mustOK(http.MethodPost, "/prices", map[string]any{
			"model": model, "mode": "expression", "expression": "p*2 + c*10", "note": "ag e2e",
		})
	}
	api1.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "200", "credit": true, "note": "seed",
	}, "Idempotency-Key", "ag-real-2node-seed")
	gwKey := api1.mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "ag-real-2node-key", "group_id": groupID,
	}).Get("key").String()

	gwCall := func(n *codexWireCore, path string, payload any, hdrs map[string]string) (int, http.Header, []byte) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, n.baseURL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		resp, err := n.cli.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", n.baseURL+path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Clone(), b
	}
	geminiHdrs := map[string]string{"x-goog-api-key": gwKey}
	openaiHdrs := map[string]string{"Authorization": "Bearer " + gwKey}
	anthropicHdrs := map[string]string{
		"x-api-key":         gwKey,
		"anthropic-version": "2023-06-01",
	}

	// Wait until both nodes' account snapshots have loaded the newly created accounts.
	var nodeSeq atomic.Uint32
	pickNode := func() *codexWireCore {
		if nodeSeq.Add(1)%2 == 1 {
			return node1
		}
		return node2
	}
	geminiPrompt := func(text string) map[string]any {
		return map[string]any{
			"contents": []map[string]any{
				{"role": "user", "parts": []map[string]any{{"text": text}}},
			},
		}
	}
	snapDeadline := time.Now().Add(15 * time.Second)
	for _, n := range []*codexWireCore{node1, node2} {
		for {
			st, _, _ := gwCall(n, "/v1beta/models/gemini-2.5-flash:countTokens", geminiPrompt("warmup"), geminiHdrs)
			if st == http.StatusOK {
				break
			}
			if time.Now().After(snapDeadline) {
				t.Fatalf("timed out waiting for gateway account snapshot on %s (last HTTP %d)", n.baseURL, st)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}

	// =========================================================================
	// 1. Native Gemini multi-version forwarding (/v1beta & /v1 x 3 methods = 6 endpoints)
	//    + optional fake agy ACP channel verification + billing/usage metadata check
	// =========================================================================
	t.Run("1_NativeGeminiSixEndpointsAndBilling", func(t *testing.T) {
		for _, ver := range []string{"/v1beta", "/v1"} {
			nGen := pickNode()
			st, _, body := gwCall(nGen, ver+"/models/gemini-2.5-flash:generateContent", geminiPrompt("hello "+ver), geminiHdrs)
			if st != http.StatusOK {
				t.Fatalf("%s :generateContent -> HTTP %d %s\nhub log:\n%s", ver, st, body, realHub.log)
			}
			txt := gjson.GetBytes(body, "candidates.0.content.parts.0.text").String()
			if !strings.Contains(txt, "ag-e2e-acct1-gemini-2.5-flash-") || strings.Contains(txt, "<identity>") {
				t.Fatalf("%s :generateContent unexpected text %q (body=%s)", ver, txt, body)
			}
			if gjson.GetBytes(body, "usageMetadata.promptTokenCount").Int() != 15 ||
				gjson.GetBytes(body, "usageMetadata.candidatesTokenCount").Int() != 7 {
				t.Fatalf("%s :generateContent unexpected usageMetadata: %s", ver, body)
			}

			nStream := pickNode()
			st, hdr, sBody := gwCall(nStream, ver+"/models/gemini-2.5-flash:streamGenerateContent?alt=sse", geminiPrompt("stream "+ver), geminiHdrs)
			if st != http.StatusOK || !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") {
				t.Fatalf("%s :streamGenerateContent -> HTTP %d hdr=%v body=%s", ver, st, hdr, sBody)
			}
			sText := string(sBody)
			if !strings.Contains(sText, "ag-e2e-acct1-gemini-2.5-flash-") || strings.Contains(sText, "You are Antigravity") ||
				!strings.Contains(sText, `"promptTokenCount":16`) || !strings.Contains(sText, `"candidatesTokenCount":8`) {
				t.Fatalf("%s :streamGenerateContent unexpected SSE payload: %s", ver, sText)
			}

			nCount := pickNode()
			st, _, cBody := gwCall(nCount, ver+"/models/gemini-2.5-flash:countTokens", geminiPrompt("count tokens "+ver), geminiHdrs)
			if st != http.StatusOK || gjson.GetBytes(cBody, "totalTokens").Int() <= 0 {
				t.Fatalf("%s :countTokens -> HTTP %d %s", ver, st, cBody)
			}
		}

		// Also exercise the real antigravity-hub ACP subprocess pool with our executable fake agy script,
		// then switch back to uTLS for Google HTTP status classification scenarios.
		api2.mustOK(http.MethodPut, "/p/antigravity/hub/settings", map[string]any{
			"upstream_engine":   "acp",
			"agy_bin":           realHub.fakeAgyBin,
			"upstream_base_url": mockGoogle.srv.URL,
			"egress_check_url":  mockGoogle.srv.URL + "/ipinfo",
		})
		stACP, _, bodyACP := gwCall(node2, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("hello acp"), geminiHdrs)
		if stACP != http.StatusOK || !strings.Contains(gjson.GetBytes(bodyACP, "candidates.0.content.parts.0.text").String(), "ag-real-acp-channel-ok") {
			t.Fatalf("ACP channel generateContent failed: HTTP %d %s\nhub log:\n%s", stACP, bodyACP, realHub.log)
		}
		api1.mustOK(http.MethodPut, "/p/antigravity/hub/settings", map[string]any{
			"upstream_engine":   "utls",
			"agy_bin":           realHub.fakeAgyBin,
			"upstream_base_url": mockGoogle.srv.URL,
			"egress_check_url":  mockGoogle.srv.URL + "/ipinfo",
		})

		// Verify asynchronous usage & billing records committed cleanly for the 5 billed generation calls above.
		usageDeadline := time.Now().Add(15 * time.Second)
		for {
			usageDoc := api1.mustOK(http.MethodGet, "/usage?page=1&page_size=20", nil)
			var billedCount int
			usageDoc.ForEach(func(_, item gjson.Result) bool {
				if item.Get("plugin_key").String() == "antigravity" &&
					item.Get("billing_status").String() == "billed" &&
					item.Get("input_tokens").Int() > 0 &&
					item.Get("output_tokens").Int() > 0 &&
					item.Get("total_cost").String() != "0" && item.Get("total_cost").String() != "" {
					billedCount++
				}
				return true
			})
			if billedCount >= 5 {
				break
			}
			if time.Now().After(usageDeadline) {
				t.Fatalf("expected >= 5 billed antigravity usage records, got %d: %s", billedCount, usageDoc.Raw)
			}
			time.Sleep(40 * time.Millisecond)
		}
	})

	// =========================================================================
	// 2. Core IR automatic protocol conversion (openai.chat, openai.responses, anthropic.messages)
	// =========================================================================
	t.Run("2_CoreIRProtocolConversions", func(t *testing.T) {
		beforeCalls := mockGoogle.callCountFor("acct1")

		// 2a. OpenAI /v1/chat/completions (non-streaming)
		st, _, ccBody := gwCall(node1, "/v1/chat/completions", map[string]any{
			"model":  "gemini-2.5-flash",
			"stream": false,
			"messages": []map[string]any{
				{"role": "user", "content": "convert openai chat non-stream"},
			},
		}, openaiHdrs)
		if st != http.StatusOK || gjson.GetBytes(ccBody, "object").String() != "chat.completion" ||
			!strings.Contains(gjson.GetBytes(ccBody, "choices.0.message.content").String(), "ag-e2e-acct1-gemini-2.5-flash-") ||
			gjson.GetBytes(ccBody, "usage.prompt_tokens").Int() <= 0 {
			t.Fatalf("/v1/chat/completions (non-stream) failed: HTTP %d %s", st, ccBody)
		}

		// 2b. OpenAI /v1/chat/completions (streaming)
		st, hdr, ccsBody := gwCall(node2, "/v1/chat/completions", map[string]any{
			"model":  "gemini-2.5-flash",
			"stream": true,
			"messages": []map[string]any{
				{"role": "user", "content": "convert openai chat stream"},
			},
		}, openaiHdrs)
		if st != http.StatusOK || !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") ||
			!strings.Contains(string(ccsBody), "chat.completion.chunk") ||
			!strings.Contains(string(ccsBody), "ag-e2e-acct1-gemini-2.5-flash-") ||
			!strings.Contains(string(ccsBody), "[DONE]") {
			t.Fatalf("/v1/chat/completions (stream) failed: HTTP %d %s", st, ccsBody)
		}

		// 2c. OpenAI /v1/responses
		st, _, respBody := gwCall(node1, "/v1/responses", map[string]any{
			"model":  "gemini-2.5-flash",
			"stream": false,
			"input":  "convert openai responses",
		}, openaiHdrs)
		if st != http.StatusOK || gjson.GetBytes(respBody, "object").String() != "response" ||
			!strings.Contains(gjson.GetBytes(respBody, "output.0.content.0.text").String(), "ag-e2e-acct1-gemini-2.5-flash-") ||
			gjson.GetBytes(respBody, "usage.input_tokens").Int() <= 0 {
			t.Fatalf("/v1/responses failed: HTTP %d %s", st, respBody)
		}

		// 2d. Anthropic /v1/messages
		st, _, msgBody := gwCall(node2, "/v1/messages", map[string]any{
			"model":      "gemini-2.5-flash",
			"max_tokens": 256,
			"stream":     false,
			"messages": []map[string]any{
				{"role": "user", "content": "convert anthropic messages"},
			},
		}, anthropicHdrs)
		if st != http.StatusOK || gjson.GetBytes(msgBody, "type").String() != "message" ||
			!strings.Contains(gjson.GetBytes(msgBody, "content.0.text").String(), "ag-e2e-acct1-gemini-2.5-flash-") ||
			gjson.GetBytes(msgBody, "usage.input_tokens").Int() <= 0 {
			t.Fatalf("/v1/messages failed: HTTP %d %s", st, msgBody)
		}

		if gotDelta := mockGoogle.callCountFor("acct1") - beforeCalls; gotDelta != 4 {
			t.Fatalf("expected all 4 converted protocol calls to reach Gemini v1internal upstream on acct1, got %d", gotDelta)
		}
	})

	// =========================================================================
	// 3. 429 model_quota_exhausted per-model cooldown (with model_mapping alignment)
	// =========================================================================
	t.Run("3_PerModelQuotaCooldownWithModelMapping", func(t *testing.T) {
		mockGoogle.setModelFault("acct1", "claude-sonnet-5-5-high", realAgModelFault{
			Status:      http.StatusTooManyRequests,
			ContentType: "application/json",
			Headers:     map[string]string{"Retry-After": "120"},
			RawBody:     `{"error":{"code":429,"message":"Resource has been exhausted","details":[{"reason":"RATE_LIMIT_EXCEEDED","metadata":{"quota_metric":"claude-sonnet-5-5-high"}}]}}`,
		})
		defer mockGoogle.clearModelFault("acct1", "claude-sonnet-5-5-high")

		acct1Before := mockGoogle.callCountFor("acct1")
		acct2Before := mockGoogle.callCountFor("acct2")

		// First call to claude-sonnet-5-5: hits acct1 (mapped to claude-sonnet-5-5-high -> 429),
		// echoes X-Antigravity-Hub-Upstream-Model, records per-model cooldown in ModelGate, and fails over to acct2 (200 OK).
		st, _, body := gwCall(node1, "/v1beta/models/claude-sonnet-5-5:generateContent", geminiPrompt("test model quota"), geminiHdrs)
		if st != http.StatusOK || !strings.Contains(gjson.GetBytes(body, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct2-claude-sonnet-5-5-") {
			t.Fatalf("expected seamless failover to acct2 on 429 model_quota_exhausted, got HTTP %d %s", st, body)
		}
		if mockGoogle.callCountFor("acct1") != acct1Before+1 || mockGoogle.callCountFor("acct2") != acct2Before+1 {
			t.Fatalf("expected 1 call to acct1 and 1 failover call to acct2, got acct1=%d->%d acct2=%d->%d",
				acct1Before, mockGoogle.callCountFor("acct1"), acct2Before, mockGoogle.callCountFor("acct2"))
		}

		// Subsequent calls on BOTH Node 1 and Node 2 skip acct1 via CheckModelAvailability (0 new calls to acct1!).
		acct1AfterFirst := mockGoogle.callCountFor("acct1")
		for _, n := range []*codexWireCore{node1, node2} {
			stNext, _, bodyNext := gwCall(n, "/v1beta/models/claude-sonnet-5-5:generateContent", geminiPrompt("skip cooled model"), geminiHdrs)
			if stNext != http.StatusOK || !strings.Contains(gjson.GetBytes(bodyNext, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct2-claude-sonnet-5-5-") {
				t.Fatalf("expected direct dispatch to acct2 while claude-sonnet-5-5-high is cooled on acct1, got HTTP %d %s", stNext, bodyNext)
			}
		}
		if got := mockGoogle.callCountFor("acct1"); got != acct1AfterFirst {
			t.Fatalf("expected ModelGate CheckModelAvailability to skip acct1 across both nodes (calls %d -> %d)", acct1AfterFirst, got)
		}

		// Account #1 itself remains active and immediately serves gemini-2.5-flash with 200 OK!
		acct1View := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil)
		if acct1View.Get("status").String() != "active" {
			t.Fatalf("expected acct1 overall status to stay active during per-model cooldown, got %s", acct1View.Raw)
		}
		for _, n := range []*codexWireCore{node1, node2} {
			stFlash, _, bodyFlash := gwCall(n, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("other model still works"), geminiHdrs)
			if stFlash != http.StatusOK || !strings.Contains(gjson.GetBytes(bodyFlash, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct1-gemini-2.5-flash-") {
				t.Fatalf("expected acct1 to immediately serve gemini-2.5-flash while claude-sonnet-5-5-high is cooled, got HTTP %d %s", stFlash, bodyFlash)
			}
		}
	})

	// =========================================================================
	// 4. 403 verification_required failover + AccountIssueStore + cross-node probe recovery
	//    + core /accounts/:id/test non-unban lock + manual disabled non-override
	// =========================================================================
	t.Run("4_VerificationRequiredFailoverAndCrossNodeProbeRecovery", func(t *testing.T) {
		const verifyURL1 = "https://accounts.google.com/v3/signin/continue?flow=verify1"
		const verifyURL2 = "https://accounts.google.com/v3/signin/continue?flow=verify2"

		mockGoogle.setAccountFault("acct1", http.StatusForbidden, "application/json",
			`{"error":{"code":403,"message":"Verify your account to continue","details":[{"reasonCode":"VALIDATION_REQUIRED","metadata":{"validation_url":"`+verifyURL1+`"}}]}}`,
			nil,
		)
		defer mockGoogle.clearAccountFault("acct1")

		// Request on Node 1 -> seamlessly fails over to Account #2 and returns 200 OK.
		st, _, body := gwCall(node1, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("trigger verify1"), geminiHdrs)
		if st != http.StatusOK || !strings.Contains(gjson.GetBytes(body, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct2-gemini-2.5-flash-") {
			t.Fatalf("expected seamless failover to acct2 on 403 VALIDATION_REQUIRED, got HTTP %d %s", st, body)
		}

		// Account #1 becomes auto_disabled with subhubclient.ReasonVerificationRequired prefix.
		acct1Doc := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil)
		if acct1Doc.Get("status").String() != "auto_disabled" ||
			!strings.HasPrefix(acct1Doc.Get("status_reason").String(), wantReasonVerificationRequired) {
			t.Fatalf("expected acct1 status=auto_disabled with ReasonVerificationRequired prefix, got %s", acct1Doc.Raw)
		}

		// Node 2 reads POST /api/v1/p/antigravity/issue/summary -> sees verification_required and verifyURL1.
		issSum := api2.mustOK(http.MethodPost, "/p/antigravity/issue/summary", map[string]any{
			"account_ids": []int64{acct1ID},
		})
		iss1 := issSum.Get(fmt.Sprintf("accounts.%d", acct1ID))
		if iss1.Get("code").String() != "verification_required" || iss1.Get("verify_url").String() != verifyURL1 {
			t.Fatalf("Node 2 /issue/summary mismatch: %s", issSum.Raw)
		}

		// Lock contract: even when upstream answers 200 OK to core's built-in POST /api/v1/accounts/:id/test,
		// core NEVER automatically unbans an auto_disabled account.
		mockGoogle.clearAccountFault("acct1")
		builtInTest := api1.mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", acct1ID), map[string]any{
			"model": "gemini-2.5-flash",
		})
		if !builtInTest.Get("ok").Bool() {
			t.Fatalf("expected built-in /accounts/%d/test to reach upstream and succeed, got %s", acct1ID, builtInTest.Raw)
		}
		if gotStatus := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil).Get("status").String(); gotStatus != "auto_disabled" {
			t.Fatalf("built-in /accounts/:id/test must NOT unban auto_disabled account, got status=%q", gotStatus)
		}

		// Probe while mock Google still demands verification (with rotated verifyURL2):
		// restored == false, status remains auto_disabled, and verify_url refreshes to verifyURL2.
		mockGoogle.setAccountFault("acct1", http.StatusForbidden, "application/json",
			`{"error":{"code":403,"message":"Still needs verification","details":[{"reasonCode":"VALIDATION_REQUIRED","metadata":{"validation_url":"`+verifyURL2+`"}}]}}`,
			nil,
		)
		probeStill := api2.mustOK(http.MethodPost, "/p/antigravity/issue/probe", map[string]any{
			"account_id": acct1ID,
		})
		if probeStill.Get("restored").Bool() ||
			probeStill.Get("status").String() != "auto_disabled" ||
			probeStill.Get("issue.verify_url").String() != verifyURL2 {
			t.Fatalf("expected /issue/probe while still unverified to keep auto_disabled and refresh verify_url, got %s", probeStill.Raw)
		}
		issRefreshedNode2 := api2.mustOK(http.MethodPost, "/p/antigravity/issue/summary", map[string]any{
			"account_ids": []int64{acct1ID},
		})
		if issRefreshedNode2.Get(fmt.Sprintf("accounts.%d.verify_url", acct1ID)).String() != verifyURL2 {
			t.Fatalf("expected immediate verifyURL2 in Node 2 /issue/summary, got %s", issRefreshedNode2.Raw)
		}
		memoDeadline := time.Now().Add(8 * time.Second)
		for {
			issRefreshedNode1 := api1.mustOK(http.MethodPost, "/p/antigravity/issue/summary", map[string]any{
				"account_ids": []int64{acct1ID},
			})
			if issRefreshedNode1.Get(fmt.Sprintf("accounts.%d.verify_url", acct1ID)).String() == verifyURL2 {
				break
			}
			if time.Now().After(memoDeadline) {
				t.Fatalf("expected Node 1 /issue/summary to converge to verifyURL2 after issueMemoTTL, got %s", issRefreshedNode1.Raw)
			}
			time.Sleep(100 * time.Millisecond)
		}

		// Upstream clears verification on Account #1 -> Node 2 calls POST /api/v1/p/antigravity/issue/probe:
		// restored == true, status == "active", AccountIssueStore entry is deleted, and gateway traffic returns to Account #1!
		mockGoogle.clearAccountFault("acct1")
		probeOK := api2.mustOK(http.MethodPost, "/p/antigravity/issue/probe", map[string]any{
			"account_id": acct1ID,
		})
		if !probeOK.Get("restored").Bool() || probeOK.Get("status").String() != "active" || !probeOK.Get("probe.ok").Bool() {
			t.Fatalf("expected Node 2 /issue/probe to restore acct1 to active, got %s", probeOK.Raw)
		}
		if gotStatus := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil).Get("status").String(); gotStatus != "active" {
			t.Fatalf("expected acct1 status=active after probe recovery, got %q", gotStatus)
		}
		issClearedNode2 := api2.mustOK(http.MethodPost, "/p/antigravity/issue/summary", map[string]any{
			"account_ids": []int64{acct1ID},
		})
		if issClearedNode2.Get(fmt.Sprintf("accounts.%d", acct1ID)).Exists() {
			t.Fatalf("expected AccountIssueStore entry for acct1 to be cleared immediately on Node 2, got %s", issClearedNode2.Raw)
		}
		clearMemoDeadline := time.Now().Add(8 * time.Second)
		for {
			issClearedNode1 := api1.mustOK(http.MethodPost, "/p/antigravity/issue/summary", map[string]any{
				"account_ids": []int64{acct1ID},
			})
			if !issClearedNode1.Get(fmt.Sprintf("accounts.%d", acct1ID)).Exists() {
				break
			}
			if time.Now().After(clearMemoDeadline) {
				t.Fatalf("expected AccountIssueStore entry for acct1 to clear on Node 1 after issueMemoTTL, got %s", issClearedNode1.Raw)
			}
			time.Sleep(100 * time.Millisecond)
		}

		// Advance miniredis past the 5-minute fallback cooldown that accompanied credentialDisable,
		// and wait for both nodes' account snapshots to reflect acct1 active again so gateway traffic routes back to acct1.
		mr.FastForward(6 * time.Minute)
		routeBackDeadline := time.Now().Add(15 * time.Second)
		for _, n := range []*codexWireCore{node1, node2} {
			for {
				stBack, _, bodyBack := gwCall(n, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("back to acct1"), geminiHdrs)
				if stBack == http.StatusOK && strings.Contains(gjson.GetBytes(bodyBack, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct1-") {
					break
				}
				if time.Now().After(routeBackDeadline) {
					t.Fatalf("gateway on %s did not resume scheduling restored acct1 (last HTTP %d %s)", n.baseURL, stBack, bodyBack)
				}
				time.Sleep(40 * time.Millisecond)
			}
		}

		// Manual "disabled" guard: /issue/probe must NEVER override an operator's manual disable.
		api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct1ID), map[string]any{
			"status": "disabled",
		})
		probeManualDis := api2.mustOK(http.MethodPost, "/p/antigravity/issue/probe", map[string]any{
			"account_id": acct1ID,
		})
		if !probeManualDis.Get("probe.ok").Bool() ||
			probeManualDis.Get("restored").Bool() ||
			probeManualDis.Get("status").String() != "disabled" {
			t.Fatalf("expected /issue/probe on manually disabled account to report probe.ok=true, restored=false, status=disabled; got %s", probeManualDis.Raw)
		}
		if gotStatus := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil).Get("status").String(); gotStatus != "disabled" {
			t.Fatalf("manual disabled status was overridden: got %q", gotStatus)
		}

		// Re-enable acct1 for the next scenario and wait for snapshot convergence.
		api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct1ID), map[string]any{
			"status": "active",
		})
		reenableDeadline := time.Now().Add(15 * time.Second)
		for {
			stRe, _, bodyRe := gwCall(node1, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("reenabled acct1"), geminiHdrs)
			if stRe == http.StatusOK && strings.Contains(gjson.GetBytes(bodyRe, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct1-") {
				break
			}
			if time.Now().After(reenableDeadline) {
				t.Fatalf("timed out waiting for acct1 manual re-enable convergence: HTTP %d %s", stRe, bodyRe)
			}
			time.Sleep(40 * time.Millisecond)
		}
	})

	// =========================================================================
	// 5. Proxy HTML 403 anti-false-ban (502 proxy_error) & 403 TOS_VIOLATION account_banned
	// =========================================================================
	var acct3ID, remote3ID int64
	t.Run("5_ProxyHTML403GuardAndAccountBanned365Days", func(t *testing.T) {
		// 5a. Upstream/proxy returns 403 text/html -> antigravity-hub rectifies to 502 proxy_error,
		// request fails over to acct2 (200 OK), and acct1 stays active with ZERO AccountIssueStore entry!
		mockGoogle.setAccountFault("acct1", http.StatusForbidden, "text/html; charset=utf-8",
			"<!doctype html><html><body>403 Forbidden by proxy</body></html>",
			nil,
		)
		stHTML, _, bodyHTML := gwCall(node1, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("proxy html 403"), geminiHdrs)
		mockGoogle.clearAccountFault("acct1")
		if stHTML != http.StatusOK || !strings.Contains(gjson.GetBytes(bodyHTML, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct2-") {
			t.Fatalf("expected failover to acct2 on proxy HTML 403, got HTTP %d %s", stHTML, bodyHTML)
		}
		acct1AfterHTML := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil)
		if acct1AfterHTML.Get("status").String() != "active" {
			t.Fatalf("proxy HTML 403 must NEVER auto-disable/ban account; got %s", acct1AfterHTML.Raw)
		}
		issAfterHTML := api2.mustOK(http.MethodPost, "/p/antigravity/issue/summary", map[string]any{
			"account_ids": []int64{acct1ID},
		})
		if issAfterHTML.Get(fmt.Sprintf("accounts.%d", acct1ID)).Exists() {
			t.Fatalf("proxy HTML 403 must NEVER write to AccountIssueStore; got %s", issAfterHTML.Raw)
		}
		_, hubAcc1 := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote1ID))
		if hubAcc1.Get("data.status").String() != "active" || hubAcc1.Get("data.ban_code").String() != "" {
			t.Fatalf("expected realHub account #1 status=active and empty ban_code after HTML 403, got %s", hubAcc1.Raw)
		}
		mr.FastForward(2 * time.Minute)

		// 5b. Onboard Account #3 (priority 30) and inject Google 403 TOS_VIOLATION with appeal_url:
		// request fails over cleanly (200 OK), Account #3 becomes auto_disabled (~365 days), and /issue/summary exposes appeal_url.
		imported3 := api1.mustOK(http.MethodPost, "/p/antigravity/auth/token/import", map[string]any{
			"raw_input": "1//0g_real_e2e_rt_acct3",
			"name":      "ag-tos-target",
		})
		ak3 := imported3.Get("credentials.account_api_key").String()
		remote3ID = imported3.Get("credentials.remote_account_id").Int()
		acct3ID = api1.mustOK(http.MethodPost, "/accounts", map[string]any{
			"name": "ag-shadow-3", "plugin_key": "antigravity", "type": "antigravity_oauth",
			"group_ids": []int64{groupID}, "priority": 30, "max_concurrency": 10, "schedulable": true,
			"credentials": map[string]any{"account_api_key": ak3, "remote_account_id": remote3ID},
		}).Get("id").Int()

		// Wait until Node 1 schedules acct3 at least once while healthy, then trigger TOS_VIOLATION.
		acct3SnapDeadline := time.Now().Add(15 * time.Second)
		for {
			stWarm, _, bodyWarm := gwCall(node1, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("warm acct3"), geminiHdrs)
			if stWarm == http.StatusOK && strings.Contains(gjson.GetBytes(bodyWarm, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct3-") {
				break
			}
			if time.Now().After(acct3SnapDeadline) {
				t.Fatalf("timed out waiting for acct3 to enter gateway snapshot: HTTP %d %s", stWarm, bodyWarm)
			}
			time.Sleep(30 * time.Millisecond)
		}

		const appealURL = "https://support.google.com/legal/troubleshooter/1114905"
		mockGoogle.setAccountFault("acct3", http.StatusForbidden, "application/json",
			`{"error":{"code":403,"message":"Account suspended due to Terms of Service violation: `+appealURL+`","details":[{"reasonCode":"TOS_VIOLATION","metadata":{"appeal_url":"`+appealURL+`"}}]}}`,
			nil,
		)
		stBan, _, bodyBan := gwCall(node1, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("trigger tos violation"), geminiHdrs)
		if stBan != http.StatusOK || strings.Contains(gjson.GetBytes(bodyBan, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct3-") {
			t.Fatalf("expected seamless failover away from banned acct3, got HTTP %d %s", stBan, bodyBan)
		}

		acct3Doc := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct3ID), nil)
		if acct3Doc.Get("status").String() != "auto_disabled" ||
			!strings.HasPrefix(acct3Doc.Get("status_reason").String(), wantReasonAccountBanned) {
			t.Fatalf("expected acct3 status=auto_disabled with ReasonAccountBanned prefix, got %s", acct3Doc.Raw)
		}
		untilTime, err := time.Parse(time.RFC3339, acct3Doc.Get("auto_disabled_until").String())
		if err != nil || time.Until(untilTime) < 360*24*time.Hour {
			t.Fatalf("expected ~365d auto_disabled_until for account_banned, got %q (err=%v)", acct3Doc.Get("auto_disabled_until").String(), err)
		}

		issBan := api2.mustOK(http.MethodPost, "/p/antigravity/issue/summary", map[string]any{
			"account_ids": []int64{acct3ID},
		})
		iss3 := issBan.Get(fmt.Sprintf("accounts.%d", acct3ID))
		if iss3.Get("code").String() != "account_banned" || iss3.Get("appeal_url").String() != appealURL {
			t.Fatalf("expected account_banned with appeal_url in Node 2 /issue/summary, got %s", issBan.Raw)
		}
	})

	// =========================================================================
	// 6. Account lifecycle synchronization (name, proxy, clear_proxy, deletion -> realHub)
	// =========================================================================
	t.Run("6_AccountLifecycleSyncToRealHub", func(t *testing.T) {
		proxyID := api1.mustOK(http.MethodPost, "/proxies", map[string]any{
			"name":     "ag-e2e-upstream-proxy",
			"protocol": "http",
			"host":     "127.0.0.1",
			"port":     trackingProxy.port,
		}).Get("id").Int()

		// Disable acct1 temporarily so gateway traffic deterministically targets acct2 while testing synced proxy egress.
		api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct1ID), map[string]any{
			"status": "disabled",
		})
		api2.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct2ID), map[string]any{
			"name":     "ag-shadow-2-renamed",
			"proxy_id": proxyID,
		})

		syncDeadline := time.Now().Add(15 * time.Second)
		for {
			stAcc, hubAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote2ID))
			if stAcc == http.StatusOK &&
				hubAcc.Get("data.name").String() == "ag-shadow-2-renamed" &&
				hubAcc.Get("data.has_proxy").Bool() {
				break
			}
			if time.Now().After(syncDeadline) {
				_, lastAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote2ID))
				t.Fatalf("OnEvents(account.updated name & proxy) did not sync to antigravity-hub: %s", lastAcc.Raw)
			}
			time.Sleep(30 * time.Millisecond)
		}

		// Wait until Node 2 dispatches to acct2 and verify:
		//   - 0 sup2api -> antigravity-hub calls went through account proxy (direct settings egress)
		//   - >= 1 antigravity-hub -> mockGoogle calls went through synced account proxy!
		hubHost := strings.TrimPrefix(realHub.baseURL, "http://")
		googleHost := strings.TrimPrefix(mockGoogle.srv.URL, "http://")
		proxyDeadline := time.Now().Add(15 * time.Second)
		for {
			stP, _, bodyP := gwCall(node2, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("proxied call"), geminiHdrs)
			if stP == http.StatusOK &&
				strings.Contains(gjson.GetBytes(bodyP, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct2-") &&
				trackingProxy.countHost(googleHost) >= 1 {
				break
			}
			if time.Now().After(proxyDeadline) {
				t.Fatalf("expected antigravity-hub -> mockGoogle call routed via synced proxy (count=%d)", trackingProxy.countHost(googleHost))
			}
			time.Sleep(40 * time.Millisecond)
		}
		if gotHubProxied := trackingProxy.countHost(hubHost); gotHubProxied != 0 {
			t.Fatalf("expected 0 sup2api -> antigravity-hub requests routed through account proxy, got %d", gotHubProxied)
		}

		// Clear proxy on acct2 -> verify has_proxy becomes false on antigravity-hub.
		api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct2ID), map[string]any{
			"proxy_id": nil,
		})
		clearDeadline := time.Now().Add(15 * time.Second)
		for {
			stAcc, hubAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote2ID))
			if stAcc == http.StatusOK && !hubAcc.Get("data.has_proxy").Bool() {
				break
			}
			if time.Now().After(clearDeadline) {
				_, lastAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote2ID))
				t.Fatalf("OnEvents(account.updated clear proxy) did not sync to antigravity-hub: %s", lastAcc.Raw)
			}
			time.Sleep(30 * time.Millisecond)
		}

		// Delete acct3 in core -> verify OnEvents(account.deleted) removes remote3ID from antigravity-hub!
		api2.mustOK(http.MethodDelete, fmt.Sprintf("/accounts/%d", acct3ID), nil)
		delDeadline := time.Now().Add(15 * time.Second)
		for {
			stAcc, _ := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote3ID))
			if stAcc == http.StatusNotFound {
				break
			}
			if time.Now().After(delDeadline) {
				stLast, lastAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote3ID))
				t.Fatalf("OnEvents(account.deleted) did not delete account %d on antigravity-hub: HTTP %d %s", remote3ID, stLast, lastAcc.Raw)
			}
			time.Sleep(30 * time.Millisecond)
		}
	})

	// The scenarios below start with both accounts healthy, free of cooldowns and without a proxy, on the uTLS channel.
	const flashPath, proPath = "/v1beta/models/gemini-2.5-flash", "/v1beta/models/gemini-2.5-pro"
	answerOf := func(body []byte) string {
		return gjson.GetBytes(body, "candidates.0.content.parts.0.text").String()
	}
	until := func(t *testing.T, what string, ok func() (bool, string)) {
		t.Helper()
		last := ""
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
			done, state := ok()
			if done {
				return
			}
			last = state
		}
		t.Fatalf("timed out waiting until %s; last: %s", what, last)
	}
	resetAccounts := func(t *testing.T) {
		t.Helper()
		for _, id := range []int64{acct1ID, acct2ID} {
			api1.mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/reset-status", id), nil)
		}
	}
	useHub := func(t *testing.T, settings map[string]any) {
		t.Helper()
		api1.mustOK(http.MethodPut, "/p/antigravity/hub/settings", settings)
	}
	backToAcct1 := func(t *testing.T) {
		t.Helper()
		useHub(t, map[string]any{"upstream_engine": "utls", "require_proxy": false, "block_shared_egress": false})
		resetAccounts(t)
		for _, n := range []*codexWireCore{node1, node2} {
			until(t, "acct1 serves "+n.baseURL, func() (bool, string) {
				st, _, body := gwCall(n, flashPath+":generateContent", geminiPrompt("back to acct1"), geminiHdrs)
				return st == http.StatusOK && strings.Contains(answerOf(body), "ag-e2e-acct1-"), fmt.Sprintf("HTTP %d %s", st, body)
			})
		}
	}
	accountOf := func(t *testing.T, id int64) gjson.Result {
		t.Helper()
		return api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", id), nil)
	}
	issueOf := func(t *testing.T, id int64) gjson.Result {
		t.Helper()
		return api2.mustOK(http.MethodPost, "/p/antigravity/issue/summary", map[string]any{"account_ids": []int64{id}}).
			Get(fmt.Sprintf("accounts.%d", id))
	}
	assertAcct1Unharmed := func(t *testing.T, after string) {
		t.Helper()
		if doc := accountOf(t, acct1ID); doc.Get("status").String() != "active" {
			t.Fatalf("%s: acct1 is no longer active: %s", after, doc.Raw)
		}
		if iss := issueOf(t, acct1ID); iss.Exists() {
			t.Fatalf("%s: acct1 has an issue: %s", after, iss.Raw)
		}
		if _, acc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote1ID)); acc.Get("data.status").String() != "active" || acc.Get("data.ban_code").String() != "" {
			t.Fatalf("%s: hub account #1 is not clean: %s", after, acc.Raw)
		}
	}
	agyPrompts := func(t *testing.T) []string {
		t.Helper()
		raw, err := os.ReadFile(realHub.fakeAgyBin + ".prompts")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	}

	// =========================================================================
	// 7. Channel in /healthz, agy_bin pinned to the deployment
	// =========================================================================
	t.Run("7_HealthzChannelAndPinnedAgyBin", func(t *testing.T) {
		for _, engine := range []string{"acp", "utls"} {
			useHub(t, map[string]any{"upstream_engine": engine})
			st, health := hubGet("/healthz")
			if st != http.StatusOK || health.Get("effective_engine").String() != engine || !health.Get("agy_available").Bool() {
				t.Fatalf("/healthz with upstream_engine=%s -> HTTP %d %s", engine, st, health.Raw)
			}
		}
		if st, res := api2.call(http.MethodPut, "/p/antigravity/hub/settings", map[string]any{"agy_bin": "/bin/true"}); st != http.StatusBadRequest {
			t.Fatalf("PUT agy_bin=/bin/true -> HTTP %d %s", st, res.Raw)
		}
		if got := api2.mustOK(http.MethodGet, "/p/antigravity/hub/settings", nil).Get("settings.agy_bin").String(); got != realHub.fakeAgyBin {
			t.Fatalf("agy_bin = %q, want %q", got, realHub.fakeAgyBin)
		}
	})

	// =========================================================================
	// 8. A verdict quoted by the model or by a 400 never harms the account
	// =========================================================================
	t.Run("8_QuotedVerdictsAreNoVerdicts", func(t *testing.T) {
		backToAcct1(t)
		quoted, err := json.Marshal(map[string]any{"response": map[string]any{"candidates": []any{map[string]any{
			"index": 0, "finishReason": "STOP",
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": realAgBanEcho}}},
		}}}})
		if err != nil {
			t.Fatal(err)
		}
		mockGoogle.setAccountFault("acct1", http.StatusOK, "application/json", string(quoted), nil)
		defer mockGoogle.clearAccountFault("acct1")
		st, _, body := gwCall(node1, flashPath+":generateContent", geminiPrompt("quote a ban"), geminiHdrs)
		if st != http.StatusOK || !strings.Contains(answerOf(body), realAgBanEcho) {
			t.Fatalf("quoted ban over utls -> HTTP %d %s", st, body)
		}
		assertAcct1Unharmed(t, "ban quoted by the model over utls")

		useHub(t, map[string]any{"upstream_engine": "acp"})
		for _, action := range []string{":generateContent", ":streamGenerateContent?alt=sse"} {
			st, _, body = gwCall(node2, flashPath+action, geminiPrompt("say-ban"), geminiHdrs)
			if st != http.StatusOK || !strings.Contains(string(body), realAgBanEcho) {
				t.Fatalf("quoted ban over acp %s -> HTTP %d %s", action, st, body)
			}
			assertAcct1Unharmed(t, "ban quoted by the model over acp "+action)
		}
		if last := agyPrompts(t); !strings.Contains(last[len(last)-1], fmt.Sprintf("/accounts/%d ", remote1ID)) {
			t.Fatalf("the acp answers did not come from acct1: %q", last)
		}
		useHub(t, map[string]any{"upstream_engine": "utls"})

		acct2Before := mockGoogle.callCountFor("acct2")
		mockGoogle.setAccountFault("acct1", http.StatusBadRequest, "application/json",
			`{"error":{"code":400,"message":"Invalid prompt: TOS_VIOLATION ACCOUNT_DISABLED","status":"INVALID_ARGUMENT"}}`, nil)
		st, _, body = gwCall(node1, flashPath+":generateContent", geminiPrompt("TOS_VIOLATION ACCOUNT_DISABLED"), geminiHdrs)
		if st != http.StatusBadRequest {
			t.Fatalf("400 that quotes ban codes -> HTTP %d %s", st, body)
		}
		if got := mockGoogle.callCountFor("acct2"); got != acct2Before {
			t.Fatalf("the caller's own 400 was tried on acct2 (%d -> %d calls)", acct2Before, got)
		}
		assertAcct1Unharmed(t, "400 that quotes ban codes")
	})

	// =========================================================================
	// 9. HTTP 200 streams that start with an error, or never start, are failures
	// =========================================================================
	brokenStreams := []struct {
		name, body string
		status     int // what the hub makes of it
	}{
		{"error first", `data: {"error":{"code":429,"message":"Resource exhausted","details":[{"reason":"RATE_LIMIT_EXCEEDED"}]}}` + "\n\n", http.StatusTooManyRequests},
		{"empty", "", http.StatusBadGateway},
	}
	t.Run("9_BrokenStreamsFailOver", func(t *testing.T) {
		for _, tc := range brokenStreams {
			mockGoogle.clearModelFault("acct1", "gemini-2.5-flash")
			backToAcct1(t)
			// A quota verdict cools the model down on acct1, so that case uses a model no other scenario needs.
			model, path := "gemini-2.5-flash", flashPath
			if tc.status == http.StatusTooManyRequests {
				model, path = "gemini-2.5-pro", proPath
			}
			mockGoogle.setModelFault("acct1", model, realAgModelFault{Status: http.StatusOK, ContentType: "text/event-stream", RawBody: tc.body})
			before := mockGoogle.callCountFor("acct1")
			st, _, body := gwCall(node1, path+":streamGenerateContent?alt=sse", geminiPrompt("broken stream"), geminiHdrs)
			mockGoogle.clearModelFault("acct1", model)
			if st != http.StatusOK || !strings.Contains(string(body), "ag-e2e-acct2-") || strings.Contains(string(body), `"error"`) {
				t.Fatalf("%s: no clean failover to acct2: HTTP %d %s", tc.name, st, body)
			}
			if mockGoogle.callCountFor("acct1") == before {
				t.Fatalf("%s: acct1 was never tried", tc.name)
			}
			assertAcct1Unharmed(t, tc.name)
		}
	})

	// =========================================================================
	// 9b. A verdict in the middle of a 200 stream reaches the account
	// =========================================================================
	t.Run("9b_VerificationInsideAStream", func(t *testing.T) {
		backToAcct1(t)
		const verifyURL = "https://accounts.google.com/v3/signin/continue?flow=midstream"
		mockGoogle.setModelFault("acct1", "gemini-2.5-flash", realAgModelFault{Status: http.StatusOK, ContentType: "text/event-stream",
			RawBody: `data: {"response":{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"half an ans"}]}}]}}` + "\n\n" +
				`data: {"error":{"code":403,"message":"Verify your account to continue","details":[{"reason":"VALIDATION_REQUIRED","metadata":{"validation_url":"` + verifyURL + `"}}]}}` + "\n\n"})
		st, _, body := gwCall(node2, flashPath+":streamGenerateContent?alt=sse", geminiPrompt("verify midway"), geminiHdrs)
		mockGoogle.clearModelFault("acct1", "gemini-2.5-flash")
		if st != http.StatusOK || !strings.Contains(string(body), "half an ans") || !strings.Contains(string(body), "verification_required") {
			t.Fatalf("want the start of the answer and the hub's error event: HTTP %d %s", st, body)
		}
		until(t, "acct1 is disabled for the verification", func() (bool, string) {
			doc := accountOf(t, acct1ID)
			return doc.Get("status").String() == "auto_disabled" && strings.HasPrefix(doc.Get("status_reason").String(), wantReasonVerificationRequired), doc.Raw
		})
		lastFailure(t, api1, acct1ID)
		if iss := issueOf(t, acct1ID); iss.Get("code").String() != "verification_required" || iss.Get("verify_url").String() != verifyURL {
			t.Fatalf("issue of acct1 = %s", iss.Raw)
		}
		if probe := api1.mustOK(http.MethodPost, "/p/antigravity/issue/probe", map[string]any{"account_id": acct1ID}); !probe.Get("restored").Bool() {
			t.Fatalf("the probe did not restore acct1: %s", probe.Raw)
		}
		backToAcct1(t)
		assertAcct1Unharmed(t, "recovered from the verification")
	})

	// =========================================================================
	// 9c. An account whose proxy the hub refuses is out of use until it has one the hub takes
	// =========================================================================
	t.Run("9c_RefusedProxy", func(t *testing.T) {
		nodes := []*codexWireCore{node1, node2}
		ask := func(node int) string {
			_, _, body := gwCall(nodes[node], flashPath+":generateContent", geminiPrompt("refused proxy"), geminiHdrs)
			return answerOf(body)
		}
		testRejectedProxy(t, []*codexWireAPI{api1, api2}, "antigravity", acct1ID, trackingProxy.port, func(node int) {
			before := mockGoogle.callCountFor("acct1")
			if got := ask(node); !strings.Contains(got, "ag-e2e-acct2-") || mockGoogle.callCountFor("acct1") != before {
				t.Errorf("node %d answered %q, %d calls went out for acct1", node+1, got, mockGoogle.callCountFor("acct1")-before)
			}
		}, func(node int) bool { return strings.Contains(ask(node), "ag-e2e-acct1-") })
		api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct1ID), map[string]any{"proxy_id": nil})
		until(t, "the hub dropped acct1's proxy", func() (bool, string) {
			_, acc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote1ID))
			return !acc.Get("data.has_proxy").Bool(), acc.Raw
		})
	})

	// =========================================================================
	// 10. require_proxy holds for agy, block_shared_egress knows the same account
	// =========================================================================
	t.Run("10_ProxyPolicies", func(t *testing.T) {
		backToAcct1(t)
		setAcct2Proxy := func(proxyID any, want bool) {
			t.Helper()
			api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct2ID), map[string]any{"proxy_id": proxyID})
			until(t, "the hub has acct2's proxy setting", func() (bool, string) {
				_, acc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote2ID))
				return acc.Get("data.has_proxy").Bool() == want, acc.Raw
			})
		}
		before := len(agyPrompts(t))
		useHub(t, map[string]any{"upstream_engine": "acp", "require_proxy": true})
		if st, res := hubCall(http.MethodPost, flashPath+":generateContent", ak1, geminiPrompt("no proxy")); st != http.StatusBadGateway || res.Get("error.code").String() != "proxy_error" {
			t.Fatalf("hub call without the required proxy -> HTTP %d %s", st, res.Raw)
		}
		st, _, body := gwCall(node1, flashPath+":generateContent", geminiPrompt("no proxy anywhere"), geminiHdrs)
		if st != http.StatusBadGateway && st != http.StatusServiceUnavailable {
			t.Fatalf("no account has the required proxy -> HTTP %d %s", st, body)
		}
		if got := agyPrompts(t); len(got) != before {
			t.Fatalf("agy ran without the required proxy: %q", got[before:])
		}

		proxyID := api1.mustOK(http.MethodPost, "/proxies", map[string]any{
			"name": "ag-e2e-required-proxy", "protocol": "http", "host": "127.0.0.1", "port": trackingProxy.port,
		}).Get("id").Int()
		setAcct2Proxy(proxyID, true)
		resetAccounts(t)
		until(t, "the proxied acct2 answers", func() (bool, string) {
			st, _, body := gwCall(node1, flashPath+":generateContent", geminiPrompt("proxied acp"), geminiHdrs)
			return st == http.StatusOK && strings.Contains(answerOf(body), "ag-real-acp-channel-ok"), fmt.Sprintf("HTTP %d %s", st, body)
		})
		proxyURL := fmt.Sprintf("http://127.0.0.1:%d", trackingProxy.port)
		for _, line := range agyPrompts(t)[before:] {
			if !strings.HasSuffix(line, fmt.Sprintf("/accounts/%d %s", remote2ID, proxyURL)) {
				t.Fatalf("agy ran for another account or without its proxy: %q", line)
			}
		}
		useHub(t, map[string]any{"upstream_engine": "utls", "require_proxy": false})

		useHub(t, map[string]any{"block_shared_egress": true})
		importTo := func(tag string) (int, gjson.Result) {
			return hubCall(http.MethodPost, "/api/v1/accounts/import", realHub.adminKey, map[string]any{"raw_input": "1//0g_real_e2e_rt_" + tag, "proxy_url": proxyURL})
		}
		if st, res := importTo("acct2"); st != http.StatusOK || res.Get("data.account.id").Int() != remote2ID || res.Get("data.account_api_key").String() != ak2 {
			t.Fatalf("acct2 again through its own proxy -> HTTP %d %s", st, res.Raw)
		}
		if st, res := importTo("acct1"); st != http.StatusConflict || res.Get("error.code").String() != "proxy_shared" {
			t.Fatalf("acct1 through acct2's proxy -> HTTP %d %s", st, res.Raw)
		}
		useHub(t, map[string]any{"block_shared_egress": false})
		setAcct2Proxy(nil, false)
		backToAcct1(t)
	})

	// =========================================================================
	// 11. Verifying a key binds nothing; reauthorization and quota recovery lift their own disables
	// =========================================================================
	t.Run("11_ThinPluginRecoveryLoops", func(t *testing.T) {
		bindingOf := func(id int64) string {
			t.Helper()
			kv := mr.DB(0)
			for _, key := range kv.Keys() {
				if strings.Contains(key, "hub_binding") && strings.HasSuffix(key, fmt.Sprintf(":%d", id)) {
					value, err := kv.Get(key)
					if err != nil {
						t.Fatal(err)
					}
					return value
				}
			}
			t.Fatalf("account %d has no hub_binding", id)
			return ""
		}
		binding := bindingOf(acct1ID)
		if gjson.Get(binding, "remote_account_id").Int() != remote1ID {
			t.Fatalf("acct1 is bound to %s, want hub account %d", binding, remote1ID)
		}
		for _, body := range []map[string]any{{"account_api_key": ak2, "account_id": acct1ID}, {"account_api_key": ak2}} {
			if res := api1.mustOK(http.MethodPost, "/p/antigravity/auth/key/verify", body); res.Get("credentials.remote_account_id").Int() != remote2ID {
				t.Fatalf("key verify = %s", res.Raw)
			}
		}
		if got := bindingOf(acct1ID); got != binding {
			t.Fatalf("verifying another key changed acct1's hub_binding from %s to %s", binding, got)
		}

		disable := func(reason string) {
			t.Helper()
			if st, _, body := gwCall(node1, flashPath+":generateContent", geminiPrompt("disable acct1"), geminiHdrs); st != http.StatusOK || !strings.Contains(answerOf(body), "ag-e2e-acct2-") {
				t.Fatalf("no failover to acct2: HTTP %d %s", st, body)
			}
			if doc := accountOf(t, acct1ID); doc.Get("status").String() != "auto_disabled" || !strings.HasPrefix(doc.Get("status_reason").String(), reason) {
				t.Fatalf("acct1 is not disabled for %q: %s", reason, doc.Raw)
			}
		}
		defer mockGoogle.clearAccountFault("acct1")
		mockGoogle.setAccountFault("acct1", http.StatusForbidden, "application/json",
			`{"error":{"code":403,"message":"Verify your account","details":[{"reason":"VALIDATION_REQUIRED","metadata":{"validation_url":"https://accounts.google.com/v3/signin/continue?flow=reauth"}}]}}`, nil)
		disable(wantReasonVerificationRequired)

		// Neither broken stream may pass for the success that clears what is known about the account.
		keepsThroughBrokenStreams := func(field, want string) {
			t.Helper()
			for _, tc := range brokenStreams {
				mockGoogle.setModelFault("acct1", "gemini-2.5-pro", realAgModelFault{Status: http.StatusOK, ContentType: "text/event-stream", RawBody: tc.body})
				if st, res := hubCall(http.MethodPost, proPath+":streamGenerateContent?alt=sse", ak1, geminiPrompt("broken")); st != tc.status {
					t.Fatalf("%s stream -> HTTP %d %s, want %d", tc.name, st, res.Raw, tc.status)
				}
				if _, acc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remote1ID)); acc.Get("data."+field).String() != want {
					t.Fatalf("%s stream changed %s: %s", tc.name, field, acc.Raw)
				}
			}
			mockGoogle.clearModelFault("acct1", "gemini-2.5-pro")
		}
		keepsThroughBrokenStreams("verify_url", "https://accounts.google.com/v3/signin/continue?flow=reauth")
		mockGoogle.setAccountFault("acct1", http.StatusForbidden, "application/json",
			`{"error":{"code":403,"message":"closed","details":[{"reason":"TOS_VIOLATION"}]}}`, nil)
		if st, res := hubCall(http.MethodPost, flashPath+":generateContent", ak1, geminiPrompt("ban")); st != http.StatusForbidden {
			t.Fatalf("banned hub call -> HTTP %d %s", st, res.Raw)
		}
		keepsThroughBrokenStreams("ban_code", "TOS_VIOLATION")

		mockGoogle.clearAccountFault("acct1")
		again := api1.mustOK(http.MethodPost, "/p/antigravity/auth/token/import", map[string]any{"account_id": acct1ID, "raw_input": "1//0g_real_e2e_rt_acct1"})
		if again.Get("credentials.account_api_key").String() != ak1 || again.Get("account.status").String() != "active" {
			t.Fatalf("reauthorization of acct1 = %s", again.Raw)
		}
		assertAcct1Unharmed(t, "reauthorization in place")
		backToAcct1(t)

		mockGoogle.setAccountFault("acct1", http.StatusTooManyRequests, "application/json",
			`{"error":{"code":429,"message":"Individual quota reached","details":[{"reason":"ACCOUNT_QUOTA_EXHAUSTED"}]}}`, map[string]string{"Retry-After": "3600"})
		disable(wantReasonAccountQuota)
		mockGoogle.clearAccountFault("acct1")
		for _, step := range []struct {
			usedUp bool
			want   string
		}{{true, "auto_disabled"}, {false, "active"}} {
			mockGoogle.setQuotaUsedUp("acct1", step.usedUp)
			quota := api2.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota?force=true", acct1ID), nil)
			if doc := accountOf(t, acct1ID); doc.Get("status").String() != step.want {
				t.Fatalf("after a quota query with the 5h window used up=%v acct1 is %s, want %s (quota %s)", step.usedUp, doc.Get("status"), step.want, quota.Raw)
			}
		}
		backToAcct1(t)
	})
}
