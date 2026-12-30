package app

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/secret"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pkgsig"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// The Grok pipeline end to end: two core nodes on one PostgreSQL and one miniredis, the compiled grok_build plugin, a
// compiled grok-hub process and a mock xAI. By default the hub runs the Go stand-in for its TLS helper, so no Rust
// toolchain is needed. GROK_E2E_EMBEDDED_HUB_BIN names a grok-hub built with -tags embedcli, which runs the real one.

const (
	grokUserAgent      = "grok-shell/1.0.45 (linux; x86_64)"
	grokMediaUserAgent = "xai-grok-build/1.0.45"
	grokAdminKey       = "gkh_adm_real_e2e_0123456789abcdef0123456789abcdef"
	grokModel          = "grok-4.6"
	largeJSONBody      = 64 << 10 // where the official client starts to compress
)

// ---- mock xAI

type xaiCall struct {
	Path, Query, Token string
	Header             http.Header
	Order              []string // header names as they came in
	Body               []byte   // decoded
}

type xaiAnswer struct {
	status      int
	contentType string
	body        string
}

type mockXAI struct {
	srv *httptest.Server

	mu      sync.Mutex
	seq     int
	calls   []xaiCall
	faults  map[string]func(xaiCall) *xaiAnswer // by access token; nil answers as usual
	percent float64                             // of the credits used
}

// headConn keeps the head of the one request it carries: net/http forgets the order of the headers.
type headConn struct {
	net.Conn
	mu   sync.Mutex
	head []byte
}

func (c *headConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !bytes.Contains(c.head, []byte("\r\n\r\n")) {
		c.head = append(c.head, p[:n]...)
	}
	return n, err
}

func (c *headConn) headerNames() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	head, _, _ := strings.Cut(string(c.head), "\r\n\r\n")
	var names []string
	for _, line := range strings.Split(head, "\r\n")[1:] {
		name, _, _ := strings.Cut(line, ":")
		names = append(names, strings.ToLower(name))
	}
	return names
}

type headListener struct{ net.Listener }

func (l headListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &headConn{Conn: c}, nil
}

type headConnKey struct{}

func newMockXAI(t *testing.T) *mockXAI {
	x := &mockXAI{faults: map[string]func(xaiCall) *xaiAnswer{}, percent: 12.5}
	x.srv = httptest.NewUnstartedServer(x)
	x.srv.Listener = headListener{x.srv.Listener}
	x.srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, headConnKey{}, c)
	}
	x.srv.Config.SetKeepAlivesEnabled(false) // one request per headConn
	x.srv.Start()
	t.Cleanup(x.srv.Close)
	return x
}

func (x *mockXAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := decodeMaybeZstdBody(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	call := xaiCall{Path: r.URL.Path, Query: r.URL.RawQuery, Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), Header: r.Header.Clone(),
		Order: r.Context().Value(headConnKey{}).(*headConn).headerNames(), Body: body}
	x.mu.Lock()
	x.seq++
	n, fault, percent := x.seq, x.faults[call.Token], x.percent
	x.calls = append(x.calls, call)
	x.mu.Unlock()

	var answer *xaiAnswer
	if fault != nil {
		answer = fault(call)
	}
	if answer == nil {
		answer = xaiSuccess(call, n, percent)
	}
	w.Header().Set("Content-Type", cmp.Or(answer.contentType, "application/json"))
	if call.Path != "/v1/billing" { // the core asks for the usage of a new account at a time of its own
		w.Header().Add("Set-Cookie", "__cf_bm=clearance; Path=/; HttpOnly")
	}
	w.WriteHeader(cmp.Or(answer.status, http.StatusOK))
	_, _ = io.WriteString(w, answer.body)
}

// ttsAudio has every byte value, so any text handling on the way shows.
var ttsAudio = func() string {
	b := make([]byte, 100_000)
	for i := range b {
		b[i] = byte(i ^ i>>8)
	}
	return string(b)
}()

func xaiSuccess(c xaiCall, n int, percent float64) *xaiAnswer {
	name, stream := gjson.GetBytes(c.Body, "model").String(), gjson.GetBytes(c.Body, "stream").Bool()
	switch c.Path {
	case "/oauth2/token":
		return &xaiAnswer{body: fmt.Sprintf(`{"access_token":"renewed-at-%d","refresh_token":"renewed-rt-%d","token_type":"Bearer","expires_in":21600}`, n, n)}
	case "/v1/billing":
		end := time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
		return &xaiAnswer{body: fmt.Sprintf(`{"config":{"creditUsagePercent":%g,"currentPeriod":{"type":"PERIOD_TYPE_WEEKLY","end":%q},"monthlyLimit":{"val":15000},"used":{"val":100}}}`, percent, end)}
	case "/v1/models": // nobody but a proxy test asks, which has no login
		return &xaiAnswer{status: http.StatusUnauthorized, body: `{"error":"no token"}`}
	case "/v1/responses":
		done := fmt.Sprintf(`{"id":"resp_%d","object":"response","status":"completed","model":%q,"output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"pong %d","annotations":[]}]}],"usage":{"input_tokens":18,"output_tokens":7,"total_tokens":25}}`, n, name, n)
		if !stream {
			return &xaiAnswer{body: done}
		}
		return &xaiAnswer{contentType: "text/event-stream", body: fmt.Sprintf("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_%d\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":%q}}\n\n", n, name) +
			fmt.Sprintf("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"pong %d\"}\n\n", n) +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + done + "}\n\n"}
	case "/v1/chat/completions":
		const usage = `"usage":{"prompt_tokens":18,"completion_tokens":7,"total_tokens":25}`
		if !stream {
			return &xaiAnswer{body: fmt.Sprintf(`{"id":"chat_%d","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"pong %d"},"finish_reason":"stop"}],%s}`, n, name, n, usage)}
		}
		chunk := fmt.Sprintf(`data: {"id":"chat_%d","object":"chat.completion.chunk","model":%q,"choices":`, n, name)
		return &xaiAnswer{contentType: "text/event-stream", body: chunk + fmt.Sprintf(`[{"index":0,"delta":{"role":"assistant","content":"pong %d"},"finish_reason":"stop"}]}`, n) + "\n\n" +
			chunk + `[],` + usage + "}\n\ndata: [DONE]\n\n"}
	case "/v1/images/generations":
		return &xaiAnswer{body: `{"created":1800000000,"data":[{"b64_json":"aW1hZ2U="}]}`}
	case "/v1/videos/generations":
		return &xaiAnswer{body: `{"request_id":"video-1"}`}
	case "/v1/videos/video-1":
		return &xaiAnswer{body: `{"status":"done","video":{"url":"https://vidgen.x.ai/video-1.mp4"}}`}
	case "/v1/stt":
		return &xaiAnswer{body: `{"text":"heard you","duration":1.5}`}
	case "/v1/tts":
		return &xaiAnswer{contentType: "audio/mpeg", body: ttsAudio}
	}
	return &xaiAnswer{status: http.StatusNotFound, body: `{"error":{"message":"no such endpoint"}}`}
}

// refuse makes every call with token fail as answer says; nil lets them pass again.
func (x *mockXAI) refuse(token string, answer func(xaiCall) *xaiAnswer) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.faults[token] = answer
}

func (x *mockXAI) useCredits(percent float64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.percent = percent
}

// since returns the calls after the first n, without usage queries.
func (x *mockXAI) since(n int) []xaiCall {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(x.calls[n:]), func(c xaiCall) bool { return c.Path == "/v1/billing" })
}

// billing returns the queries of the usage calls made with token.
func (x *mockXAI) billing(token string) (queries []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, c := range x.calls {
		if c.Path == "/v1/billing" && c.Token == token {
			queries = append(queries, c.Query)
		}
	}
	return queries
}

func (x *mockXAI) count() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.calls)
}

// ---- processes

// startRealGrokHub runs grok-hub in a schema and a Redis database of its own.
func startRealGrokHub(t *testing.T, dsn, redisAddr, xaiURL string) (baseURL string) {
	t.Helper()
	_, thisFile, _, _ := goruntime.Caller(0)
	hubDir := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "hubs", "grok")
	bin, helper := os.Getenv("GROK_E2E_EMBEDDED_HUB_BIN"), "" // without a helper the hub runs the embedded one
	if bin == "" {
		bin = buildCodexHubPackage(t, hubDir, "./cmd/grok-hub")
		helper = buildCodexHubPackage(t, hubDir, "./internal/bridge/bridgetest/fakecli")
	}
	stateDir, err := os.MkdirTemp("", "gh-") // short: it holds a Unix socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	schema := "grok_hub_e2e_" + hex.EncodeToString(suffix[:])

	for range 4 {
		addr, log := pickCodexWireAddr(t), &lockedBuffer{}
		ctx, stop := context.WithCancel(context.Background())
		cmd := exec.CommandContext(ctx, bin)
		cmd.Stdout, cmd.Stderr = log, log
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 15 * time.Second // then it is killed
		cmd.Env = append(os.Environ(),
			"GROK_HUB_LISTEN="+addr, "DATABASE_URL="+dsn, "GROK_HUB_SCHEMA="+schema,
			"REDIS_URL=redis://"+redisAddr, "GROK_HUB_REDIS_DB=1", "GROK_HUB_STATE_DIR="+stateDir,
			"GROK_HUB_MASTER_KEY="+strings.Repeat("0123456789abcdef", 4), "GROK_HUB_ADMIN_PASSWORD=Grok-Hub-Real-E2E-123!",
			"GROK_HUB_BOOTSTRAP_ADMIN_API_KEY="+grokAdminKey, "GROK_HUB_ALLOW_PRIVATE=true", "GROK_HUB_ALLOW_PRIVATE_PROXY=true",
			"GROK_HUB_AUTH_BASE_URL="+xaiURL, "GROK_HUB_ACCOUNTS_BASE_URL="+xaiURL, "GROK_HUB_CLI_BASE_URL="+xaiURL+"/v1", "GROK_HUB_CLI_BIN="+helper)
		if err := cmd.Start(); err != nil {
			stop()
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { defer close(exited); _ = cmd.Wait() }()
		if waitForGrokHub(t, "http://"+addr, exited, log) {
			t.Cleanup(func() {
				stop()
				<-exited
				if t.Failed() {
					t.Logf("grok-hub log:\n%s", log)
				}
			})
			return "http://" + addr
		}
		stop()
	}
	t.Fatal("grok-hub found no free port")
	return ""
}

// waitForGrokHub reports false when another process took the port.
func waitForGrokHub(t *testing.T, baseURL string, exited <-chan struct{}, log *lockedBuffer) bool {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
		select {
		case <-exited:
			if strings.Contains(log.String(), "address already in use") {
				return false
			}
			t.Fatalf("grok-hub ended before it was ready; log:\n%s", log)
		default:
		}
		if resp, err := http.Get(baseURL + "/healthz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return true
			}
		}
	}
	t.Fatalf("grok-hub is not ready; log:\n%s", log)
	return false
}

// grokBuildBuiltin builds and signs the grok_build package into a directory of built-in plugins.
func grokBuildBuiltin(t *testing.T) (builtinDir, trustKey string) {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	_, thisFile, _, _ := goruntime.Caller(0)
	src := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "plugins", "grok-build")
	read := func(path string) []byte {
		b, err := os.ReadFile(path)
		must(err)
		return b
	}
	files := map[string][]byte{"manifest.json": read(filepath.Join(src, "manifest.json"))}
	var m manifest.Manifest
	must(json.Unmarshal(files["manifest.json"], &m))
	entry := strings.NewReplacer("{os}", goruntime.GOOS, "{arch}", goruntime.GOARCH).Replace(m.Entry.GRPC.Binaries)
	files[entry] = read(buildCodexHubPackage(t, src, "github.com/Sub2API-Devs/sup2api/next/plugins/grok-build"))
	files[m.Icon] = read(filepath.Join(src, filepath.FromSlash(m.Icon)))
	files[m.UI.Native.Entry] = []byte("export function register() {}\n") // no browser runs it

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	sig, err := pkgsig.Sign(files, m.Publisher, "grok-e2e", priv)
	must(err)
	files[pkgsig.SignatureFile], err = json.Marshal(sig)
	must(err)
	var pkg bytes.Buffer
	zw := zip.NewWriter(&pkg)
	for name, content := range files {
		w, err := zw.Create(name)
		must(err)
		_, err = w.Write(content)
		must(err)
	}
	must(zw.Close())

	workDir, err := os.MkdirTemp("", "s2g-")
	must(err)
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	builtinDir = filepath.Join(workDir, "builtin")
	must(os.MkdirAll(builtinDir, 0o755))
	must(os.WriteFile(filepath.Join(builtinDir, m.Key+"-"+m.Version+".s2plugin"), pkg.Bytes(), 0o600))
	must(os.WriteFile(filepath.Join(builtinDir, "install-only.txt"), nil, 0o600))
	return builtinDir, "grok-e2e=" + base64.StdEncoding.EncodeToString(pub)
}

// ---- the running system

type grokE2E struct {
	db     *store.DB
	nodes  [2]*codexWireCore
	api    *codexWireAPI // the administrator on node 1
	admin  int64
	xai    *mockXAI
	hubURL string
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func (r reply) get(path string) string { return gjson.GetBytes(r.body, path).String() }

func send(t *testing.T, method, url, key string, body any) reply {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	return sendRaw(t, method, url, key, "application/json", raw)
}

func sendRaw(t *testing.T, method, url, key, contentType string, raw []byte) reply {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", contentType)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: read the answer: %v", method, url, err)
	}
	return reply{status: resp.StatusCode, header: resp.Header, body: out}
}

// hub calls the management API of grok-hub.
func (e *grokE2E) hub(t *testing.T, method, path string, body any) reply {
	t.Helper()
	return send(t, method, e.hubURL+"/api/v1"+path, grokAdminKey, body)
}

func (e *grokE2E) ask(t *testing.T, node int, key, path string, body any) reply {
	t.Helper()
	method := http.MethodPost
	if body == nil {
		method = http.MethodGet
	}
	return send(t, method, e.nodes[node].baseURL+path, key, body)
}

// relay is ask for a call that succeeds with exactly one request to xAI, which it returns too.
func (e *grokE2E) relay(t *testing.T, node int, key, path string, body any) (reply, xaiCall) {
	t.Helper()
	before := e.xai.count()
	r := e.ask(t, node, key, path, body)
	calls := e.xai.since(before)
	if r.status != http.StatusOK || len(calls) != 1 {
		t.Fatalf("node %d %s: HTTP %d with %d calls of xAI: %.2000s", node+1, path, r.status, len(calls), r.body)
	}
	return r, calls[0]
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(40 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
	}
}

// tenant is one account alone in its group, and a key of the administrator for that group.
type tenant struct {
	name, token, key string
	group, account   int64
	remote           int64  // grok-hub's id of the account
	hubKey           string // grok-hub's key of the account
}

func (e *grokE2E) newGroup(name string) int64 {
	return e.api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": name, "description": "", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
}

func (e *grokE2E) newKey(api *codexWireAPI, name string, group int64) string {
	return api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{"name": name, "group_id": group}).Get("key").String()
}

func legacyGrokCredentials(name string) map[string]any {
	return map[string]any{"access_token": "at-" + name, "refresh_token": "rt-" + name, "user_id": "user-" + name,
		"email": name + "@grok.test", "expires_at": time.Now().Add(6 * time.Hour).Unix()}
}

// newTenant makes an account on grok-hub and saves one here that is bound to it.
func (e *grokE2E) newTenant(t *testing.T, name string, account map[string]any) tenant {
	t.Helper()
	tn := tenant{name: name, token: "at-" + name, group: e.newGroup("grok-" + name)}
	made := e.hub(t, http.MethodPost, "/accounts/import", legacyGrokCredentials(name))
	if made.status != http.StatusOK {
		t.Fatalf("grok-hub did not take the tokens of %s: HTTP %d %s", name, made.status, made.body)
	}
	body := map[string]any{
		"name": name, "plugin_key": "grok_build", "type": "grok_oauth", "group_ids": []int64{tn.group},
		"max_concurrency": 10, "schedulable": true, "credentials": map[string]any{"account_api_key": made.get("data.account_api_key")},
	}
	for k, v := range account {
		body[k] = v
	}
	tn.account = e.api.mustOK(http.MethodPost, "/accounts", body).Get("id").Int()
	tn.key = e.newKey(e.api, "grok-"+name, tn.group)
	e.bind(t, &tn)
	return tn
}

// bind reads how the account is known to grok-hub from what the core stored.
func (e *grokE2E) bind(t *testing.T, tn *tenant) {
	t.Helper()
	stored := e.storedCredentials(t, tn.account)
	tn.remote, tn.hubKey = stored.Get("remote_account_id").Int(), stored.Get("account_api_key").String()
	if len(stored.Map()) != 2 || tn.remote <= 0 || !strings.HasPrefix(tn.hubKey, "gkh_ak_") {
		t.Fatalf("account %s is stored with %s, want the key and the id of grok-hub alone", tn.name, stored.Raw)
	}
}

// credentialCipher is the core's, of the master key startCodexWireCore gives it.
func credentialCipher(t *testing.T) (c *secret.Cipher, aad []byte) {
	t.Helper()
	c, err := secret.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return c, []byte("account:grok_build")
}

func (e *grokE2E) storedCredentials(t *testing.T, id int64) gjson.Result {
	t.Helper()
	var row model.Account
	if err := e.db.Gorm.WithContext(t.Context()).Take(&row, id).Error; err != nil {
		t.Fatal(err)
	}
	c, aad := credentialCipher(t)
	plain, err := c.Decrypt(row.CredentialsEnc, aad)
	if err != nil {
		t.Fatal(err)
	}
	return gjson.ParseBytes(plain)
}

func (e *grokE2E) account(id int64) gjson.Result {
	return e.api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", id), nil)
}

func (e *grokE2E) hubAccount(t *testing.T, tn tenant) reply {
	t.Helper()
	return e.hub(t, http.MethodGet, fmt.Sprintf("/accounts/%d", tn.remote), nil)
}

func wantUntouched(t *testing.T, acct gjson.Result) {
	t.Helper()
	if acct.Get("status").String() != "active" || acct.Get("cooldown_until").String() != "" {
		t.Errorf("the account was penalized: %s", acct.Raw)
	}
}

func responsesBody(extra map[string]any) map[string]any {
	return withFields(map[string]any{"model": grokModel, "input": "ping", "stream": false}, extra)
}

func chatBody(extra map[string]any) map[string]any {
	return withFields(map[string]any{"model": grokModel, "messages": []map[string]any{{"role": "user", "content": "ping"}}, "stream": false}, extra)
}

func withFields(body, extra map[string]any) map[string]any {
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// ---- the test

func TestRealGrokHubEndToEnd(t *testing.T) {
	db, mr := testutil.DB(t), miniredis.RunT(t)
	e := &grokE2E{db: db, xai: newMockXAI(t)}
	e.hubURL = startRealGrokHub(t, testutil.DSN(db), mr.Addr(), e.xai.srv.URL)
	builtinDir, trustKey := grokBuildBuiltin(t)
	for i := range e.nodes {
		e.nodes[i] = startCodexWireCore(t, db, mr, builtinDir, trustKey, fmt.Sprintf("grok-real-%d", i+1), "admin@grok-real.test", "Grok-Real-E2E-Pass-123!")
	}
	e.api = e.nodes[0].admin()
	e.admin = e.api.login()
	e.fund(e.admin)
	for _, name := range []string{grokModel, "grok-4.5", "grok-alias", "grok-imagine-image", "grok-imagine-video", "grok-voice"} {
		e.api.mustOK(http.MethodPost, "/prices", map[string]any{"model": name, "mode": "visual", "note": "e2e",
			"config": map[string]any{"tiers": []any{map[string]any{"name": "base", "unit": "request", "price": "0.001"}}, "rules": []any{}}})
	}

	legacy := e.storeLegacyAccount(t) // before there is a hub to import it into
	e.connectHub(t)

	t.Run("conversations", e.testConversations)
	t.Run("large body", e.testLargeBody)
	t.Run("media", e.testMedia)
	t.Run("legacy account", func(t *testing.T) { e.testLegacyAccount(t, legacy) })
	t.Run("verdicts", e.testVerdicts)
	t.Run("proxy test", e.testProxyTest)
	t.Run("usage", e.testUsage)
	t.Run("account events", e.testAccountEvents)
}

// testProxyTest tests a proxy from the account form: the console's ticket goes through the plugin to grok-hub, whose
// helper asks xAI through the proxy.
func (e *grokE2E) testProxyTest(t *testing.T) {
	const route = "/p/grok_build/proxy/test"
	exit := newRealHubTrackingProxy(t)
	saved := e.newProxy("test-exit", exit.port)
	node2 := e.nodes[1].admin()
	node2.login()
	ticket := func(api *codexWireAPI, choice map[string]any) string {
		return api.mustOK(http.MethodPost, "/account-types/grok_build/grok_oauth/proxy-ticket", choice).Get("ticket").String()
	}
	xaiHost, hubHost := strings.TrimPrefix(e.xai.srv.URL, "http://"), strings.TrimPrefix(e.hubURL, "http://")
	for name, choice := range map[string]map[string]any{
		"saved proxy": {"proxy_id": saved}, "pasted proxy": {"proxy_url": fmt.Sprintf("http://owner:e2e-proxy-secret@127.0.0.1:%d", exit.port)},
	} {
		for node, api := range []*codexWireAPI{e.api, node2} {
			before, carried := e.xai.count(), exit.countHost(xaiHost)
			res := api.mustOK(http.MethodPost, route, map[string]any{}, "X-Sub2API-Proxy-Ticket", ticket(api, choice))
			if !res.Get("ok").Bool() || res.Get("verdict").String() != "reachable" || res.Get("status_code").Int() != http.StatusUnauthorized ||
				res.Get("hub").String() != "grok-hub" || res.Get("helper").String() != "sub2api-grok-cli" || strings.Contains(res.Raw, "e2e-proxy-secret") {
				t.Errorf("node %d, %s: %s", node+1, name, res.Raw)
			}
			calls := e.xai.since(before)
			if len(calls) != 1 || calls[0].Path != "/v1/models" || calls[0].Token != "" || calls[0].Header.Get("User-Agent") != grokUserAgent {
				t.Fatalf("node %d, %s: calls of xAI %+v", node+1, name, calls)
			}
			if got := exit.countHost(xaiHost) - carried; got != 1 || exit.countHost(hubHost) != 0 {
				t.Errorf("node %d, %s: the proxy carried %d calls to xAI and %d to grok-hub", node+1, name, got, exit.countHost(hubHost))
			}
			if os.Getenv("GROK_E2E_EMBEDDED_HUB_BIN") != "" && calls[0].Header.Get("Accept-Encoding") != "gzip, br, deflate" {
				t.Errorf("node %d, %s: not sent by the real helper: %v", node+1, name, calls[0].Header)
			}
		}
	}

	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := gone.Addr().(*net.TCPAddr).Port
	_ = gone.Close()
	before := e.xai.count()
	dead := e.api.mustOK(http.MethodPost, route, map[string]any{}, "X-Sub2API-Proxy-Ticket", ticket(e.api, map[string]any{"proxy_id": e.newProxy("test-dead", port)}))
	if dead.Get("ok").Bool() || dead.Get("verdict").String() != "proxy_error" || len(e.xai.since(before)) != 0 {
		t.Errorf("a dead proxy: %s, %d calls of xAI", dead.Raw, len(e.xai.since(before)))
	}
}

// testUsage: whatever refreshes the quota asks xAI for the credits alone; the billing tab asks for the monthly bill too.
func (e *grokE2E) testUsage(t *testing.T) {
	const credits = "format=credits"
	tn := e.newTenant(t, "usage", nil)
	refresh := func() {
		t.Helper()
		before := len(e.xai.billing(tn.token))
		snap := e.api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota?force=true", tn.account), nil)
		if snap.Get(`windows.#(key=="weekly").utilization`).String() == "" || len(e.xai.billing(tn.token)) == before {
			t.Errorf("the refresh did not ask xAI: %s", snap.Raw)
		}
	}
	refresh()
	if got := e.xai.billing(tn.token); slices.ContainsFunc(got, func(q string) bool { return q != credits }) {
		t.Errorf("a quota refresh asked for %q", got)
	}
	tab := e.api.mustOK(http.MethodPost, "/p/grok_build/billing/probe", map[string]any{"account_id": tn.account})
	monthly := func() int {
		return len(slices.DeleteFunc(e.xai.billing(tn.token), func(q string) bool { return q == credits }))
	}
	if tab.Get("monthly_limit_cents").Int() != 15000 || monthly() != 1 {
		t.Errorf("billing tab: %s after %d monthly queries", tab.Raw, monthly())
	}
	refresh()
	if monthly() != 1 {
		t.Errorf("a refresh after the billing tab asked for the monthly bill: %q", e.xai.billing(tn.token))
	}
}

func (e *grokE2E) fund(user int64) {
	e.api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", user),
		map[string]any{"amount": "100", "credit": true, "note": "seed"}, "Idempotency-Key", fmt.Sprintf("grok-e2e-%d", user))
}

// connectHub saves the hub in the plugin settings, then one of the hub's settings alone: the identity must go on
// following the official client.
func (e *grokE2E) connectHub(t *testing.T) {
	t.Helper()
	settings := map[string]any{"hub_base_url": e.hubURL, "hub_api_key": grokAdminKey}
	e.api.mustOK(http.MethodPut, "/plugins/grok_build/settings", map[string]any{"values": settings})
	node2 := e.nodes[1].admin()
	node2.login()
	for _, api := range []*codexWireAPI{e.api, node2} {
		waitFor(t, "both nodes reach grok-hub", func() bool {
			_, r := api.call(http.MethodGet, "/p/grok_build/hub/settings", nil)
			return r.Get("data.reachable").Bool()
		})
	}
	probe := e.api.mustOK(http.MethodPost, "/p/grok_build/hub/test", map[string]any{})
	if !probe.Get("health_ok").Bool() || !probe.Get("auth_ok").Bool() {
		t.Fatalf("hub test = %s", probe.Raw)
	}
	settings["session_pool_size"] = 8
	e.api.mustOK(http.MethodPut, "/plugins/grok_build/settings", map[string]any{"values": settings})
	r := e.hub(t, http.MethodGet, "/settings", nil)
	for field, want := range map[string]string{
		"session_pool_size": "8", "user_agent": grokUserAgent,
		"configured_client_version": "", "configured_client_identifier": "", "configured_user_agent": "",
	} {
		if got := r.get("data." + field); got != want {
			t.Errorf("hub setting %s = %q, want %q", field, got, want)
		}
	}
}

func (e *grokE2E) testConversations(t *testing.T) {
	tn := e.newTenant(t, "talk", nil)
	identity := func(c xaiCall) [4]string {
		return [4]string{c.Header.Get("X-Grok-Agent-Id"), c.Header.Get("User-Agent"), c.Header.Get("X-Grok-Session-Id"), c.Header.Get("X-Grok-Conv-Id")}
	}
	conversation := func(c xaiCall) string { return c.Header.Get("X-Grok-Conv-Id") }
	// wantShape checks what every call has: a UUID v5 agent, one UUID v7 for the conversation and its session, and,
	// although xAI sets one with every answer, no cookie.
	wantShape := func(what string, c xaiCall) {
		t.Helper()
		id := identity(c)
		if slices.Contains(id[:], "") || id[1] != grokUserAgent || id[2] != id[3] || len(id[0]) != 36 || len(id[2]) != 36 || id[0][14] != '5' || id[2][14] != '7' {
			t.Fatalf("%s: identity %q", what, id)
		}
		if cookies := c.Header.Values("Cookie"); len(cookies) != 0 {
			t.Errorf("%s: cookies %q", what, cookies)
		}
	}

	// One caller's conversation looks the same whatever node, endpoint and mode it uses.
	var first xaiCall
	for i := range 8 {
		node, chat, stream := i%2, i&2 != 0, i&4 != 0
		path, body := "/v1/responses", responsesBody
		if chat {
			path, body = "/v1/chat/completions", chatBody
		}
		r, call := e.relay(t, node, tn.key, path, body(map[string]any{"prompt_cache_key": "shared", "stream": stream}))
		if media := r.header.Get("Content-Type"); strings.HasPrefix(media, "text/event-stream") != stream || !bytes.Contains(r.body, []byte("pong ")) {
			t.Errorf("node %d %s stream=%v: %s %s", node+1, path, stream, media, r.body)
		}
		if r.header.Get("Set-Cookie") != "" {
			t.Error("the client got a cookie of the account")
		}
		if i == 0 {
			first = call
		}
		wantShape(fmt.Sprintf("node %d %s stream=%v", node+1, path, stream), call)
		if identity(call) != identity(first) {
			t.Errorf("node %d %s stream=%v: identity %q, want %q", node+1, path, stream, identity(call), identity(first))
		}
		if group := call.Header.Get("X-Grok-Conv-Group-Id"); len(group) != 36 || group[14] != '5' || group != first.Header.Get("X-Grok-Conv-Group-Id") {
			t.Errorf("node %d %s stream=%v: conversation group %q", node+1, path, stream, group)
		}
		if turn := call.Header.Get("X-Grok-Turn-Idx"); turn != strconv.Itoa(i+1) {
			t.Errorf("node %d %s stream=%v: turn %q, want %d", node+1, path, stream, turn, i+1)
		}
	}

	// Another user, and another key of the same user, with the same cache key are other conversations of the account.
	e.api.mustOK(http.MethodPost, "/users", map[string]any{"email": "other@grok-real.test", "password": "Other-Pass-123!"})
	other := &codexWireAPI{n: e.nodes[1]}
	login := other.mustOK(http.MethodPost, "/auth/login", map[string]any{"email": "other@grok-real.test", "password": "Other-Pass-123!"})
	other.token = login.Get("access_token").String()
	e.fund(login.Get("user.id").Int())
	stranger := e.newKey(other, "stranger", tn.group)
	seen := []string{conversation(first)}
	for name, key := range map[string]string{"another user": stranger, "another key": e.newKey(e.api, "second", tn.group)} {
		for node := range e.nodes {
			_, call := e.relay(t, node, key, "/v1/responses", responsesBody(map[string]any{"prompt_cache_key": "shared"}))
			if node == 0 {
				if slices.Contains(seen, conversation(call)) {
					t.Errorf("%s shares a conversation", name)
				}
				seen = append(seen, conversation(call))
			}
			wantShape(fmt.Sprintf("%s on node %d", name, node+1), call)
			if got := identity(call); got[3] != seen[len(seen)-1] || got[0] != identity(first)[0] {
				t.Errorf("%s on node %d: identity %q", name, node+1, got)
			}
		}
	}

	// previous_response_id continues the conversation on the other node, for its owner only.
	turn1, start := e.relay(t, 0, tn.key, "/v1/responses", responsesBody(map[string]any{"prompt_cache_key": "chain"}))
	next := responsesBody(map[string]any{"previous_response_id": turn1.get("id")})
	if _, call := e.relay(t, 1, tn.key, "/v1/responses", next); conversation(call) != conversation(start) || conversation(call) == conversation(first) {
		t.Errorf("turn 2 ran in conversation %s, turn 1 in %s", conversation(call), conversation(start))
	}
	before := e.xai.count()
	forged := e.ask(t, 1, stranger, "/v1/responses", next)
	if calls := e.xai.since(before); forged.status != http.StatusBadRequest || len(calls) != 0 {
		t.Errorf("a foreign previous_response_id: HTTP %d, %d calls of xAI: %s", forged.status, len(calls), forged.body)
	}
	wantUntouched(t, e.account(tn.account))
}

func (e *grokE2E) testLargeBody(t *testing.T) {
	tn := e.newTenant(t, "large", nil)
	text := strings.Repeat("Grok conversations grow. ", largeJSONBody/10)
	var orders [][]string
	for node := range e.nodes {
		_, call := e.relay(t, node, tn.key, "/v1/responses", responsesBody(map[string]any{"input": text, "prompt_cache_key": "large"}))
		if got := gjson.GetBytes(call.Body, "input").String(); got != text {
			t.Fatalf("node %d: %d bytes of input arrived, want %d", node+1, len(got), len(text))
		}
		orders = append(orders, slices.DeleteFunc(call.Order, func(n string) bool { return n == "host" || n == "content-length" }))
		if os.Getenv("GROK_E2E_EMBEDDED_HUB_BIN") == "" {
			continue
		}
		if sent, accepted := call.Header.Get("Content-Encoding"), call.Header.Get("Accept-Encoding"); sent != "zstd" || accepted != "gzip, br, deflate" {
			t.Errorf("node %d: content-encoding %q, accept-encoding %q", node+1, sent, accepted)
		}
	}
	if os.Getenv("GROK_E2E_EMBEDDED_HUB_BIN") == "" {
		return // the stand-in neither compresses nor orders
	}
	// The order of the official client.
	want := []string{
		"content-type", "user-agent", "x-xai-token-auth", "x-authenticateresponse", "x-grok-client-mode", "x-grok-client-version",
		"x-grok-user-id", "x-grok-conv-group-id", "x-grok-client-identifier", "authorization", "x-grok-conv-id", "x-grok-req-id", "x-grok-model-override",
		"x-grok-session-id", "x-grok-agent-id", "x-grok-turn-idx", "accept", "content-encoding", "accept-encoding",
	}
	for node, order := range orders {
		if !slices.Equal(order, want) {
			t.Errorf("node %d: header order\n%q, want\n%q", node+1, order, want)
		}
	}
}

func (e *grokE2E) testMedia(t *testing.T) {
	const tail = " user-agent x-grok-client-version x-grok-client-identifier accept-encoding"
	order := map[string]string{ // of the official client
		"/v1/images/generations": "content-type authorization x-grok-session-id accept" + tail,
		"/v1/videos/generations": "authorization x-grok-session-id content-type accept" + tail,
		"/v1/videos/video-1":     "authorization x-grok-session-id accept content-type" + tail,
	}
	tn := e.newTenant(t, "media", nil)
	for _, tc := range []struct {
		path, upstream string
		body           any
		answer         string
	}{
		{"/v1/images/generations", "/v1/images/generations", map[string]any{"model": "grok-imagine-image", "prompt": "a cat"}, "aW1hZ2U="},
		// Only conversations are compressed, however large the body is.
		{"/v1/images/generations", "/v1/images/generations", map[string]any{"model": "grok-imagine-image", "prompt": strings.Repeat("a cat ", largeJSONBody/5)}, "aW1hZ2U="},
		{"/grok/v1/videos/generations", "/v1/videos/generations", map[string]any{"model": "grok-imagine-video", "prompt": "a cat"}, "video-1"},
		{"/grok/v1/videos/video-1", "/v1/videos/video-1", nil, "https://vidgen.x.ai/video-1.mp4"},
	} {
		for node := range e.nodes {
			r, call := e.relay(t, node, tn.key, tc.path, tc.body)
			if call.Path != tc.upstream || call.Token != tn.token || !bytes.Contains(r.body, []byte(tc.answer)) {
				t.Errorf("node %d %s: xAI was asked %s, the client got %s", node+1, tc.path, call.Path, r.body)
			}
			if h := call.Header; h.Get("User-Agent") != grokMediaUserAgent || h.Get("X-Grok-Session-Id") == "" || h.Get("Content-Encoding") != "" {
				t.Errorf("node %d %s: user-agent %q, session %q, content-encoding %q", node+1, tc.path,
					h.Get("User-Agent"), h.Get("X-Grok-Session-Id"), h.Get("Content-Encoding"))
			}
			sent := strings.Join(slices.DeleteFunc(call.Order, func(n string) bool { return n == "host" || n == "content-length" }), " ")
			if os.Getenv("GROK_E2E_EMBEDDED_HUB_BIN") != "" && sent != order[tc.upstream] {
				t.Errorf("node %d %s: header order\n%s, want\n%s", node+1, tc.path, sent, order[tc.upstream])
			}
		}
	}
	for node := range e.nodes {
		r, call := e.relay(t, node, tn.key, "/grok/v1/tts", map[string]any{"text": "hello", "voice_id": "eve"})
		if call.Path != "/v1/tts" || r.header.Get("Content-Type") != "audio/mpeg" || string(r.body) != ttsAudio {
			t.Errorf("node %d: tts answered %s with %d bytes, want %d unchanged", node+1, r.header.Get("Content-Type"), len(r.body), len(ttsAudio))
		}
	}
	e.testSpeechForm(t, tn)
}

// testSpeechForm uploads a recording: the form reaches xAI byte for byte, with the boundary the client chose.
func (e *grokE2E) testSpeechForm(t *testing.T, tn tenant) {
	const formType = `multipart/form-data; boundary="grok e2e"`
	form := "--grok e2e\r\nContent-Disposition: form-data; name=\"language\"\r\n\r\nen\r\n" +
		"--grok e2e\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.mp3\"\r\nContent-Type: audio/mpeg\r\n\r\n" + ttsAudio + "\r\n--grok e2e--\r\n"
	for node := range e.nodes {
		before := e.xai.count()
		r := sendRaw(t, http.MethodPost, e.nodes[node].baseURL+"/grok/v1/stt", tn.key, formType, []byte(form))
		calls := e.xai.since(before)
		if r.status != http.StatusOK || r.get("text") != "heard you" || len(calls) != 1 {
			t.Fatalf("node %d: stt answered HTTP %d %s after %d calls of xAI", node+1, r.status, r.body, len(calls))
		}
		if c := calls[0]; c.Path != "/v1/stt" || c.Token != tn.token || c.Header.Get("Content-Type") != formType || string(c.Body) != form {
			t.Errorf("node %d: xAI got %s as %q with %d bytes, want the form of %d bytes unchanged", node+1, c.Path, c.Header.Get("Content-Type"), len(c.Body), len(form))
		}
	}
	// The endpoint takes JSON as before, and no other body.
	if _, call := e.relay(t, 0, tn.key, "/grok/v1/stt", map[string]any{"url": "https://example.com/a.mp3"}); gjson.GetBytes(call.Body, "url").String() == "" {
		t.Errorf("a JSON request arrived as %s", call.Body)
	}
	if r := sendRaw(t, http.MethodPost, e.nodes[0].baseURL+"/grok/v1/stt", tn.key, "audio/mpeg", []byte(ttsAudio)); r.status != http.StatusBadRequest {
		t.Errorf("a bare recording: HTTP %d %s", r.status, r.body)
	}
}

const legacyAgentID = "3f2b8c1e-5a4d-4c6b-9e7f-0a1b2c3d4e5f"

// storeLegacyAccount puts an account into the database as grok_build 0.3.x stored it.
func (e *grokE2E) storeLegacyAccount(t *testing.T) tenant {
	t.Helper()
	tn := tenant{name: "legacy", token: "at-legacy", group: e.newGroup("grok-legacy")}
	tn.account = e.api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": tn.name, "plugin_key": "grok_build", "type": "grok_oauth", "group_ids": []int64{tn.group}, "schedulable": true,
		"credentials": map[string]any{"account_api_key": "gkh_ak_replaced_below"},
	}).Get("id").Int()
	tn.key = e.newKey(e.api, "grok-legacy", tn.group)
	plain, _ := json.Marshal(withFields(legacyGrokCredentials(tn.name), map[string]any{"agent_id": legacyAgentID}))
	c, aad := credentialCipher(t)
	sealed, err := c.Encrypt(plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.Gorm.WithContext(t.Context()).Model(&model.Account{}).Where("id = ?", tn.account).Update("credentials_enc", sealed).Error; err != nil {
		t.Fatal(err)
	}
	return tn
}

func (e *grokE2E) testLegacyAccount(t *testing.T, tn tenant) {
	if r := e.ask(t, 0, tn.key, "/v1/responses", responsesBody(nil)); r.status == http.StatusOK {
		t.Fatalf("an account that was not imported serves: %s", r.body)
	}
	// Saving the old tokens as they are does not import them: the form cannot name the account's proxy.
	status, refused := e.api.call(http.MethodPatch, fmt.Sprintf("/accounts/%d", tn.account), map[string]any{
		"credentials": withFields(legacyGrokCredentials(tn.name), map[string]any{"agent_id": legacyAgentID}),
	})
	if status < 400 || status >= 500 || !strings.Contains(refused.Raw, "Import to Grok Hub") {
		t.Errorf("saving the old tokens: HTTP %d %s", status, refused.Raw)
	}
	if found := e.hub(t, http.MethodGet, "/accounts?search=legacy", nil); found.get("data.total") != "0" {
		t.Errorf("grok-hub has the account before it was imported: %s", found.body)
	}
	// Existing accounts move through this route alone.
	imported := e.api.mustOK(http.MethodPost, "/p/grok_build/account/import-legacy", map[string]any{"account_id": tn.account})
	again := e.api.mustOK(http.MethodPost, "/p/grok_build/account/import-legacy", map[string]any{"account_id": tn.account})
	if again.Raw != imported.Raw {
		t.Errorf("importing twice gave %s and %s", imported.Raw, again.Raw)
	}
	e.api.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", tn.account), map[string]any{"credentials": map[string]any{
		"account_api_key": imported.Get("account_api_key").String(), "remote_account_id": imported.Get("remote_account_id").Int(),
	}})
	e.bind(t, &tn)
	if tn.remote != imported.Get("remote_account_id").Int() {
		t.Fatalf("stored account %d, imported %s", tn.remote, imported.Raw)
	}
	waitFor(t, "the imported account serves", func() bool {
		return e.ask(t, 1, tn.key, "/v1/responses", responsesBody(nil)).status == http.StatusOK
	})
	_, call := e.relay(t, 0, tn.key, "/v1/responses", responsesBody(nil))
	if call.Token != tn.token || call.Header.Get("X-Grok-Agent-Id") != legacyAgentID {
		t.Errorf("sent as %s with agent %s, want the token and the agent of before", call.Token, call.Header.Get("X-Grok-Agent-Id"))
	}

	// xAI stops taking the token. However many requests run into that on both nodes, grok-hub renews it once.
	e.xai.refuse(tn.token, func(xaiCall) *xaiAnswer {
		return &xaiAnswer{status: http.StatusUnauthorized, body: `{"error":{"code":"unauthenticated:bad-credentials","message":"token expired"}}`}
	})
	before := e.xai.count()
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			r := e.ask(t, i%2, tn.key, "/v1/responses", responsesBody(nil))
			if r.status != http.StatusOK {
				t.Errorf("request %d during the renewal: HTTP %d %s", i, r.status, r.body)
			}
		})
	}
	wg.Wait()
	var renewals []xaiCall
	for _, c := range e.xai.since(before) {
		if c.Path == "/oauth2/token" {
			renewals = append(renewals, c)
		} else if c.Token != tn.token && !strings.HasPrefix(c.Token, "renewed-at-") {
			t.Errorf("a call with token %q", c.Token)
		}
	}
	if len(renewals) != 1 || !strings.Contains(string(renewals[0].Body), "refresh_token=rt-legacy") || renewals[0].Header.Get("User-Agent") != grokUserAgent {
		t.Errorf("renewals = %+v, want one by grok-hub", renewals)
	}
	// The core has nothing left it could renew with, and nothing was written back to it.
	acct := e.account(tn.account)
	wantUntouched(t, acct)
	if acct.Get("refresh").Raw != "null" {
		t.Errorf("the core renews the account itself: %s", acct.Get("refresh").Raw)
	}
	e.bind(t, &tn)
}

// hubRefuses checks grok-hub's own answer to a call on the account: a plain HTTP error that says everything in its
// status and body.
func (e *grokE2E) hubRefuses(t *testing.T, tn tenant, status int, code string) {
	t.Helper()
	r := send(t, http.MethodPost, e.hubURL+"/v1/responses", tn.hubKey, responsesBody(nil))
	if r.status != status || r.get("error.code") != code {
		t.Fatalf("grok-hub answers HTTP %d %s, want %d %s", r.status, r.body, status, code)
	}
	for name := range r.header {
		if lower := strings.ToLower(name); strings.HasPrefix(lower, "x-grok-hub-") || strings.HasPrefix(lower, "x-sub2api-") {
			t.Errorf("grok-hub's answer has the header %s", name)
		}
	}
}

func (e *grokE2E) testVerdicts(t *testing.T) {
	always := func(status int, body string) func(xaiCall) *xaiAnswer {
		return func(xaiCall) *xaiAnswer { return &xaiAnswer{status: status, body: body} }
	}

	t.Run("a proxy's HTML 403", func(t *testing.T) {
		blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<!doctype html><html><title>Access denied</title></html>")
		}))
		t.Cleanup(blocked.Close)
		tn := e.newTenant(t, "blocked-exit", map[string]any{"proxy_id": e.newProxy("blocked-exit", blocked.Listener.Addr().(*net.TCPAddr).Port)})
		waitFor(t, "grok-hub has the proxy", func() bool { return e.hubAccount(t, tn).get("data.has_proxy") == "true" })
		e.hubRefuses(t, tn, http.StatusBadGateway, "proxy_error")
		if r := e.ask(t, 0, tn.key, "/v1/responses", responsesBody(nil)); r.status < 500 {
			t.Errorf("the client got HTTP %d %s", r.status, r.body)
		}
		acct := e.account(tn.account)
		until, err := time.Parse(time.RFC3339, acct.Get("cooldown_until").String())
		if left := time.Until(until); acct.Get("status").String() != "active" || err != nil || left <= 0 || left > 10*time.Minute {
			t.Errorf("want a short cooldown alone: %s", acct.Raw)
		}
	})

	t.Run("content policy", func(t *testing.T) {
		tn := e.newTenant(t, "policy", nil)
		e.xai.refuse(tn.token, always(http.StatusForbidden, `{"code":"permission-denied","error":"Content violates usage guidelines."}`))
		e.hubRefuses(t, tn, http.StatusBadRequest, "content_policy_violation")
		before := e.xai.count()
		r := e.ask(t, 0, tn.key, "/v1/responses", responsesBody(nil))
		if r.status != http.StatusBadRequest || r.get("error.code") != "content_policy_violation" || !strings.Contains(r.get("error.message"), "usage guidelines") {
			t.Errorf("the client got HTTP %d %s", r.status, r.body)
		}
		if calls := e.xai.since(before); len(calls) != 1 {
			t.Errorf("xAI was asked %d times", len(calls))
		}
		wantUntouched(t, e.account(tn.account))
		e.xai.refuse(tn.token, nil)
		for node := range e.nodes {
			e.relay(t, node, tn.key, "/v1/responses", responsesBody(nil))
		}
	})

	t.Run("one model's quota", func(t *testing.T) {
		tn := e.newTenant(t, "model-quota", map[string]any{"model_mapping": map[string]string{"grok-alias": "grok-4.5"}})
		e.xai.refuse(tn.token, func(c xaiCall) *xaiAnswer {
			if gjson.GetBytes(c.Body, "model").String() != "grok-4.5" {
				return nil
			}
			return &xaiAnswer{status: http.StatusTooManyRequests, body: `{"error":{"message":"You have reached the usage limit for this model."}}`}
		})
		alias := responsesBody(map[string]any{"model": "grok-alias"})
		before := e.xai.count()
		if r := e.ask(t, 0, tn.key, "/v1/responses", alias); r.status == http.StatusOK || len(e.xai.since(before)) != 1 {
			t.Fatalf("HTTP %d with %d calls of xAI: %s", r.status, len(e.xai.since(before)), r.body)
		}
		for node := range e.nodes {
			before := e.xai.count()
			if r := e.ask(t, node, tn.key, "/v1/responses", alias); r.status == http.StatusOK || len(e.xai.since(before)) != 0 {
				t.Errorf("node %d tried the model again: HTTP %d, %d calls", node+1, r.status, len(e.xai.since(before)))
			}
			e.relay(t, node, tn.key, "/v1/responses", responsesBody(nil))
		}
		wantUntouched(t, e.account(tn.account))
	})

	t.Run("the account's quota", func(t *testing.T) {
		tn := e.newTenant(t, "account-quota", nil)
		e.xai.refuse(tn.token, func(c xaiCall) *xaiAnswer {
			if c.Path == "/v1/billing" {
				return nil
			}
			return &xaiAnswer{status: http.StatusTooManyRequests, body: `{"error":{"code":"insufficient_quota","message":"You are out of credits."}}`}
		})
		e.hubRefuses(t, tn, http.StatusTooManyRequests, "account_quota_exhausted")
		if r := e.ask(t, 0, tn.key, "/v1/responses", responsesBody(nil)); r.status == http.StatusOK {
			t.Fatalf("the client got %s", r.body)
		}
		paused := func() gjson.Result {
			t.Helper()
			acct := e.account(tn.account)
			if acct.Get("status").String() != "auto_disabled" || !strings.HasPrefix(acct.Get("status_reason").String(), "Upstream account quota exhausted") {
				t.Fatalf("want the account paused for its quota: %s", acct.Raw)
			}
			return acct
		}
		paused()
		refresh := func(percent float64) {
			t.Helper()
			e.xai.useCredits(percent)
			snap := e.api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota?force=true", tn.account), nil)
			if got := snap.Get(`windows.#(key=="weekly").utilization`).Float(); got != percent {
				t.Fatalf("utilization %v, want %v: %s", got, percent, snap.Raw)
			}
		}
		refresh(100)
		paused()
		e.xai.refuse(tn.token, nil)
		refresh(12.5)
		wantUntouched(t, e.account(tn.account))
		for node := range e.nodes {
			waitFor(t, "the account serves again", func() bool {
				return e.ask(t, node, tn.key, "/v1/responses", responsesBody(nil)).status == http.StatusOK
			})
		}
	})

	t.Run("a ban", func(t *testing.T) {
		tn := e.newTenant(t, "banned", nil)
		e.xai.refuse(tn.token, always(http.StatusForbidden, `{"error":{"code":"account_suspended","message":"Your account has been suspended."}}`))
		e.hubRefuses(t, tn, http.StatusForbidden, "account_banned")
		if r := e.ask(t, 0, tn.key, "/v1/responses", responsesBody(nil)); r.status == http.StatusOK {
			t.Fatalf("the client got %s", r.body)
		}
		acct := e.account(tn.account)
		if acct.Get("status").String() != "auto_disabled" || !strings.HasPrefix(acct.Get("status_reason").String(), "Upstream account banned") {
			t.Errorf("want the account disabled for the ban: %s", acct.Raw)
		}
	})

	t.Run("a ban inside a stream", func(t *testing.T) {
		tn := e.newTenant(t, "banned-midway", nil)
		e.xai.refuse(tn.token, func(xaiCall) *xaiAnswer {
			return &xaiAnswer{contentType: "text/event-stream", body: "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_b\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\n" +
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"m\",\"output_index\":0,\"content_index\":0,\"delta\":\"half an ans\"}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"code\":\"account_suspended\",\"message\":\"Your account has been suspended.\"}\n\n"}
		})
		r := e.ask(t, 1, tn.key, "/v1/responses", responsesBody(map[string]any{"stream": true}))
		if r.status != http.StatusOK || !bytes.Contains(r.body, []byte("half an ans")) || !bytes.Contains(r.body, []byte("account_banned")) {
			t.Fatalf("want the start of the answer and the hub's error event: HTTP %d %s", r.status, r.body)
		}
		waitFor(t, "the account is disabled for the ban", func() bool {
			acct := e.account(tn.account)
			return acct.Get("status").String() == "auto_disabled" && strings.HasPrefix(acct.Get("status_reason").String(), "Upstream account banned")
		})
		lastFailure(t, e.api, tn.account)
		sum := e.api.mustOK(http.MethodPost, "/p/grok_build/issue/summary", map[string]any{"account_ids": []int64{tn.account}})
		if got := sum.Get(fmt.Sprintf("accounts.%d.code", tn.account)).String(); got != "account_banned" {
			t.Errorf("issue summary: %s", sum.Raw)
		}
	})
}

func (e *grokE2E) newProxy(name string, port int) int64 {
	return e.api.mustOK(http.MethodPost, "/proxies", map[string]any{"name": name, "protocol": "http", "host": "127.0.0.1", "port": port}).Get("id").Int()
}

func (e *grokE2E) testAccountEvents(t *testing.T) {
	tn := e.newTenant(t, "events", nil)
	path := fmt.Sprintf("/accounts/%d", tn.account)
	waitFor(t, "grok-hub has the name", func() bool { return e.hubAccount(t, tn).get("data.name") == "events" })

	exit := newRealHubTrackingProxy(t)
	e.api.mustOK(http.MethodPatch, path, map[string]any{"name": "events renamed", "proxy_id": e.newProxy("events-exit", exit.port)})
	waitFor(t, "grok-hub has the new name and proxy", func() bool {
		r := e.hubAccount(t, tn)
		return r.get("data.name") == "events renamed" && r.get("data.has_proxy") == "true"
	})
	e.relay(t, 1, tn.key, "/v1/responses", responsesBody(nil))
	xaiHost, hubHost := strings.TrimPrefix(e.xai.srv.URL, "http://"), strings.TrimPrefix(e.hubURL, "http://")
	if exit.countHost(xaiHost) != 1 || exit.countHost(hubHost) != 0 {
		t.Errorf("the proxy carried %d calls to xAI and %d to grok-hub, want 1 and 0", exit.countHost(xaiHost), exit.countHost(hubHost))
	}
	e.api.mustOK(http.MethodPatch, path, map[string]any{"proxy_id": nil})
	waitFor(t, "grok-hub dropped the proxy", func() bool { return e.hubAccount(t, tn).get("data.has_proxy") == "false" })

	node2 := e.nodes[1].admin()
	node2.login()
	testRejectedProxy(t, []*codexWireAPI{e.api, node2}, "grok_build", tn.account, exit.port, func(node int) {
		before := e.xai.count()
		if r := e.ask(t, node, tn.key, "/v1/responses", responsesBody(nil)); r.status == http.StatusOK || len(e.xai.since(before)) != 0 {
			t.Errorf("node %d: HTTP %d with %d calls of xAI while grok-hub refuses the proxy", node+1, r.status, len(e.xai.since(before)))
		}
	}, func(node int) bool {
		return e.ask(t, node, tn.key, "/v1/responses", responsesBody(nil)).status == http.StatusOK
	})

	e.api.mustOK(http.MethodDelete, path, nil)
	waitFor(t, "grok-hub deleted the account", func() bool { return e.hubAccount(t, tn).status == http.StatusNotFound })
}
