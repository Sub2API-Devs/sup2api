package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestCodexResponsesDecompressesZstdBody(t *testing.T) {
	srv := httptest.NewServer(newServer().handler())
	defer srv.Close()

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"model":"gpt-6-sol","store":false,"stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello zstd"}]}]}`)
	compressed := enc.EncodeAll(raw, nil)
	_ = enc.Close()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/backend-api/codex/responses", bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer at-zstd-test")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "zstd")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "response.completed") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}

	logResp, err := http.Get(srv.URL + "/__requests")
	if err != nil {
		t.Fatal(err)
	}
	defer logResp.Body.Close()
	logBody, _ := io.ReadAll(logResp.Body)
	if !strings.Contains(string(logBody), "hello zstd") || !strings.Contains(string(logBody), `"content-encoding":"zstd"`) {
		t.Fatalf("recorded log missing decompressed body or content-encoding: %s", logBody)
	}
}
