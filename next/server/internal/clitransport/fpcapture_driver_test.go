package clitransport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// TestFingerprintCandidateDriver sends the relays the codex plugin dumped
// (TestDumpFingerprintCandidate) through this package's transport bridge to
// a running sub2api-codex-cli, as the core does: the candidate side of a
// golden-sample comparison (next/tools/fpcapture/golden/candidate.sh). The
// connections go in their order: a WebSocket sends each message and reads
// to its end; one without messages is a handshake the upstream refused
// (the official client then falls back to HTTP); an https URL is one POST.
// It is skipped unless FPCAPTURE_DRIVER_RELAY (a dumped JSON file),
// FPCAPTURE_DRIVER_HELPER (the helper's loopback address) and
// FPCAPTURE_DRIVER_TOKEN are set; FPCAPTURE_DRIVER_PROXY is the account's
// proxy URL, if any.
func TestFingerprintCandidateDriver(t *testing.T) {
	file, addr, token := os.Getenv("FPCAPTURE_DRIVER_RELAY"), os.Getenv("FPCAPTURE_DRIVER_HELPER"), os.Getenv("FPCAPTURE_DRIVER_TOKEN")
	if file == "" || addr == "" || token == "" {
		t.Skip("FPCAPTURE_DRIVER_* not set")
	}
	raw, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		t.Fatal(err)
	}
	var relay struct {
		Connections []struct {
			Method   string            `json:"method"`
			URL      string            `json:"url"`
			Headers  map[string]string `json:"headers"`
			Messages []string          `json:"messages"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(raw, &relay); err != nil {
		t.Fatal(err)
	}
	// chatgpt.com resolves to the capture's loopback listener: private
	// upstreams allowed (only the helper's address check, nothing on the wire).
	router := NewRouter(true)
	t.Cleanup(func() { _ = router.Close() })
	// The codex plugin's declaration (plugin.go, clibridge.Config).
	if _, err := router.Register("codex", &pluginv1.UpstreamTransport{Network: "tcp", Address: addr, Token: token, Websocket: true,
		Zstd: &pluginv1.ZstdCompressionRule{PathSuffixes: []string{"/backend-api/codex/responses"}, JsonOnly: true, MinBytes: 1}}); err != nil {
		t.Fatal(err)
	}
	egress := core.Egress{Client: &http.Client{}, AccountID: 7}
	if p := os.Getenv("FPCAPTURE_DRIVER_PROXY"); p != "" {
		u, err := url.Parse(p)
		if err != nil {
			t.Fatal(err)
		}
		port, _ := strconv.Atoi(u.Port())
		egress.Proxied = true
		egress.Proxy = &core.ProxyRef{AllowPrivate: true, ProxySpec: core.ProxySpec{Protocol: u.Scheme, Host: u.Hostname(), Port: port}}
	}
	eg := router.WrapEgress("codex", egress)
	for i, c := range relay.Connections {
		header := http.Header{}
		for k, v := range c.Headers {
			if v != "" { // an empty value removes the header (core layerHeaders)
				header.Set(k, v)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		if strings.HasPrefix(c.URL, "wss://") {
			driveWebSocket(ctx, t, i, eg.Client, c.URL, header, c.Messages)
		} else {
			var body string
			if len(c.Messages) > 0 {
				body = c.Messages[0]
			}
			driveHTTP(ctx, t, i, eg.Client, c.Method, c.URL, header, body)
		}
		cancel()
	}
}

func driveWebSocket(ctx context.Context, t *testing.T, i int, client *http.Client, u string, header http.Header, messages []string) {
	t.Helper()
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		if len(messages) == 0 { // a refused handshake, as in the golden sample
			t.Logf("connection %d: refused as expected: %v", i, err)
			return
		}
		t.Fatalf("connection %d: dial: %v (%v)", i, err, resp)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(-1)
	lastID := ""
	for j, m := range messages {
		// A continuation names the response this connection returned (a
		// downstream client chains to the id it got, not the golden run's).
		if prev := gjson.Get(m, "previous_response_id").Str; prev != "" && lastID != "" {
			m = strings.Replace(m, `"previous_response_id":"`+prev+`"`, `"previous_response_id":"`+lastID+`"`, 1)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
			t.Fatalf("connection %d message %d: %v", i, j, err)
		}
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Logf("connection %d message %d: %v", i, j, err)
				return
			}
			typ := gjson.GetBytes(data, "type").String()
			if id := gjson.GetBytes(data, "response.id").Str; id != "" {
				lastID = id
			}
			if typ == "response.completed" || typ == "response.failed" || typ == "error" {
				break
			}
		}
	}
}

func driveHTTP(ctx context.Context, t *testing.T, i int, client *http.Client, method, u string, header http.Header, body string) {
	t.Helper()
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = http.MethodPost
	}
	var bodyReader io.Reader
	if m != http.MethodGet && m != http.MethodHead {
		bodyReader = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequestWithContext(ctx, m, u, bodyReader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = header
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("connection %d: %v", i, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("connection %d: status %d: %.300s", i, resp.StatusCode, data)
	}
}
