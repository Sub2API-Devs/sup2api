// Package bridgetest is a Go stand-in for `sub2api-codex-cli serve`, used only by tests. subhub/bridge/bridgetest speaks
// the bridge protocol; this package adds what only the Codex helper does: wire_tap NDJSON lines, the observation context,
// the per-account WebSocket cap and the images SSE conversion.
//
// Like the Rust bridge it keeps no cookies: Set-Cookie values are reported through wire_tap, and the hub engine
// sends them back in the Cookie header of the account. Differences from the Rust bridge: no TLS fingerprints, no
// SSRF policy, no request compression, no encrypted_rectify, and no per-stream turn_started/turn_done lines.
package bridgetest

import (
	"bytes"
	"net/http"

	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

const (
	obsCtxHeader      = "x-sub2api-codex-obs-ctx"
	imageStreamHeader = "x-sub2api-codex-image-stream"
	wsMaxConnsHeader  = "x-sub2api-codex-ws-max-conns"
	obsCtxMetadataKey = "__sub2api_obs_ctx"
)

// Options returns the behavior of sub2api-codex-cli on top of the shared protocol.
func Options() subhubtest.Options {
	return subhubtest.Options{
		WSMaxConnsHeader: wsMaxConnsHeader,
		HTTPAnswer:       serveImageStream,
		ClientFrame:      stripObsContext,
		StdoutEvent:      wireTapLine,
	}
}

// NewServer starts an in-process bridge that stops with the test.
func NewServer(t subhubtest.TB) *subhubtest.Server {
	t.Helper()
	return subhubtest.NewServer(t, Options())
}

// NewClient returns a client of a new server with wire_tap attached. Both stop with the test.
func NewClient(t subhubtest.TB) *bridge.Client {
	t.Helper()
	return subhubtest.NewClient(t, Options())
}

// stripObsContext removes the internal observation context from a client frame.
func stripObsContext(frame []byte) ([]byte, error) {
	if !bytes.Contains(frame, []byte(obsCtxMetadataKey)) {
		return frame, nil
	}
	return sjson.DeleteBytes(frame, "client_metadata."+obsCtxMetadataKey)
}

func serveImageStream(w http.ResponseWriter, call subhubtest.Call, resp *http.Response) bool {
	event := call.Header(imageStreamHeader)
	if event == "" || resp.StatusCode/100 != 2 {
		return false
	}
	decoded, err := subhubtest.DecodeBody(resp.Body, resp.Header.Get("Content-Encoding"))
	if err != nil {
		subhubtest.WriteError(w, http.StatusBadGateway, "read upstream image response: "+err.Error())
		return true
	}
	sse, err := formatImagesSSE(decoded, event)
	if err != nil {
		subhubtest.WriteError(w, http.StatusBadGateway, err.Error())
		return true
	}
	header := resp.Header.Clone()
	header.Del("Content-Length")
	header.Del("Content-Encoding")
	header.Set("Content-Type", "text/event-stream")
	subhubtest.SetResponseMeta(w, resp.StatusCode, resp.Proto, header)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(sse)
	return true
}
