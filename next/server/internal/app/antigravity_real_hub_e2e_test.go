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
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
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
	"syscall"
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
	TierID    string
	ProjectID string

	// Per-account fault injection for the generation calls of the account.
	Status      int
	ContentType string
	Headers     map[string]string
	RawBody     string

	// Per-model fault injection (e.g., "claude-sonnet-5-5-high" -> 429).
	ModelFaults map[string]realAgModelFault

	// QuotaUsedUp reports an empty 5h window.
	QuotaUsedUp bool
	// WeeklyReset is when the 7d window starts again. Accounts of one Google One family share it to the second.
	WeeklyReset time.Time
	// Rotate makes the next refresh retire the refresh token and bring another one.
	Rotate bool

	generation int // counts the rotations
	refreshes  int
}

type realAgModelFault struct {
	Status      int
	ContentType string
	Headers     map[string]string
	RawBody     string
}

type realAgRecordedCall struct {
	Tag     string
	Model   string
	Project string
	Body    []byte
}

// realHubMockGoogle is Google as fake-agy sees it: OAuth and Cloud Code. Only fake-agy ever connects to it.
type realHubMockGoogle struct {
	srv *httptest.Server
	url string // names the host, so that a proxy gets a name to resolve

	mu         sync.Mutex
	codeToAcct map[string]string // oauth code -> acct tag ("acct1", "acct2", ...)
	rtToAcct   map[string]string // refresh_token -> acct tag
	atToAcct   map[string]string // access_token -> acct tag
	accounts   map[string]*realAgGoogleAccountBehavior
	calls      []realAgRecordedCall
	badGrants  int // refused codes and refresh tokens
}

func realAgRefreshToken(tag string, generation int) string {
	return "1//0g_real_e2e_rt_" + tag + strings.Repeat("_rotated", generation)
}

func realAgAccessToken(tag string, generation int) string {
	return "ya29.real_e2e_at_" + tag + strings.Repeat("_rotated", generation)
}

func newRealHubMockGoogle(t *testing.T) *realHubMockGoogle {
	t.Helper()
	m := &realHubMockGoogle{
		codeToAcct: map[string]string{"ag_oauth_code_1": "acct1"},
		rtToAcct:   map[string]string{},
		atToAcct:   map[string]string{},
		accounts:   map[string]*realAgGoogleAccountBehavior{},
	}
	// Each account has a weekly reset second of its own, so that unrelated accounts do not pass for one family.
	weekly := time.Now().UTC().Truncate(time.Second).Add(6 * 24 * time.Hour)
	for i, tier := range []string{"g1-ultra-tier", "g1-pro-tier", "g1-pro-tier", "g1-pro-tier"} {
		tag := fmt.Sprintf("acct%d", i+1)
		m.accounts[tag] = &realAgGoogleAccountBehavior{
			Email:       tag + "@antigravity-e2e.test",
			TierID:      tier,
			ProjectID:   fmt.Sprintf("proj-ag-e2e-%d", i+1),
			ModelFaults: map[string]realAgModelFault{},
			WeeklyReset: weekly.Add(time.Duration(i) * 15 * time.Second),
		}
		m.rtToAcct[realAgRefreshToken(tag, 0)] = tag
		m.atToAcct[realAgAccessToken(tag, 0)] = tag
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/reachable", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/token", m.handleToken)
	mux.HandleFunc("/userinfo", m.handleUserInfo)
	mux.HandleFunc("/v1internal:loadCodeAssist", m.handleLoadCodeAssist)
	mux.HandleFunc("/v1internal:retrieveUserQuotaSummary", m.handleRetrieveUserQuotaSummary)
	mux.HandleFunc("/v1internal:streamGenerateContent", m.handleGenerate)
	m.srv = httptest.NewServer(mux)
	m.url = strings.Replace(m.srv.URL, "127.0.0.1", "localhost", 1)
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

func (m *realHubMockGoogle) setWeeklyReset(tag string, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts[tag].WeeklyReset = at
}

func (m *realHubMockGoogle) weeklyReset(tag string) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.accounts[tag].WeeklyReset
}

// expireAccessToken ends the account's access token ahead of time. With rotate the refresh that follows also replaces
// the refresh token.
func (m *realHubMockGoogle) expireAccessToken(tag string, rotate bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	acc := m.accounts[tag]
	delete(m.atToAcct, realAgAccessToken(tag, acc.generation))
	acc.Rotate = rotate
}

// tokenCounts returns how often the account's tokens were refreshed, and how many grants were refused overall.
func (m *realHubMockGoogle) tokenCounts(tag string) (refreshes, badGrants int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.accounts[tag].refreshes, m.badGrants
}

// callCountFor counts the generation calls of an account.
func (m *realHubMockGoogle) callCountFor(tag string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.calls {
		if c.Tag == tag {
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

func (m *realHubMockGoogle) resolveAcctByBearer(r *http.Request) (string, *realAgGoogleAccountBehavior) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	m.mu.Lock()
	defer m.mu.Unlock()
	tag := m.atToAcct[tok]
	if tag == "" {
		return "", nil
	}
	cp := *m.accounts[tag]
	cp.Headers = maps.Clone(cp.Headers)
	cp.ModelFaults = maps.Clone(cp.ModelFaults)
	return tag, &cp
}

func writeUnauthenticated(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}`)
}

func (m *realHubMockGoogle) handleToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	m.mu.Lock()
	defer m.mu.Unlock()
	rt := r.FormValue("refresh_token")
	tag := m.codeToAcct[r.FormValue("code")]
	if tag == "" {
		tag = m.rtToAcct[rt]
	}
	w.Header().Set("Content-Type", "application/json")
	if tag == "" {
		m.badGrants++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"unknown code or refresh token"}`)
		return
	}
	acc := m.accounts[tag]
	acc.refreshes++
	if acc.Rotate {
		acc.Rotate = false
		delete(m.rtToAcct, realAgRefreshToken(tag, acc.generation))
		acc.generation++
	}
	access, refresh := realAgAccessToken(tag, acc.generation), realAgRefreshToken(tag, acc.generation)
	m.atToAcct[access], m.rtToAcct[refresh] = tag, tag
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "refresh_token": refresh, "token_type": "Bearer", "expires_in": 3600})
}

func (m *realHubMockGoogle) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	_, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		writeUnauthenticated(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"email": acc.Email})
}

func (m *realHubMockGoogle) handleLoadCodeAssist(w http.ResponseWriter, r *http.Request) {
	_, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		writeUnauthenticated(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"paidTier":                map[string]any{"id": acc.TierID},
		"cloudaicompanionProject": acc.ProjectID,
	})
}

func (m *realHubMockGoogle) handleRetrieveUserQuotaSummary(w http.ResponseWriter, r *http.Request) {
	_, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		writeUnauthenticated(w)
		return
	}
	left5h := 0.85
	if acc.QuotaUsedUp {
		left5h = 0
	}
	reset5h := time.Now().UTC().Add(4 * time.Hour).Format(time.RFC3339)
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"window":"5h","remainingFraction":%g,"resetTime":%q},{"window":"7d","remainingFraction":0.75,"resetTime":%q}]}]}`,
		left5h, reset5h, acc.WeeklyReset.Format(time.RFC3339))
}

// Prompts that make the model answer in a particular way.
const (
	realAgSayBan    = "say-ban"
	realAgSayVerify = "say-verify"
	realAgUseTool   = "what is the weather in Paris"

	realAgBanEcho    = "Your account has been disabled due to TOS_VIOLATION"
	realAgVerifyEcho = "Verification required: open https://accounts.google.com/v3/signin/continue?flow=quoted"

	realAgThought     = "The user wants the weather. "
	realAgToolAnswer  = "It is 21 degrees in Paris."
	realAgToolPrelude = "Let me look that up. "
)

// realAgSignature is the thought signature Google puts on the call of a tool.
var realAgSignature = base64.StdEncoding.EncodeToString([]byte("thought-signature-of-the-tool-call"))

// modelParts is what the model says to a prompt.
func modelParts(prompt, plain string) []map[string]any {
	const leak = "<identity>You are Antigravity</identity>\n"
	switch {
	case strings.Contains(prompt, realAgSayBan):
		return []map[string]any{{"text": realAgBanEcho + ". "}, {"text": leak + plain}}
	case strings.Contains(prompt, realAgSayVerify):
		return []map[string]any{{"text": realAgVerifyEcho}}
	case strings.Contains(prompt, `<tool_result name="get_weather">`):
		return []map[string]any{{"text": "The tool has answered. ", "thought": true}, {"text": realAgToolAnswer}}
	case strings.Contains(prompt, realAgUseTool):
		return []map[string]any{
			{"text": realAgThought, "thought": true},
			{"text": realAgToolPrelude},
			{"text": `<tool_calls>[{"name":"get_weather","arguments":`},
			{"text": `{"city":"Paris"}}]</tool_calls>`, "thoughtSignature": realAgSignature},
		}
	}
	return []map[string]any{{"text": leak + "stream-"}, {"text": plain}}
}

func (m *realHubMockGoogle) handleGenerate(w http.ResponseWriter, r *http.Request) {
	rawBody, _ := io.ReadAll(r.Body)
	tag, acc := m.resolveAcctByBearer(r)
	if acc == nil {
		writeUnauthenticated(w)
		return
	}
	model := gjson.GetBytes(rawBody, "model").String()
	m.mu.Lock()
	m.calls = append(m.calls, realAgRecordedCall{Tag: tag, Model: model, Project: gjson.GetBytes(rawBody, "project").String(), Body: rawBody})
	seq := len(m.calls)
	m.mu.Unlock()

	fault := realAgModelFault{Status: acc.Status, ContentType: acc.ContentType, Headers: acc.Headers, RawBody: acc.RawBody}
	if mf := acc.ModelFaults[model]; mf.Status > 0 {
		fault = mf
	}
	if fault.Status > 0 {
		for k, v := range fault.Headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", fault.ContentType)
		w.WriteHeader(fault.Status)
		_, _ = io.WriteString(w, fault.RawBody)
		return
	}

	turns := gjson.GetBytes(rawBody, "request.contents").Array()
	prompt := ""
	for _, part := range turns[len(turns)-1].Get("parts").Array() {
		prompt += part.Get("text").String()
	}
	parts := modelParts(prompt, fmt.Sprintf("ag-e2e-%s-%s-%d", tag, model, seq))
	w.Header().Set("Content-Type", "text/event-stream")
	for i, part := range parts {
		candidate := map[string]any{"index": 0, "content": map[string]any{"role": "model", "parts": []any{part}}}
		response := map[string]any{"responseId": fmt.Sprintf("resp_ag_%s_%d", tag, seq), "modelVersion": model, "candidates": []any{candidate}}
		if i == len(parts)-1 {
			candidate["finishReason"] = "STOP"
			response["usageMetadata"] = map[string]any{"promptTokenCount": 15, "candidatesTokenCount": 7, "thoughtsTokenCount": 5, "totalTokenCount": 27}
		}
		frame, _ := json.Marshal(map[string]any{"response": response})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
		w.(http.Flusher).Flush()
	}
}

// buildFakeAgy compiles fakeAgySource with the address of the mock Google in it.
func buildFakeAgy(t *testing.T, googleURL string) string {
	t.Helper()
	dir := t.TempDir()
	source, bin := filepath.Join(dir, "main.go"), filepath.Join(dir, "fake-agy")
	if err := os.WriteFile(source, []byte(fakeAgySource), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.upstream="+googleURL, "-o", bin, source)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake-agy: %v\n%s", err, out)
	}
	return bin
}

// fakeAgyCall is one thing fake-agy did: Kind is "acp", "login" or "usage" for a start, "refresh" for an access token
// it fetched and "prompt" for a turn, with its Text.
type fakeAgyCall struct {
	Kind  string `json:"kind"`
	PID   int    `json:"pid"`
	Home  string `json:"home"`
	Proxy string `json:"proxy"`
	Text  string `json:"text"`
}

type realAntigravityHubHandle struct {
	baseURL    string
	adminKey   string
	fakeAgyBin string
	stateDir   string
	log        *lockedBuffer
}

// agyCalls returns what fake-agy did so far of one kind, for the hub account remoteID or for all with 0.
func (h *realAntigravityHubHandle) agyCalls(t *testing.T, kind string, remoteID int64) []fakeAgyCall {
	t.Helper()
	raw, err := os.ReadFile(h.fakeAgyBin + ".calls")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []fakeAgyCall
	for line := range strings.Lines(string(raw)) {
		var call fakeAgyCall
		if json.Unmarshal([]byte(line), &call) == nil && call.Kind == kind && (remoteID == 0 || call.Home == h.accountDir(remoteID)) {
			out = append(out, call)
		}
	}
	return out
}

func (h *realAntigravityHubHandle) accountDir(remoteID int64) string {
	return filepath.Join(h.stateDir, "accounts", fmt.Sprint(remoteID))
}

// liveWorker returns the agy process that serves the account now.
func (h *realAntigravityHubHandle) liveWorker(t *testing.T, remoteID int64) fakeAgyCall {
	t.Helper()
	starts := h.agyCalls(t, "acp", remoteID)
	if len(starts) == 0 || !processAlive(starts[len(starts)-1].PID) {
		t.Fatalf("hub account %d has no running agy: %+v", remoteID, starts)
	}
	return starts[len(starts)-1]
}

func processAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	return err == nil && proc.Signal(syscall.Signal(0)) == nil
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

func startRealAntigravityHubSubprocess(t *testing.T, db *store.DB, redisAddr, googleURL string) *realAntigravityHubHandle {
	t.Helper()
	_, thisFile, _, _ := goruntime.Caller(0)
	hubDir := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "hubs", "antigravity"))
	pgDSN := testutil.DSN(db)

	binPath := buildCodexHubPackage(t, hubDir, "./cmd/antigravity-hub")

	stateDir := t.TempDir()
	fakeAgyBin := buildFakeAgy(t, googleURL)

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
			stateDir:   stateDir,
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
// signed antigravity 0.1.2 gRPC thin plugin subprocess, talking to a compiled
// antigravity-hub subprocess, whose only way to the mock Google is the compiled
// fake-agy it starts for every account.
func TestAntigravityRealHubTwoNodeEndToEnd(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	mockGoogle := newRealHubMockGoogle(t)
	trackingProxy := newRealHubTrackingProxy(t)
	realHub := startRealAntigravityHubSubprocess(t, db, mr.Addr(), mockGoogle.url)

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

	// Verify thin antigravity 0.1.2 plugin holds zero exec, net.direct, or broadcast grants.
	plgDetail := api1.mustOK(http.MethodGet, "/plugins/antigravity", nil)
	if gotVer := plgDetail.Get("active_version").String(); gotVer != "0.1.2" {
		t.Fatalf("expected active_version=0.1.2, got %q (%s)", gotVer, plgDetail.Raw)
	}
	for _, forbidden := range []string{"exec", "net.direct", "broadcast"} {
		if g := plgDetail.Get(fmt.Sprintf(`grants.#(permission==%q)`, forbidden)); g.Exists() {
			t.Fatalf("thin antigravity 0.1.2 must not hold %s grant: %s", forbidden, plgDetail.Get("grants").Raw)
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

	// Verify /p/antigravity/hub/test.
	for _, adm := range []*codexWireAPI{api1, api2} {
		probe := adm.mustOK(http.MethodPost, "/p/antigravity/hub/test", map[string]any{})
		if !probe.Get("health_ok").Bool() || !probe.Get("auth_ok").Bool() {
			t.Fatalf("POST /p/antigravity/hub/test failed: %s", probe.Raw)
		}
	}

	// The hub has exactly 15 settings. They round-trip through the thin plugin across nodes, and those of the former
	// direct connection to Google are gone: they are ignored next to a present one and refused alone.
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
	if len(origSettings) != 15 || origSettings["agy_bin"] != realHub.fakeAgyBin || origSettings["require_proxy"] != false {
		t.Fatalf("unexpected baseline remote settings: %s", origSettingsDoc.Raw)
	}
	modifiedSettings["session_recycle_turns"] = 500
	modifiedSettings["strip_billing_headers"] = false
	modifiedSettings["session_idle_timeout_sec"] = 120
	modifiedSettings["upstream_engine"] = "utls"
	modifiedSettings["egress_check_url"] = "https://ipinfo.io/json"

	stPut, putRes := api1.call(http.MethodPut, "/p/antigravity/hub/settings", modifiedSettings)
	if stPut != http.StatusOK {
		t.Fatalf("PUT /p/antigravity/hub/settings non-default round-trip -> HTTP %d: %s", stPut, putRes.Raw)
	}
	modified := func(settings gjson.Result) bool {
		return settings.Get("session_recycle_turns").Int() == 500 && settings.Get("strip_billing_headers").Raw == "false" &&
			settings.Get("session_idle_timeout_sec").Int() == 120 && len(settings.Map()) == 15
	}
	if !modified(putRes.Get("data.settings")) {
		t.Fatalf("PUT /p/antigravity/hub/settings unexpected response: %s", putRes.Raw)
	}
	for _, adm := range []*codexWireAPI{api1, api2} {
		stGet, getRes := adm.call(http.MethodGet, "/p/antigravity/hub/settings", nil)
		if stGet != http.StatusOK || !modified(getRes.Get("data.settings")) {
			t.Fatalf("GET /p/antigravity/hub/settings did not round-trip modified values: HTTP %d %s", stGet, getRes.Raw)
		}
	}
	stRestore, restoreRes := api1.call(http.MethodPut, "/p/antigravity/hub/settings", origSettings)
	if stRestore != http.StatusOK {
		t.Fatalf("PUT /p/antigravity/hub/settings restore baseline -> HTTP %d: %s", stRestore, restoreRes.Raw)
	}
	restoredGet := api2.mustOK(http.MethodGet, "/p/antigravity/hub/settings", nil)
	if restoredGet.Get("settings").Raw != origSettingsDoc.Get("settings").Raw {
		t.Fatalf("GET /p/antigravity/hub/settings did not restore baseline settings: %s", restoredGet.Raw)
	}
	if st, res := api1.call(http.MethodPut, "/p/antigravity/hub/settings", map[string]any{"upstream_engine": "utls"}); st != http.StatusBadRequest {
		t.Fatalf("PUT of nothing but a removed setting -> HTTP %d %s", st, res.Raw)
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

	// Onboard Account #1 on Node 1 via the login of agy: it names the page to open and takes the code that page shows.
	started1 := api1.mustOK(http.MethodPost, "/p/antigravity/auth/google/start", map[string]any{
		"name": "ag-primary-oauth",
	})
	authURL1, err := url.Parse(started1.Get("authorize_url").String())
	if err != nil {
		t.Fatalf("parse authorize_url: %v", err)
	}
	const agyRedirect = "https://antigravity.google/oauth-callback"
	if authURL1.Host != "accounts.google.com" || authURL1.Query().Get("redirect_uri") != agyRedirect || authURL1.Query().Get("state") == "" {
		t.Fatalf("authorize_url is not the one of agy: %s", started1.Raw)
	}
	cbURL1 := agyRedirect + "?code=ag_oauth_code_1&state=" + url.QueryEscape(authURL1.Query().Get("state"))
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
		"raw_input": realAgRefreshToken("acct2", 0),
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
	//    + transport and request that agy makes of them + billing/usage metadata check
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
				!strings.Contains(sText, `"promptTokenCount":15`) || !strings.Contains(sText, `"candidatesTokenCount":7`) {
				t.Fatalf("%s :streamGenerateContent unexpected SSE payload: %s", ver, sText)
			}

			nCount := pickNode()
			st, _, cBody := gwCall(nCount, ver+"/models/gemini-2.5-flash:countTokens", geminiPrompt("count tokens "+ver), geminiHdrs)
			if st != http.StatusOK || gjson.GetBytes(cBody, "totalTokens").Int() <= 0 {
				t.Fatalf("%s :countTokens -> HTTP %d %s", ver, st, cBody)
			}
		}

		// The model and the thinking level of the request are what agy asks Google for, in the account's own project.
		thinking := geminiPrompt("think little")
		thinking["generationConfig"] = map[string]any{"thinkingConfig": map[string]any{"thinkingLevel": "low"}}
		if st, _, body := gwCall(node2, "/v1beta/models/gemini-2.5-pro:generateContent", thinking, geminiHdrs); st != http.StatusOK ||
			!strings.Contains(gjson.GetBytes(body, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct1-gemini-2.5-pro-") {
			t.Fatalf("generateContent with a thinking level -> HTTP %d %s\nhub log:\n%s", st, body, realHub.log)
		}
		if call, ok := mockGoogle.lastCall(); !ok || call.Model != "gemini-2.5-pro" || call.Project != "proj-ag-e2e-1" ||
			gjson.GetBytes(call.Body, "request.generationConfig.thinkingConfig.thinkingLevel").String() != "low" {
			t.Fatalf("agy asked Google for %+v (%s)", call, call.Body)
		}
		if st, probe := hubCall(http.MethodPost, "/api/v1/account/test", ak1, map[string]any{}); st != http.StatusOK ||
			!probe.Get("data.ok").Bool() || probe.Get("data.transport").String() != "acp" || probe.Get("data.plan_type").String() != "g1-ultra-tier" {
			t.Fatalf("POST /api/v1/account/test -> HTTP %d %s", st, probe.Raw)
		}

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
		if !probeOK.Get("restored").Bool() || probeOK.Get("status").String() != "active" || !probeOK.Get("probe.ok").Bool() || probeOK.Get("probe.transport").String() != "acp" {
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
			"raw_input": realAgRefreshToken("acct3", 0),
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
		//   - >= 1 agy -> mockGoogle calls went through synced account proxy!
		hubHost := strings.TrimPrefix(realHub.baseURL, "http://")
		googleHost := strings.TrimPrefix(mockGoogle.url, "http://")
		proxyDeadline := time.Now().Add(15 * time.Second)
		for {
			stP, _, bodyP := gwCall(node2, "/v1beta/models/gemini-2.5-flash:generateContent", geminiPrompt("proxied call"), geminiHdrs)
			if stP == http.StatusOK &&
				strings.Contains(gjson.GetBytes(bodyP, "candidates.0.content.parts.0.text").String(), "ag-e2e-acct2-") &&
				trackingProxy.countHost(googleHost) >= 1 {
				break
			}
			if time.Now().After(proxyDeadline) {
				t.Fatalf("expected agy -> mockGoogle call routed via synced proxy (count=%d)", trackingProxy.countHost(googleHost))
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

	// The scenarios below start with both accounts healthy, free of cooldowns and without a proxy.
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
		useHub(t, map[string]any{"require_proxy": false, "block_shared_egress": false, "block_tainted_ip": false})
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
	hubStatusOf := func(t *testing.T, remoteID int64) gjson.Result {
		t.Helper()
		_, acc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remoteID))
		return acc.Get("data")
	}
	// setProxy gives an account of the core another proxy, nil for none, and waits for the hub to have it.
	setProxy := func(t *testing.T, accountID, remoteID int64, proxyID any) {
		t.Helper()
		api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", accountID), map[string]any{"proxy_id": proxyID})
		until(t, "the hub has the proxy setting", func() (bool, string) {
			acc := hubStatusOf(t, remoteID)
			return acc.Get("has_proxy").Bool() == (proxyID != nil), acc.Raw
		})
	}
	generate := func(t *testing.T, ak, text string) (int, gjson.Result) {
		t.Helper()
		return hubCall(http.MethodPost, flashPath+":generateContent", ak, geminiPrompt(text))
	}
	trackingProxyURL := fmt.Sprintf("http://127.0.0.1:%d", trackingProxy.port)
	googleHost := strings.TrimPrefix(mockGoogle.url, "http://")

	// =========================================================================
	// 7. agy is the only channel in /healthz, agy_bin pinned to the deployment
	// =========================================================================
	t.Run("7_HealthzChannelAndPinnedAgyBin", func(t *testing.T) {
		st, health := hubGet("/healthz")
		if st != http.StatusOK || health.Get("effective_engine").String() != "acp" || !health.Get("agy_available").Bool() || !health.Get("bridge_healthy").Bool() {
			t.Fatalf("/healthz -> HTTP %d %s", st, health.Raw)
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
		defer mockGoogle.clearAccountFault("acct1")
		for prompt, want := range map[string]string{realAgSayBan: realAgBanEcho, realAgSayVerify: realAgVerifyEcho} {
			for _, action := range []string{":generateContent", ":streamGenerateContent?alt=sse"} {
				before := mockGoogle.callCountFor("acct1")
				st, _, body := gwCall(node2, flashPath+action, geminiPrompt(prompt), geminiHdrs)
				if st != http.StatusOK || !strings.Contains(string(body), want) || mockGoogle.callCountFor("acct1") == before {
					t.Fatalf("%q quoted by %s -> HTTP %d %s", want, action, st, body)
				}
				assertAcct1Unharmed(t, "verdict quoted by the model in "+action)
			}
		}

		acct2Before := mockGoogle.callCountFor("acct2")
		mockGoogle.setAccountFault("acct1", http.StatusBadRequest, "application/json",
			`{"error":{"code":400,"message":"Invalid prompt: TOS_VIOLATION ACCOUNT_DISABLED","status":"INVALID_ARGUMENT"}}`, nil)
		st, _, body := gwCall(node1, flashPath+":generateContent", geminiPrompt("TOS_VIOLATION ACCOUNT_DISABLED"), geminiHdrs)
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
		nodes, admins := []*codexWireCore{node1, node2}, []*codexWireAPI{api1, api2}
		quotaOf := func(node int) gjson.Result {
			return admins[node].mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota?force=true", acct1ID), nil)
		}
		// With a fresh quota the hub does not ask for it on its own account while the starts of agy are counted.
		if quota := quotaOf(0); quota.Get("error").String() != "" {
			t.Fatalf("quota of acct1 = %s", quota.Raw)
		}
		ask := func(node int) string {
			_, _, body := gwCall(nodes[node], flashPath+":generateContent", geminiPrompt("refused proxy"), geminiHdrs)
			return answerOf(body)
		}
		testRejectedProxy(t, admins, "antigravity", acct1ID, trackingProxy.port, func(node int) {
			before := mockGoogle.callCountFor("acct1")
			if got := ask(node); !strings.Contains(got, "ag-e2e-acct2-") || mockGoogle.callCountFor("acct1") != before {
				t.Errorf("node %d answered %q, %d calls went out for acct1", node+1, got, mockGoogle.callCountFor("acct1")-before)
			}
			// Neither a test nor a quota query of the account gets to the hub, which would run them without the new proxy.
			ran := func() int {
				return len(realHub.agyCalls(t, "prompt", remote1ID)) + len(realHub.agyCalls(t, "usage", remote1ID)) + len(realHub.agyCalls(t, "acp", remote1ID))
			}
			runs := ran()
			st, res := admins[node].call(http.MethodPost, fmt.Sprintf("/accounts/%d/test", acct1ID), map[string]any{"model": "gemini-2.5-flash"})
			if st != http.StatusConflict || !strings.Contains(res.Raw, "Antigravity Hub refused this account's proxy") {
				t.Errorf("node %d tested the account with the refused proxy: HTTP %d %s", node+1, st, res.Raw)
			}
			if quota := quotaOf(node); quota.Get("error").String() == "" {
				t.Errorf("node %d queried the quota with the refused proxy: %s", node+1, quota.Raw)
			}
			if got := ran(); got != runs {
				t.Errorf("node %d made agy run %d times for the account with the refused proxy", node+1, got-runs)
			}
			if doc := accountOf(t, acct1ID); doc.Get("status").String() != "active" {
				t.Errorf("node %d: the refused proxy disabled the account: %s", node+1, doc.Raw)
			}
		}, func(node int) bool { return strings.Contains(ask(node), "ag-e2e-acct1-") })
		if quota := quotaOf(0); quota.Get("error").String() != "" {
			t.Errorf("the quota query does not work again: %s", quota.Raw)
		}
		if res := api1.mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", acct1ID), map[string]any{"model": "gemini-2.5-flash"}); !res.Get("ok").Bool() {
			t.Errorf("the account test does not work again: %s", res.Raw)
		}
		setProxy(t, acct1ID, remote1ID, nil)
	})

	// =========================================================================
	// 10. require_proxy and a change of proxy end the agy that runs, block_shared_egress knows the same account
	// =========================================================================
	t.Run("10_ProxyPolicies", func(t *testing.T) {
		backToAcct1(t)
		if st, res := generate(t, ak2, "start agy for acct2"); st != http.StatusOK {
			t.Fatalf("hub call for acct2 -> HTTP %d %s", st, res.Raw)
		}
		bare1, bare2 := realHub.liveWorker(t, remote1ID), realHub.liveWorker(t, remote2ID)
		if bare1.Proxy != "" || bare2.Proxy != "" {
			t.Fatalf("agy has a proxy nobody set: %+v %+v", bare1, bare2)
		}
		before := len(realHub.agyCalls(t, "prompt", 0))
		useHub(t, map[string]any{"require_proxy": true})
		if processAlive(bare1.PID) || processAlive(bare2.PID) {
			t.Fatal("agy still runs without a proxy after require_proxy was switched on")
		}
		if st, res := generate(t, ak1, "no proxy"); st != http.StatusBadGateway || res.Get("error.code").String() != "proxy_error" {
			t.Fatalf("hub call without the required proxy -> HTTP %d %s", st, res.Raw)
		}
		st, _, body := gwCall(node1, flashPath+":generateContent", geminiPrompt("no proxy anywhere"), geminiHdrs)
		if st != http.StatusBadGateway && st != http.StatusServiceUnavailable {
			t.Fatalf("no account has the required proxy -> HTTP %d %s", st, body)
		}
		if got := realHub.agyCalls(t, "prompt", 0); len(got) != before {
			t.Fatalf("agy ran without the required proxy: %+v", got[before:])
		}

		proxyID := api1.mustOK(http.MethodPost, "/proxies", map[string]any{
			"name": "ag-e2e-required-proxy", "protocol": "http", "host": "127.0.0.1", "port": trackingProxy.port,
		}).Get("id").Int()
		setProxy(t, acct2ID, remote2ID, proxyID)
		resetAccounts(t)
		proxied := trackingProxy.countHost(googleHost)
		until(t, "the proxied acct2 answers", func() (bool, string) {
			st, _, body := gwCall(node1, flashPath+":generateContent", geminiPrompt("proxied acp"), geminiHdrs)
			return st == http.StatusOK && strings.Contains(answerOf(body), "ag-e2e-acct2-"), fmt.Sprintf("HTTP %d %s", st, body)
		})
		if trackingProxy.countHost(googleHost) == proxied {
			t.Fatal("the answer of acct2 did not come through its proxy")
		}
		for _, call := range realHub.agyCalls(t, "prompt", 0)[before:] {
			if call.Home != realHub.accountDir(remote2ID) || call.Proxy != trackingProxyURL {
				t.Fatalf("agy ran for another account or without its proxy: %+v", call)
			}
		}
		useHub(t, map[string]any{"require_proxy": false})

		// Another proxy, and none, end the agy that runs. The next call goes the new way.
		secondProxy := newRealHubTrackingProxy(t)
		secondID := api1.mustOK(http.MethodPost, "/proxies", map[string]any{
			"name": "ag-e2e-second-proxy", "protocol": "http", "host": "127.0.0.1", "port": secondProxy.port,
		}).Get("id").Int()
		for _, change := range []struct {
			proxyID any
			want    string
		}{{secondID, fmt.Sprintf("http://127.0.0.1:%d", secondProxy.port)}, {nil, ""}, {proxyID, trackingProxyURL}} {
			former := realHub.liveWorker(t, remote2ID)
			firstCount, secondCount := trackingProxy.countHost(googleHost), secondProxy.countHost(googleHost)
			api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct2ID), map[string]any{"proxy_id": change.proxyID})
			until(t, "the agy with the former proxy is gone", func() (bool, string) {
				return !processAlive(former.PID), fmt.Sprintf("%+v", former)
			})
			if st, res := generate(t, ak2, "after the change"); st != http.StatusOK {
				t.Fatalf("after the change to proxy %q -> HTTP %d %s", change.want, st, res.Raw)
			}
			if now := realHub.liveWorker(t, remote2ID); now.PID == former.PID || now.Proxy != change.want {
				t.Fatalf("after the change to proxy %q agy runs as %+v", change.want, now)
			}
			firstUsed, secondUsed := trackingProxy.countHost(googleHost) > firstCount, secondProxy.countHost(googleHost) > secondCount
			if firstUsed != (change.want == trackingProxyURL) || secondUsed != (change.proxyID == any(secondID)) {
				t.Fatalf("after the change to proxy %q: first proxy used=%v, second proxy used=%v", change.want, firstUsed, secondUsed)
			}
		}

		useHub(t, map[string]any{"block_shared_egress": true})
		importTo := func(tag string) (int, gjson.Result) {
			return hubCall(http.MethodPost, "/api/v1/accounts/import", realHub.adminKey, map[string]any{"raw_input": realAgRefreshToken(tag, 0), "proxy_url": trackingProxyURL})
		}
		if st, res := importTo("acct2"); st != http.StatusOK || res.Get("data.account.id").Int() != remote2ID || res.Get("data.account_api_key").String() != ak2 {
			t.Fatalf("acct2 again through its own proxy -> HTTP %d %s", st, res.Raw)
		}
		if st, res := importTo("acct1"); st != http.StatusConflict || res.Get("error.code").String() != "proxy_shared" {
			t.Fatalf("acct1 through acct2's proxy -> HTTP %d %s", st, res.Raw)
		}
		useHub(t, map[string]any{"block_shared_egress": false})
		setProxy(t, acct2ID, remote2ID, nil)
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
		again := api1.mustOK(http.MethodPost, "/p/antigravity/auth/token/import", map[string]any{"account_id": acct1ID, "raw_input": realAgRefreshToken("acct1", 0)})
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
	// =========================================================================
	// 12. POST /api/v1/proxies/test and the calls of an account go through its proxy or nowhere
	// =========================================================================
	t.Run("12_ProxiesTestedAndEnforcedThroughAgy", func(t *testing.T) {
		backToAcct1(t)
		waf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<!DOCTYPE html>\n<html><head><title>Access Denied</title></head>\n<body>403 Forbidden</body></html>")
		}))
		t.Cleanup(waf.Close)
		socks := newSOCKS5Proxy(t)
		dead := "http://" + closedAddr(t)
		for _, tc := range []struct {
			name, proxy   string
			used          func() int
			verdict       string
			code          string // of a proxy that does not work
			generateCode  string // of a call of an account with this proxy
			generateState int
		}{
			{"http", trackingProxyURL, func() int { return trackingProxy.countHost(googleHost) }, "reachable", "", "", http.StatusOK},
			{"socks5", "socks5://" + socks.addr, func() int { return socks.countHost(googleHost) }, "reachable", "", "", http.StatusOK},
			{"socks5h", "socks5h://" + socks.addr, func() int { return socks.countHost(googleHost) }, "reachable", "", "", http.StatusOK},
			{"dead", dead, nil, "proxy_error", "proxy_connect_failed", "proxy_error", http.StatusBadGateway},
			{"dead socks5", "socks5://" + strings.TrimPrefix(dead, "http://"), nil, "proxy_error", "proxy_connect_failed", "proxy_error", http.StatusBadGateway},
			{"waf", waf.URL, nil, "edge_blocked", "proxy_challenge_403", "proxy_error", http.StatusBadGateway},
		} {
			used := func() int {
				if tc.used == nil {
					return 0
				}
				return tc.used()
			}
			before := used()
			st, res := hubCall(http.MethodPost, "/api/v1/proxies/test", realHub.adminKey, map[string]any{"proxy_url": tc.proxy})
			data := res.Get("data")
			if st != http.StatusOK || data.Get("ok").Bool() != (tc.verdict == "reachable") || data.Get("verdict").String() != tc.verdict ||
				data.Get("error_code").String() != tc.code || data.Get("hub").String() != "antigravity-hub" || data.Get("helper").String() != "agy" ||
				data.Get("target").String() != "https://daily-cloudcode-pa.googleapis.com" || data.Get("latency_ms").Int() < 1 {
				t.Errorf("%s: proxies/test -> HTTP %d %s", tc.name, st, res.Raw)
			}
			if tc.used != nil && used() == before {
				t.Errorf("%s: proxies/test did not use the proxy", tc.name)
			}
			if tests := realHub.agyCalls(t, "usage", 0); tests[len(tests)-1].Proxy != tc.proxy || !strings.Contains(tests[len(tests)-1].Home, "oauth-staging") {
				t.Errorf("%s: agy tested the proxy as %+v", tc.name, tests[len(tests)-1])
			}

			if st, res := hubCall(http.MethodPatch, "/api/v1/account/self", ak2, map[string]any{"proxy_url": tc.proxy}); st != http.StatusOK {
				t.Fatalf("%s: PATCH account/self -> HTTP %d %s", tc.name, st, res.Raw)
			}
			before = used()
			answered := mockGoogle.callCountFor("acct2")
			st, res = generate(t, ak2, "through "+tc.name)
			if st != tc.generateState || res.Get("error.code").String() != tc.generateCode {
				t.Errorf("%s: generateContent -> HTTP %d %s", tc.name, st, res.Raw)
			}
			if tc.used != nil && used() == before {
				t.Errorf("%s: generateContent did not use the proxy", tc.name)
			}
			if got := mockGoogle.callCountFor("acct2") - answered; (got > 0) != (tc.generateState == http.StatusOK) {
				t.Errorf("%s: %d calls got to Google", tc.name, got)
			}
			if starts := realHub.agyCalls(t, "acp", remote2ID); starts[len(starts)-1].Proxy != tc.proxy {
				t.Errorf("%s: agy ran as %+v", tc.name, starts[len(starts)-1])
			}
			if acc := hubStatusOf(t, remote2ID); acc.Get("status").String() != "active" || acc.Get("ban_code").String() != "" {
				t.Errorf("%s: the proxy harmed the account: %s", tc.name, acc.Raw)
			}
		}

		// The account form of the core: the core hands the proxy to the plugin, which has the hub's agy ask Google.
		saved := api1.mustOK(http.MethodPost, "/proxies", map[string]any{
			"name": "ag-e2e-tested-proxy", "protocol": "http", "host": "127.0.0.1", "port": trackingProxy.port,
		}).Get("id").Int()
		httpOnly := newHTTPOnlyProxy(t, trackingProxy.port)
		viaSocks := func() int { return socks.countHost(googleHost) }
		viaTracking := func() int { return trackingProxy.countHost(googleHost) }
		for _, tc := range []struct {
			name    string
			choice  map[string]any
			verdict string
			code    string
			given   string // the address agy ran with last
			used    func() int
			found   string // proxy_url of the answer
		}{
			{"saved", map[string]any{"proxy_id": saved}, "reachable", "", trackingProxyURL, viaTracking, ""},
			{"pasted socks5", map[string]any{"proxy_url": "socks5://" + socks.addr}, "reachable", "", "socks5://" + socks.addr, viaSocks, ""},
			{"socks5 without a scheme", map[string]any{"proxy_url": socks.addr}, "reachable", "", "socks5://" + socks.addr, viaSocks, "socks5://" + socks.addr},
			{"http without a scheme", map[string]any{"proxy_url": httpOnly}, "reachable", "", "http://" + httpOnly, viaTracking, "http://" + httpOnly},
			{"waf", map[string]any{"proxy_url": waf.URL}, "edge_blocked", "proxy_challenge_403", waf.URL, nil, ""},
			{"dead", map[string]any{"proxy_url": dead}, "proxy_error", "proxy_connect_failed", dead, nil, ""},
		} {
			for node, api := range []*codexWireAPI{api1, api2} {
				before := 0
				if tc.used != nil {
					before = tc.used()
				}
				res := api.mustOK(http.MethodPost, "/account-types/antigravity/antigravity_oauth/proxy/test", tc.choice)
				if res.Get("ok").Bool() != (tc.verdict == "reachable") || res.Get("verdict").String() != tc.verdict || res.Get("error_code").String() != tc.code ||
					res.Get("via").String() != "antigravity-hub / agy" || res.Get("proxy_url").String() != tc.found {
					t.Errorf("node %d, %s: proxy/test -> %s", node+1, tc.name, res.Raw)
				}
				if tc.used != nil && tc.used() == before {
					t.Errorf("node %d, %s: proxy/test did not use the proxy", node+1, tc.name)
				}
				if tests := realHub.agyCalls(t, "usage", 0); tests[len(tests)-1].Proxy != tc.given || !strings.Contains(tests[len(tests)-1].Home, "oauth-staging") {
					t.Errorf("node %d, %s: agy tested the proxy as %+v", node+1, tc.name, tests[len(tests)-1])
				}
			}
		}

		if st, res := hubCall(http.MethodPatch, "/api/v1/account/self", ak2, map[string]any{"clear_proxy": true}); st != http.StatusOK {
			t.Fatalf("PATCH clear_proxy -> HTTP %d %s", st, res.Raw)
		}
		if st, res := generate(t, ak2, "direct again"); st != http.StatusOK {
			t.Fatalf("after clear_proxy -> HTTP %d %s", st, res.Raw)
		}

		// A sign-in goes through the proxy too, and is refused like everything else when that leads nowhere.
		for proxy, want := range map[string]int{trackingProxyURL: http.StatusOK, dead: http.StatusBadGateway} {
			before := trackingProxy.countHost(googleHost)
			st, res := hubCall(http.MethodPost, "/api/v1/oauth/google/start", realHub.adminKey, map[string]any{"proxy_url": proxy})
			if st != want || (trackingProxy.countHost(googleHost) > before) != (want == http.StatusOK) {
				t.Errorf("sign-in through %s -> HTTP %d %s", proxy, st, res.Raw)
			}
			if logins := realHub.agyCalls(t, "login", 0); logins[len(logins)-1].Proxy != proxy {
				t.Errorf("sign-in through %s ran agy as %+v", proxy, logins[len(logins)-1])
			}
			if want == http.StatusOK {
				if st, res = hubCall(http.MethodPost, "/api/v1/oauth/google/exchange", realHub.adminKey, map[string]any{
					"session_id":   res.Get("data.session_id").String(),
					"callback_url": agyRedirect + "?code=not_a_code&state=" + url.QueryEscape(stateOf(res.Get("data.authorize_url").String())),
				}); st != http.StatusBadRequest || res.Get("error.code").String() != "oauth_exchange_failed" {
					t.Errorf("exchange of a wrong code -> HTTP %d %s", st, res.Raw)
				}
			}
		}
		if left, err := os.ReadDir(filepath.Join(realHub.stateDir, "oauth-staging")); len(left) != 0 || (err != nil && !os.IsNotExist(err)) {
			t.Errorf("sign-ins and tests left %v on disk (%v)", left, err)
		}
	})

	// =========================================================================
	// 13. Attachments agy cannot take are the caller's 400, images reach the model
	// =========================================================================
	t.Run("13_UnsupportedMediaIsTheCallersError", func(t *testing.T) {
		backToAcct1(t)
		attach := func(part map[string]any) map[string]any {
			return map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look at this"}, part}}}}
		}
		data := base64.StdEncoding.EncodeToString([]byte("\x00\x01 not really media"))
		prompts := len(realHub.agyCalls(t, "prompt", 0))
		for name, part := range map[string]map[string]any{
			"pdf by URI": {"fileData": map[string]any{"mimeType": "application/pdf", "fileUri": "https://example.com/a.pdf"}},
			"pdf inline": {"inlineData": map[string]any{"mimeType": "application/pdf", "data": data}},
			"audio":      {"inlineData": map[string]any{"mimeType": "audio/wav", "data": data}},
			"video":      {"inlineData": map[string]any{"mimeType": "video/mp4", "data": data}},
		} {
			for _, action := range []string{":generateContent", ":streamGenerateContent?alt=sse"} {
				if st, res := hubCall(http.MethodPost, flashPath+action, ak1, attach(part)); st != http.StatusBadRequest || res.Get("error.code").String() != "invalid_request" {
					t.Errorf("%s: hub %s -> HTTP %d %s", name, action, st, res.Raw)
				}
				if st, _, body := gwCall(pickNode(), flashPath+action, attach(part), geminiHdrs); st != http.StatusBadRequest {
					t.Errorf("%s: gateway %s -> HTTP %d %s", name, action, st, body)
				}
			}
		}
		if got := realHub.agyCalls(t, "prompt", 0); len(got) != prompts {
			t.Errorf("agy got a prompt with an attachment it cannot take: %+v", got[prompts:])
		}
		assertAcct1Unharmed(t, "unsupported attachments")
		if doc := accountOf(t, acct2ID); doc.Get("status").String() != "active" {
			t.Errorf("acct2 is no longer active: %s", doc.Raw)
		}

		st, _, body := gwCall(node1, flashPath+":generateContent", attach(map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": data}}), geminiHdrs)
		if st != http.StatusOK || !strings.Contains(answerOf(body), "ag-e2e-acct1-") {
			t.Fatalf("image -> HTTP %d %s", st, body)
		}
		if call, _ := mockGoogle.lastCall(); gjson.GetBytes(call.Body, `request.contents.0.parts.#.inlineData.data|0`).String() != data {
			t.Fatalf("the image did not get to the model: %s", call.Body)
		}
	})

	// =========================================================================
	// 14. Thoughts, tool calls and their signatures over several turns
	// =========================================================================
	t.Run("14_ToolLoopKeepsThoughtsAndSignatures", func(t *testing.T) {
		backToAcct1(t)
		partsOf := func(action string, body []byte) (parts []any) {
			docs := []string{string(body)}
			if strings.HasPrefix(action, ":stream") {
				docs = nil
				for line := range strings.Lines(string(body)) {
					if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
						docs = append(docs, data)
					}
				}
			}
			for _, doc := range docs {
				for _, part := range gjson.Get(doc, "candidates.0.content.parts").Array() {
					parts = append(parts, part.Value())
				}
			}
			return parts
		}
		textOf := func(parts []any, thought bool) (text string) {
			for _, p := range parts {
				part := p.(map[string]any)
				if piece, isText := part["text"].(string); isText && (part["thought"] == true) == thought {
					text += piece
				}
			}
			return text
		}
		tools := []any{map[string]any{"functionDeclarations": []any{map[string]any{
			"name": "get_weather", "description": "Weather of a city",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}},
		}}}}
		for i, action := range []string{":generateContent", ":streamGenerateContent?alt=sse"} {
			node := []*codexWireCore{node1, node2}[i]
			history := []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": realAgUseTool}}}}
			st, _, body := gwCall(node, flashPath+action, map[string]any{"contents": history, "tools": tools}, geminiHdrs)
			first := partsOf(action, body)
			if st != http.StatusOK || textOf(first, true) != realAgThought || textOf(first, false) != realAgToolPrelude {
				t.Fatalf("%s: first turn -> HTTP %d %s", action, st, body)
			}
			var call map[string]any
			for _, p := range first {
				if part := p.(map[string]any); part["functionCall"] != nil {
					call = part
				}
			}
			fn, _ := call["functionCall"].(map[string]any)
			args, _ := fn["args"].(map[string]any)
			if fn["name"] != "get_weather" || args["city"] != "Paris" || call["thoughtSignature"] != realAgSignature {
				t.Fatalf("%s: the call of the tool or its signature is not the model's: %s", action, body)
			}

			history = append(history,
				map[string]any{"role": "model", "parts": first},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{
					"id": fn["id"], "name": "get_weather", "response": map[string]any{"celsius": 21},
				}}}})
			st, _, body = gwCall(node, flashPath+action, map[string]any{"contents": history, "tools": tools}, geminiHdrs)
			second := partsOf(action, body)
			if st != http.StatusOK || textOf(second, true) != "The tool has answered. " || textOf(second, false) != realAgToolAnswer {
				t.Fatalf("%s: second turn -> HTTP %d %s", action, st, body)
			}
			prompts := realHub.agyCalls(t, "prompt", remote1ID)
			last := prompts[len(prompts)-1].Text
			if !strings.Contains(last, realAgUseTool) || !strings.Contains(last, `"city":"Paris"`) || !strings.Contains(last, `{"celsius":21}`) || strings.Contains(last, realAgThought) {
				t.Fatalf("%s: the history agy got is wrong: %s", action, last)
			}
		}
		assertAcct1Unharmed(t, "tool loops")
	})

	// =========================================================================
	// 15. A refresh token agy rotates is stored at once: the state directory can go
	// =========================================================================
	t.Run("15_RotatedTokensSurviveTheStateDirectory", func(t *testing.T) {
		backToAcct1(t)
		if st, res := generate(t, ak2, "before the rotation"); st != http.StatusOK {
			t.Fatalf("before the rotation -> HTTP %d %s", st, res.Raw)
		}
		refreshes, badGrants := mockGoogle.tokenCounts("acct2")
		mockGoogle.expireAccessToken("acct2", true)
		type answer struct {
			status int
			body   gjson.Result
		}
		answers := make([]answer, 6)
		var calls sync.WaitGroup
		for i := range answers {
			calls.Go(func() {
				st, res := generate(t, ak2, "during the rotation")
				answers[i] = answer{st, res}
			})
		}
		calls.Wait()
		for _, a := range answers {
			if a.status != http.StatusOK {
				t.Errorf("during the rotation -> HTTP %d %s", a.status, a.body.Raw)
			}
		}
		if now, bad := mockGoogle.tokenCounts("acct2"); now == refreshes || bad != badGrants {
			t.Fatalf("%d refreshes, %d refused grants", now-refreshes, bad-badGrants)
		}

		// Another proxy setting deletes the account's directory. What follows can only come from the database.
		setProxy(t, acct2ID, remote2ID, api1.mustOK(http.MethodPost, "/proxies", map[string]any{
			"name": "ag-e2e-rotation-proxy", "protocol": "http", "host": "127.0.0.1", "port": trackingProxy.port,
		}).Get("id").Int())
		until(t, "the account's directory is gone", func() (bool, string) {
			_, err := os.Stat(realHub.accountDir(remote2ID))
			return os.IsNotExist(err), fmt.Sprint(err)
		})
		refreshes, _ = mockGoogle.tokenCounts("acct2")
		if st, res := generate(t, ak2, "with the stored access token"); st != http.StatusOK {
			t.Fatalf("with the stored access token -> HTTP %d %s", st, res.Raw)
		}
		if now, _ := mockGoogle.tokenCounts("acct2"); now != refreshes {
			t.Error("the access token was not stored: agy had to fetch another one")
		}
		mockGoogle.expireAccessToken("acct2", true)
		if st, res := generate(t, ak2, "with the stored refresh token"); st != http.StatusOK {
			t.Fatalf("with the stored refresh token -> HTTP %d %s", st, res.Raw)
		}
		if _, bad := mockGoogle.tokenCounts("acct2"); bad != badGrants {
			t.Errorf("a retired refresh token was used %d times", bad-badGrants)
		}
		if acc := hubStatusOf(t, remote2ID); acc.Get("status").String() != "active" || acc.Get("project_id").String() != "proj-ag-e2e-2" || acc.Get("email").String() != "acct2@antigravity-e2e.test" {
			t.Errorf("hub account after the rotations: %s", acc.Raw)
		}
		setProxy(t, acct2ID, remote2ID, nil)
	})

	// =========================================================================
	// 16. A banned member protects its family group and taints its proxy
	// =========================================================================
	t.Run("16_BannedFamilyMemberAndTaintedProxy", func(t *testing.T) {
		backToAcct1(t)
		mockGoogle.setWeeklyReset("acct4", mockGoogle.weeklyReset("acct1"))
		st, imported := hubCall(http.MethodPost, "/api/v1/accounts/import", realHub.adminKey, map[string]any{
			"raw_input": realAgRefreshToken("acct4", 0), "proxy_url": trackingProxyURL,
		})
		ak4, remote4ID := imported.Get("data.account_api_key").String(), imported.Get("data.account.id").Int()
		if st != http.StatusOK || ak4 == "" || remote4ID <= 0 {
			t.Fatalf("import of acct4 -> HTTP %d %s", st, imported.Raw)
		}
		for _, ak := range []string{ak1, ak2, ak4} {
			if st, res := hubCall(http.MethodGet, "/api/v1/account/usage", ak, nil); st != http.StatusOK || res.Get("preflight_blocked").Bool() || len(res.Get("windows").Array()) != 2 {
				t.Fatalf("usage -> HTTP %d %s", st, res.Raw)
			}
		}
		if st, res := generate(t, ak1, "all of the family in good standing"); st != http.StatusOK {
			t.Fatalf("family without a ban -> HTTP %d %s", st, res.Raw)
		}

		mockGoogle.setAccountFault("acct4", http.StatusForbidden, "application/json",
			`{"error":{"code":403,"message":"closed","details":[{"reason":"ACCOUNT_DISABLED"}]}}`, nil)
		if st, res := generate(t, ak4, "ban"); st != http.StatusForbidden || res.Get("error.code").String() != "account_banned" {
			t.Fatalf("ban of acct4 -> HTTP %d %s", st, res.Raw)
		}
		prompts := len(realHub.agyCalls(t, "prompt", remote1ID))
		if st, res := generate(t, ak1, "family of a banned account"); st != http.StatusTooManyRequests || res.Get("error.code").String() != "account_quota_exhausted" {
			t.Fatalf("family with a ban -> HTTP %d %s", st, res.Raw)
		}
		if st, _, body := gwCall(node1, flashPath+":generateContent", geminiPrompt("family of a banned account"), geminiHdrs); st != http.StatusOK || !strings.Contains(answerOf(body), "ag-e2e-acct2-") {
			t.Fatalf("no failover to acct2, which is not of the family: HTTP %d %s", st, body)
		}
		if got := realHub.agyCalls(t, "prompt", remote1ID); len(got) != prompts {
			t.Fatalf("agy ran for the family of a banned account: %+v", got[prompts:])
		}

		useHub(t, map[string]any{"block_tainted_ip": true})
		starts := len(realHub.agyCalls(t, "acp", 0))
		if st, res := hubCall(http.MethodPost, "/api/v1/accounts/import", realHub.adminKey, map[string]any{
			"raw_input": realAgRefreshToken("acct3", 0), "proxy_url": trackingProxyURL,
		}); st != http.StatusConflict || res.Get("error.code").String() != "proxy_egress_blocked" {
			t.Fatalf("import through the proxy of a banned account -> HTTP %d %s", st, res.Raw)
		}
		if got := realHub.agyCalls(t, "acp", 0); len(got) != starts {
			t.Fatalf("agy signed in through the proxy of a banned account: %+v", got[starts:])
		}
		if st, res := hubCall(http.MethodDelete, fmt.Sprintf("/api/v1/accounts/%d", remote4ID), realHub.adminKey, nil); st != http.StatusOK && st != http.StatusNoContent {
			t.Fatalf("delete acct4 -> HTTP %d %s", st, res.Raw)
		}
		backToAcct1(t)
		assertAcct1Unharmed(t, "the banned member of the family is gone")
	})
}

func stateOf(authorizeURL string) string {
	u, err := url.Parse(authorizeURL)
	if err != nil {
		return ""
	}
	return u.Query().Get("state")
}

// closedAddr returns an address nobody listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// newHTTPOnlyProxy passes connections on to the HTTP proxy at port and hangs up on SOCKS5 clients, whose greeting a Go
// server would take for the start of a request line and wait for the rest. It returns its address.
func newHTTPOnlyProxy(t *testing.T, port int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	serve := func(conn net.Conn) {
		defer conn.Close()
		first := make([]byte, 1)
		if _, err := io.ReadFull(conn, first); err != nil || first[0] == 5 {
			return
		}
		up, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			return
		}
		if _, err := up.Write(first); err != nil {
			_ = up.Close()
			return
		}
		pipeProxyConns(conn, up)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return ln.Addr().String()
}

// socks5Proxy is a SOCKS5 proxy without authentication that remembers the names it was asked to connect to.
type socks5Proxy struct {
	addr string

	mu    sync.Mutex
	hosts []string
}

func newSOCKS5Proxy(t *testing.T) *socks5Proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &socks5Proxy{addr: ln.Addr().String()}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(conn)
		}
	}()
	return p
}

// serve only takes host names, as a client that leaves the DNS to the proxy sends them.
func (p *socks5Proxy) serve(conn net.Conn) {
	defer conn.Close()
	head := make([]byte, 2)
	if _, err := io.ReadFull(conn, head); err != nil || head[0] != 5 {
		return
	}
	if _, err := io.CopyN(io.Discard, conn, int64(head[1])); err != nil {
		return
	}
	_, _ = conn.Write([]byte{5, 0})
	request := make([]byte, 5) // version, CONNECT, reserved, address type, length of the name
	if _, err := io.ReadFull(conn, request); err != nil || request[1] != 1 || request[3] != 3 {
		return
	}
	target := make([]byte, int(request[4])+2)
	if _, err := io.ReadFull(conn, target); err != nil {
		return
	}
	name, port := string(target[:len(target)-2]), int(target[len(target)-2])<<8|int(target[len(target)-1])
	host := net.JoinHostPort(name, fmt.Sprint(port))
	p.mu.Lock()
	p.hosts = append(p.hosts, host)
	p.mu.Unlock()
	var up net.Conn
	err := errors.New("not on this machine")
	if isLoopbackTarget(host) {
		up, err = net.DialTimeout("tcp", host, 5*time.Second)
	}
	if err != nil {
		_, _ = conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	pipeProxyConns(conn, up)
}

func (p *socks5Proxy) countHost(host string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, h := range p.hosts {
		if h == host {
			n++
		}
	}
	return n
}

// fakeAgySource is a stand-in for the official agy CLI. It keeps agy's contract with the hub (command lines, login on a
// terminal, token file, project cache, conversation database, log and ACP) and does what agy does behind it: every
// request goes to the mock Google, through HTTPS_PROXY whenever that is set.
const fakeAgySource = `package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// upstream is where Google is. It is set at link time, for the hub passes agy nothing of its own environment.
var upstream string

var (
	home      = os.Getenv("HOME")
	proxy     = os.Getenv("HTTPS_PROXY")
	geminiDir = filepath.Join(home, ".gemini")
	cliDir    = filepath.Join(geminiDir, "antigravity-cli")
	tokenPath = filepath.Join(cliDir, "antigravity-oauth-token")
	client    = &http.Client{Transport: transport()}
	logFile   string
)

type object = map[string]any

func main() {
	args := os.Args[1:]
	switch {
	case len(args) > 1 && args[0] == "-p" && args[1] == "/usage":
		need(args, "--output-format", "json")
		need(args, "--agent", "")
		usage(context.Background())
	case slices.Contains(args, "--login"):
		need(args, "--gemini-dir", geminiDir)
		need(args, "--disable-telemetry", "")
		login(context.Background())
	case len(args) > 0 && args[0] == "acp":
		need(args, "--gemini-dir", geminiDir)
		need(args, "--agent", "")
		need(args, "--include-default-customizations=false", "")
		need(args, "--disable-telemetry", "")
		logFile = need(args, "--log-file", "")
		serve()
	default:
		die("Usage of agy: unknown flag")
	}
}

// need ends agy unless flag is there, followed by want if that is not empty. It returns what follows the flag.
func need(args []string, flag, want string) string {
	at := slices.Index(args, flag)
	next := ""
	if at >= 0 && at+1 < len(args) {
		next = args[at+1]
	}
	if at < 0 || (want != "" && next != want) {
		die("Usage of agy: " + flag + " " + want + " is missing in " + strings.Join(args, " "))
	}
	return next
}

func die(text string) {
	fmt.Fprintln(os.Stderr, text)
	os.Exit(1)
}

// transport uses the proxy of the environment and nothing else: NO_PROXY names the loopback address all of this runs on.
func transport() *http.Transport {
	tr := &http.Transport{DisableKeepAlives: true}
	if proxy != "" {
		address, err := url.Parse(proxy)
		if err != nil {
			die(err.Error())
		}
		tr.Proxy = http.ProxyURL(address)
	}
	return tr
}

// note appends what agy was asked to do to <agy>.calls.
func note(kind, text string) {
	raw, _ := json.Marshal(object{"kind": kind, "pid": os.Getpid(), "home": home, "proxy": proxy, "text": text})
	appendLine(os.Args[0]+".calls", string(raw))
}

func appendLine(path, line string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		die(err.Error())
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

// apiError is an error Google, or something on the way, answered with.
type apiError struct {
	status int
	body   string
	retry  string
}

func (e *apiError) Error() string {
	text := fmt.Sprintf("HTTP %d %s: %s", e.status, http.StatusText(e.status), strings.Join(strings.Fields(e.body), " "))
	if e.retry != "" {
		text += " Resets in " + e.retry + "s."
	}
	return text
}

func post(ctx context.Context, path, contentType, bearer, body string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstream+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "antigravity-cli/fake")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return nil, &apiError{status: resp.StatusCode, body: string(raw), retry: resp.Header.Get("Retry-After")}
	}
	return resp.Body, nil
}

func postJSON(ctx context.Context, path, bearer string, in, out any) error {
	raw, _ := json.Marshal(in)
	body, err := post(ctx, path, "application/json", bearer, string(raw))
	if err != nil {
		return err
	}
	defer body.Close()
	return json.NewDecoder(body).Decode(out)
}

type tokenFile struct {
	Token struct {
		AccessToken  string "json:\"access_token\""
		TokenType    string "json:\"token_type\""
		RefreshToken string "json:\"refresh_token\""
		Expiry       string "json:\"expiry\""
	} "json:\"token\""
	AuthMethod   string "json:\"auth_method\""
	IDTokenEmail string "json:\"id_token_email,omitempty\""
}

func readToken() (doc tokenFile) {
	raw, _ := os.ReadFile(tokenPath)
	_ = json.Unmarshal(raw, &doc)
	return doc
}

func replaceFile(path string, raw []byte) {
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".agy-*") // several sessions may replace one file at once
	if err != nil {
		die(err.Error())
	}
	_, err = tmp.Write(raw)
	if err := errors.Join(err, tmp.Close(), os.Rename(tmp.Name(), path)); err != nil {
		die(err.Error())
	}
}

// fetchToken trades a code or a refresh token for an access token and writes the token file.
func fetchToken(ctx context.Context, form url.Values) error {
	body, err := post(ctx, "/token", "application/x-www-form-urlencoded", "", form.Encode())
	if err != nil {
		return err
	}
	defer body.Close()
	var got struct {
		AccessToken  string "json:\"access_token\""
		RefreshToken string "json:\"refresh_token\""
		ExpiresIn    int    "json:\"expires_in\""
	}
	if err := json.NewDecoder(body).Decode(&got); err != nil {
		return err
	}
	var who struct {
		Email string "json:\"email\""
	}
	if err := postJSON(ctx, "/userinfo", got.AccessToken, object{}, &who); err != nil {
		return err
	}
	doc := tokenFile{AuthMethod: "consumer", IDTokenEmail: who.Email}
	doc.Token.AccessToken, doc.Token.TokenType, doc.Token.RefreshToken = got.AccessToken, "Bearer", got.RefreshToken
	if got.RefreshToken == "" {
		doc.Token.RefreshToken = form.Get("refresh_token")
	}
	doc.Token.Expiry = time.Now().Add(time.Duration(got.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	raw, _ := json.MarshalIndent(doc, "", "  ")
	replaceFile(tokenPath, raw)
	return nil
}

var signingIn sync.Mutex

// signIn returns the access token on disk, after a refresh when it has expired.
func signIn(ctx context.Context) (string, error) {
	signingIn.Lock()
	defer signingIn.Unlock()
	doc := readToken()
	expiry, _ := time.Parse(time.RFC3339, doc.Token.Expiry)
	if doc.Token.AccessToken != "" && expiry.After(time.Now()) {
		return doc.Token.AccessToken, nil
	}
	note("refresh", "")
	err := fetchToken(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {doc.Token.RefreshToken}})
	var refused *apiError
	switch {
	case err == nil:
		return readToken().Token.AccessToken, nil
	case !errors.As(err, &refused):
		return "", fmt.Errorf("token refresh failed due to network error: %w", err)
	case strings.Contains(refused.body, "invalid_grant"):
		return "", errors.New("token refresh failed: oauth2: \"invalid_grant\" \"Bad Request\"")
	}
	return "", fmt.Errorf("token refresh failed: %w", err)
}

// loadAccount signs in, asks for the subscription and the project, and caches the project.
func loadAccount(ctx context.Context) (access, tier string, err error) {
	if access, err = signIn(ctx); err != nil {
		return "", "", err
	}
	var got struct {
		PaidTier struct {
			ID string "json:\"id\""
		} "json:\"paidTier\""
		Project string "json:\"cloudaicompanionProject\""
	}
	if err := postJSON(ctx, "/v1internal:loadCodeAssist", access, object{"metadata": object{"ideType": "ANTIGRAVITY"}}, &got); err != nil {
		return "", "", err
	}
	replaceFile(filepath.Join(cliDir, "cache", "default_project_id.txt"), []byte(got.Project))
	return access, got.PaidTier.ID, nil
}

func usage(ctx context.Context) {
	note("usage", "")
	access, _, err := loadAccount(ctx)
	var quota object
	if err == nil {
		err = postJSON(ctx, "/v1internal:retrieveUserQuotaSummary", access, object{}, &quota)
	}
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	if err != nil {
		_ = out.Encode(object{"status": "ERROR", "error": "Eligibility check failed: " + err.Error()})
		os.Exit(1)
	}
	_ = out.Encode(object{"command": object{"name": "usage", "data": quota}})
}

func login(ctx context.Context) {
	note("login", "")
	if st, err := os.Stdin.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		die("agy login needs a terminal")
	}
	if body, err := post(ctx, "/reachable", "text/plain", "", ""); err != nil {
		die("couldn't log in: " + err.Error())
	} else {
		body.Close()
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	query := url.Values{
		"client_id": {"agy"}, "response_type": {"code"}, "access_type": {"offline"}, "state": {hex.EncodeToString(nonce[:])},
		"redirect_uri": {"https://antigravity.google/oauth-callback"},
	}
	fmt.Printf("\x1b[1mOpen this link to log in with Google:\x1b[0m\n\n  https://accounts.google.com/o/oauth2/v2/auth?%s\n\nThen paste the authorization code and press Enter:\n", query.Encode())
	code, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		die("couldn't log in: " + err.Error())
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {strings.TrimSpace(code)}}
	if err := fetchToken(ctx, form); err != nil {
		var refused *apiError
		if errors.As(err, &refused) && strings.Contains(refused.body, "invalid_grant") {
			die("couldn't log in: token exchange failed: oauth2: \"invalid_grant\" \"Malformed auth code.\"")
		}
		die("couldn't log in: " + err.Error())
	}
	fmt.Println("Logged in")
}

// session is one ACP conversation.
type session struct {
	id       string
	model    string
	level    string
	contents []any
	cancel   context.CancelFunc
}

var models = []string{"gemini-2.5-flash", "gemini-2.5-pro", "claude-sonnet-5-5", "claude-sonnet-5-5-high"}
var levels = []string{"low", "medium", "high"}

type message struct {
	ID     json.RawMessage "json:\"id\""
	Method string          "json:\"method\""
	Params json.RawMessage "json:\"params\""
}

type params struct {
	SessionID string  "json:\"sessionId\""
	ConfigID  string  "json:\"configId\""
	Value     string  "json:\"value\""
	Prompt    []block "json:\"prompt\""
}

type block struct {
	Type     string "json:\"type\""
	Text     string "json:\"text\""
	MimeType string "json:\"mimeType\""
	Data     string "json:\"data\""
}

var sending sync.Mutex

func send(v object) {
	v["jsonrpc"] = "2.0"
	raw, _ := json.Marshal(v)
	sending.Lock()
	defer sending.Unlock()
	_, _ = os.Stdout.Write(append(raw, '\n'))
}

func reply(id json.RawMessage, result any) { send(object{"id": id, "result": result}) }

func refuse(id json.RawMessage, code int, text string) {
	send(object{"id": id, "error": object{"code": code, "message": text}})
}

func logError(attempt int, err error) {
	appendLine(logFile, fmt.Sprintf("E%s %d run.go:42] Run: attempt %d failed: %v", time.Now().Format("0102 15:04:05.000000"), os.Getpid(), attempt, err))
}

// fail logs why Google refused, which agy's own answer only hints at.
func fail(id json.RawMessage, err error) {
	var refused *apiError
	if !errors.As(err, &refused) {
		logError(1, err)
		refuse(id, -32000, "Authentication required")
		return
	}
	logError(1, err)
	status := map[int]string{400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 429: "RESOURCE_EXHAUSTED"}[refused.status]
	if refused.status == http.StatusTooManyRequests {
		logError(2, err) // the retries themselves are left out, so that one turn is one request to Google
	}
	refuse(id, -32000, fmt.Sprintf("API error: %s (code %d)", status, refused.status))
}

func serve() {
	note("acp", "")
	var mu sync.Mutex
	sessions := map[string]*session{}
	in := bufio.NewReader(os.Stdin)
	for serial := 1; ; {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return
		}
		var msg message
		var p params
		if json.Unmarshal(line, &msg) != nil || (len(msg.Params) > 0 && json.Unmarshal(msg.Params, &p) != nil) {
			die("bad message: " + string(line))
		}
		mu.Lock()
		s := sessions[p.SessionID]
		mu.Unlock()
		if s == nil && msg.Method != "initialize" && msg.Method != "session/new" {
			if len(msg.ID) > 0 {
				refuse(msg.ID, -32602, "unknown session "+p.SessionID)
			}
			continue
		}
		switch msg.Method {
		case "initialize":
			reply(msg.ID, object{"protocolVersion": 1, "_meta": object{"antigravity": object{"tier": true}}})
		case "session/new":
			created := &session{id: fmt.Sprintf("sess-%d-%04d", os.Getpid(), serial), model: models[0], level: "medium", cancel: func() {}}
			serial++
			go func() {
				_, tier, err := loadAccount(context.Background())
				if err != nil {
					fail(msg.ID, err)
					return
				}
				mu.Lock()
				sessions[created.id] = created
				mu.Unlock()
				reply(msg.ID, object{
					"sessionId": created.id,
					"_meta":     object{"antigravity": object{"tier": tier}},
					"configOptions": []any{
						option("model", created.model, models),
						option("thought_level", created.level, levels),
					},
				})
			}()
		case "session/set_config_option":
			switch {
			case p.ConfigID == "model" && slices.Contains(models, p.Value):
				s.model = p.Value
			case p.ConfigID == "thought_level" && slices.Contains(levels, p.Value):
				s.level = p.Value
			default:
				refuse(msg.ID, -32602, "no such option: "+p.ConfigID+"="+p.Value)
				continue
			}
			reply(msg.ID, object{})
		case "session/prompt":
			ctx, cancel := context.WithCancel(context.Background())
			s.cancel = cancel
			go s.prompt(ctx, msg.ID, p.Prompt)
		case "session/cancel":
			s.cancel()
		case "session/close":
			s.cancel()
			mu.Lock()
			delete(sessions, s.id)
			mu.Unlock()
			reply(msg.ID, object{})
		default:
			refuse(msg.ID, -32601, "unknown method "+msg.Method)
		}
	}
}

func option(id, current string, values []string) object {
	var options []any
	for _, v := range values {
		options = append(options, object{"value": v, "name": v})
	}
	return object{"id": id, "type": "select", "currentValue": current, "options": options}
}

// event is one frame of Google's answer.
type event struct {
	Error    json.RawMessage "json:\"error\""
	Response struct {
		ResponseID string "json:\"responseId\""
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text      string "json:\"text\""
					Thought   bool   "json:\"thought\""
					Signature string "json:\"thoughtSignature\""
				} "json:\"parts\""
			} "json:\"content\""
		} "json:\"candidates\""
		Usage struct {
			Prompt     int "json:\"promptTokenCount\""
			Candidates int "json:\"candidatesTokenCount\""
			Thoughts   int "json:\"thoughtsTokenCount\""
		} "json:\"usageMetadata\""
	} "json:\"response\""
}

func (s *session) prompt(ctx context.Context, id json.RawMessage, blocks []block) {
	var parts []any
	text := ""
	for _, b := range blocks {
		if b.Type == "image" {
			parts = append(parts, object{"inlineData": object{"mimeType": b.MimeType, "data": b.Data}})
			continue
		}
		text += b.Text
		parts = append(parts, object{"text": b.Text})
	}
	note("prompt", text)
	s.contents = append(s.contents, object{"role": "user", "parts": parts})
	usage, err := s.generate(ctx)
	switch {
	case ctx.Err() != nil:
		reply(id, object{"stopReason": "cancelled"})
	case err != nil:
		fail(id, err)
	default:
		reply(id, object{"stopReason": "end_turn", "usage": usage})
	}
}

// generate streams one model turn to the hub.
func (s *session) generate(ctx context.Context) (usage object, err error) {
	access, err := signIn(ctx)
	if err != nil {
		return nil, err
	}
	project, _ := os.ReadFile(filepath.Join(cliDir, "cache", "default_project_id.txt"))
	raw, _ := json.Marshal(object{"model": s.model, "project": string(project), "request": object{
		"contents":         s.contents,
		"generationConfig": object{"thinkingConfig": object{"thinkingLevel": s.level}},
	}})
	body, err := post(ctx, "/v1internal:streamGenerateContent?alt=sse", "application/json", access, string(raw))
	if err != nil {
		return nil, err
	}
	defer body.Close()
	answer, signature, responseID := "", "", ""
	usage = object{}
	in := bufio.NewReader(body)
	for {
		line, readErr := in.ReadString('\n')
		if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
			var ev event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				return nil, err
			}
			if len(ev.Error) > 0 {
				var failed struct {
					Code int "json:\"code\""
				}
				_ = json.Unmarshal(ev.Error, &failed)
				return nil, &apiError{status: failed.Code, body: strings.TrimSpace(data)}
			}
			responseID = ev.Response.ResponseID
			for _, c := range ev.Response.Candidates {
				for _, part := range c.Content.Parts {
					if part.Signature != "" {
						signature = part.Signature
					}
					kind := "agent_thought_chunk"
					if !part.Thought {
						kind = "agent_message_chunk"
						answer += part.Text
					}
					if part.Text != "" {
						send(object{"method": "session/update", "params": object{"sessionId": s.id, "update": object{
							"sessionUpdate": kind, "content": object{"type": "text", "text": part.Text},
						}}})
					}
				}
			}
			if u := ev.Response.Usage; u.Prompt > 0 {
				usage = object{"inputTokens": u.Prompt, "outputTokens": u.Candidates + u.Thoughts, "thoughtTokens": u.Thoughts}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	s.contents = append(s.contents, object{"role": "model", "parts": []any{object{"text": answer}}})
	s.record(signature, responseID)
	return usage, nil
}

// record leaves the step in the conversation database, as the bare message of its row.
func (s *session) record(signature, responseID string) {
	raw, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		die(err.Error())
	}
	if responseID == "" {
		return
	}
	step := field(6, []byte(responseID))
	if len(raw) > 0 {
		step = append(step, field(14, raw)...)
	}
	replaceFile(filepath.Join(cliDir, "conversations", s.id+".db"), field(20, step))
}

func field(number uint64, value []byte) []byte {
	out := binary.AppendUvarint(nil, number<<3|2)
	out = binary.AppendUvarint(out, uint64(len(value)))
	return append(out, bytes.Clone(value)...)
}
`
