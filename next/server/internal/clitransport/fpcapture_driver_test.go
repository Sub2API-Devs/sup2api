package clitransport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
// golden-sample comparison (next/tools/fpcapture/golden/candidate.sh). It
// is skipped unless FPCAPTURE_DRIVER_RELAY (a dumped JSON file),
// FPCAPTURE_DRIVER_HELPER (the helper's loopback address) and
// FPCAPTURE_DRIVER_TOKEN are set.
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
		URL      string            `json:"url"`
		Headers  map[string]string `json:"headers"`
		Messages []string          `json:"messages"`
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
	eg := router.WrapEgress("codex", core.Egress{Client: &http.Client{}, AccountID: 7})
	header := http.Header{}
	for k, v := range relay.Headers {
		if v != "" { // an empty value removes the header (core layerHeaders)
			header.Set(k, v)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if strings.HasPrefix(relay.URL, "wss://") {
		conn, resp, err := websocket.Dial(ctx, relay.URL, &websocket.DialOptions{HTTPClient: eg.Client, HTTPHeader: header})
		if err != nil {
			t.Fatalf("dial: %v (%v)", err, resp)
		}
		defer conn.CloseNow()
		conn.SetReadLimit(-1)
		for i, m := range relay.Messages {
			if err := conn.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
				t.Fatalf("message %d: %v", i, err)
			}
			for {
				_, data, err := conn.Read(ctx)
				if err != nil {
					t.Fatalf("message %d: %v", i, err)
				}
				typ := gjson.GetBytes(data, "type").String()
				if typ == "response.completed" || typ == "response.failed" || typ == "error" {
					break
				}
			}
		}
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, relay.URL, bytes.NewReader([]byte(relay.Messages[0])))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = header
	resp, err := eg.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %.300s", resp.StatusCode, body)
	}
}
