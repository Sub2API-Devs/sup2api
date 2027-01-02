package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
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
	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/sdk/pkgsig"
)

// The tests of this file's users run whole core nodes, each with its own
// plugin processes, over one PostgreSQL and one Redis. The plugin is
// next/e2e/testplugins/remotehub, compiled and installed as a built-in one.

func runResponsesWSTurns(t *testing.T, coreBaseURL, gatewayAPIKey string, payloads ...map[string]any) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(coreBaseURL, "http") + "/v1/responses"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + gatewayAPIKey}},
	})
	if err != nil {
		t.Fatalf("dial WS %s: %v", wsURL, err)
	}
	defer conn.CloseNow()

	out := make([]string, 0, len(payloads))
	for i, createPayload := range payloads {
		raw, _ := json.Marshal(createPayload)
		if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatalf("write WS response.create turn %d: %v", i+1, err)
		}
		for {
			_, msg, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("read WS turn %d until response.completed: %v", i+1, err)
			}
			if gjson.GetBytes(msg, "type").String() == "response.completed" {
				out = append(out, string(msg))
				break
			}
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "ok")
	return out
}

var (
	remoteHubOnce  sync.Once
	cachedPkgName  string
	cachedPkgZip   []byte
	cachedTrustKey string
	cachedPkgErr   error
)

func buildRemoteHub(t *testing.T, builtinDir string) string {
	t.Helper()
	remoteHubOnce.Do(func() {
		cachedPkgName, cachedPkgZip, cachedTrustKey, cachedPkgErr = compileRemoteHub()
	})
	if cachedPkgErr != nil {
		t.Fatal(cachedPkgErr)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, cachedPkgName), cachedPkgZip, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, "install-only.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return cachedTrustKey
}

func compileRemoteHub() (pkgName string, pkgZip []byte, trustKey string, err error) {
	_, thisFile, _, _ := goruntime.Caller(0)
	serverDir := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	pluginDir := filepath.Clean(filepath.Join(serverDir, "..", "e2e", "testplugins", "remotehub"))

	manifestBytes, err := os.ReadFile(filepath.Join(pluginDir, "manifest.json"))
	if err != nil {
		return "", nil, "", err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return "", nil, "", err
	}

	tmpDir, err := os.MkdirTemp("", "remotehub-build-*")
	if err != nil {
		return "", nil, "", err
	}
	defer os.RemoveAll(tmpDir)

	binTmp := filepath.Join(tmpDir, "plugin")
	if goruntime.GOOS == "windows" {
		binTmp += ".exe"
	}
	const sdk = "github.com/Sub2API-Devs/sup2api/sdk/pluginsdk"
	cmd := exec.Command("go", "build", "-o", binTmp, "-ldflags", fmt.Sprintf("-X %s.buildKey=%s -X %s.buildVersion=%s", sdk, m.Key, sdk, m.Version), ".")
	cmd.Dir = pluginDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", nil, "", fmt.Errorf("build remotehub: %w\n%s", err, out)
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

	if files[m.UI.Native.Entry], err = os.ReadFile(filepath.Join(pluginDir, filepath.FromSlash(m.UI.Native.Entry))); err != nil {
		return "", nil, "", err
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, "", err
	}
	const keyID = "core-node-dev"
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

func remoteHubBuiltin(t *testing.T) (builtinDir, trustKey string) {
	t.Helper()
	workDir, err := os.MkdirTemp("", "s2w-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	builtinDir = filepath.Join(workDir, "builtin")
	if err := os.MkdirAll(builtinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return builtinDir, buildRemoteHub(t, builtinDir)
}

type coreNode struct {
	t                     *testing.T
	baseURL               string
	log                   *lockedBuffer
	cli                   *http.Client
	adminEmail, adminPass string
}

func runCoreNode(ctx context.Context, cfg *config.Config, version string, log *slog.Logger) error {
	b := &boot{ctx: ctx, cfg: cfg, version: version, log: log, stopper: newTeardown()}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		b.stopper.run(sctx)
	}()
	if err := b.openStorage(); err != nil {
		return err
	}
	if err := b.startCluster(); err != nil {
		return err
	}
	trust, err := b.buildCoreServices()
	if err != nil {
		return err
	}
	if err := b.startPluginRuntime(trust); err != nil {
		return err
	}
	b.buildBackground()
	if err := b.startBackground(); err != nil {
		return err
	}
	return b.startHTTP()
}

var coreNodeNextPort atomic.Uint32

func pickCoreNodeAddr(t *testing.T) string {
	t.Helper()
	for range 64 {
		seq := coreNodeNextPort.Add(17)
		p := 19100 + int((time.Now().UnixNano()+int64(seq))%10000)
		if p < 19100 {
			p += 10000
		}
		addr := fmt.Sprintf("127.0.0.1:%d", p)
		if ln, err := net.Listen("tcp", addr); err == nil {
			_ = ln.Close()
			return addr
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func startCoreNode(t *testing.T, db *store.DB, mr *miniredis.Miniredis, builtinDir, trustKey, nodeID, adminEmail, adminPass string) *coreNode {
	t.Helper()
	for attempt := range 4 {
		n, bindBusy := tryStartCoreNode(t, db, mr, builtinDir, trustKey, nodeID, adminEmail, adminPass)
		if !bindBusy {
			return n
		}
		t.Logf("retrying core %s startup after transient port collision (attempt %d)", nodeID, attempt+1)
	}
	n, _ := tryStartCoreNode(t, db, mr, builtinDir, trustKey, nodeID, adminEmail, adminPass)
	return n
}

func tryStartCoreNode(t *testing.T, db *store.DB, mr *miniredis.Miniredis, builtinDir, trustKey, nodeID, adminEmail, adminPass string) (*coreNode, bool) {
	t.Helper()
	workDir, err := os.MkdirTemp("", "s2n-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	shared := filepath.Join(filepath.Dir(builtinDir), "blobs")
	for _, dir := range []string{filepath.Join(workDir, "p"), shared} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	blobsLink := filepath.Join(workDir, "p", "blobs")
	if err := os.Symlink(shared, blobsLink); err != nil {
		if goruntime.GOOS == "windows" {
			if out, jErr := exec.Command("cmd", "/c", "mklink", "/J", blobsLink, shared).CombinedOutput(); jErr != nil {
				t.Fatalf("symlink/junction %s -> %s: %v (%s)", blobsLink, shared, err, out)
			}
		} else {
			t.Fatal(err)
		}
	}
	coreAddr := pickCoreNodeAddr(t)

	cfg := &config.Config{
		HTTPAddr:               coreAddr,
		PublicURL:              "http://" + coreAddr,
		NodeID:                 nodeID,
		DatabaseURL:            testutil.DSN(db),
		RedisURL:               "redis://" + mr.Addr(),
		MasterKey:              bytes.Repeat([]byte{7}, 32),
		BootstrapAdminEmail:    adminEmail,
		BootstrapAdminPassword: adminPass,
		AllowPrivateUpstream:   true,
		Plugins: config.PluginConfig{
			DataDir:            filepath.Join(workDir, "p"),
			RunDir:             filepath.Join(workDir, "r"),
			BuiltinDir:         builtinDir,
			DevMode:            true,
			VerifySignatures:   true,
			OfficialRootKeys:   []string{trustKey},
			EgressAllowPrivate: true,
			MaxPackageBytes:    64 << 20,
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan struct{})
	var runErr error
	coreLog := &lockedBuffer{}
	n := &coreNode{
		t:          t,
		baseURL:    "http://" + coreAddr,
		log:        coreLog,
		cli:        &http.Client{Timeout: 30 * time.Second},
		adminEmail: adminEmail,
		adminPass:  adminPass,
	}
	go func() {
		defer close(exited)
		runErr = runCoreNode(ctx, cfg, "0.3.35", slog.New(slog.NewTextHandler(coreLog, nil)))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			t.Errorf("core node %s did not shut down within 15s", nodeID)
		}
	})
	deadline := time.Now().Add(120 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for core %s /healthz 200 (builtin plugin convergence); core log:\n%s", nodeID, coreLog)
		}
		select {
		case <-exited:
			if runErr != nil && strings.Contains(strings.ToLower(runErr.Error()), "address already in use") {
				cancel()
				return nil, true
			}
			t.Fatalf("core %s exited early: %v; core log:\n%s", nodeID, runErr, coreLog)
		default:
		}
		resp, err := n.cli.Get(n.baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return n, false
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type coreAPI struct {
	n     *coreNode
	token string
}

func (n *coreNode) admin() *coreAPI { return &coreAPI{n: n} }

func (a *coreAPI) login() int64 {
	a.n.t.Helper()
	data := a.mustOK(http.MethodPost, "/auth/login", map[string]any{"email": a.n.adminEmail, "password": a.n.adminPass})
	a.token = data.Get("access_token").String()
	return data.Get("user.id").Int()
}

func (a *coreAPI) call(method, path string, body any, headers ...string) (int, gjson.Result) {
	t := a.n.t
	t.Helper()
	doOnce := func(proof string) (int, []byte) {
		var rdr io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, a.n.baseURL+"/api/v1"+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if a.token != "" {
			req.Header.Set("Authorization", "Bearer "+a.token)
		}
		if proof != "" {
			req.Header.Set("X-Verify-Proof", proof)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := a.n.cli.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}
	status, raw := doOnce("")
	if status == http.StatusForbidden && gjson.GetBytes(raw, "error.code").String() == "verification_required" {
		det := gjson.GetBytes(raw, "error.details")
		vBody, _ := json.Marshal(map[string]string{
			"scope":    det.Get("scope").String(),
			"context":  det.Get("context").String(),
			"method":   "password",
			"password": a.n.adminPass,
		})
		vReq, _ := http.NewRequest(http.MethodPost, a.n.baseURL+"/api/v1/me/verify", bytes.NewReader(vBody))
		vReq.Header.Set("Content-Type", "application/json")
		vReq.Header.Set("Authorization", "Bearer "+a.token)
		vResp, err := a.n.cli.Do(vReq)
		if err != nil {
			t.Fatal(err)
		}
		vRaw, _ := io.ReadAll(vResp.Body)
		_ = vResp.Body.Close()
		if vResp.StatusCode != http.StatusOK {
			t.Fatalf("step-up verify failed: %d %s", vResp.StatusCode, vRaw)
		}
		if fresh := gjson.GetBytes(vRaw, "data.access_token").String(); fresh != "" {
			a.token = fresh
		}
		status, raw = doOnce(gjson.GetBytes(vRaw, "data.proof").String())
	}
	return status, gjson.ParseBytes(raw)
}

func (a *coreAPI) mustOK(method, path string, body any, headers ...string) gjson.Result {
	a.n.t.Helper()
	status, res := a.call(method, path, body, headers...)
	if status < 200 || status >= 300 {
		a.n.t.Fatalf("%s %s -> HTTP %d: %s", method, path, status, res.Raw)
	}
	return res.Get("data")
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
