package main

import (
	"encoding/json"
	"runtime"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest/conformance"
)

// The manifest passes the checks the core runs when it installs the
// package, built for this machine.
func TestManifest(t *testing.T) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"manifest.json":      manifestJSON,
		"ui/native/entry.js": []byte("export function register() {}"),
		"runtimes/" + manifest.PlatformKey(runtime.GOOS, runtime.GOARCH) + "/plugin": []byte("binary"),
	}
	if err := check.Validate(&m, files, check.ValidateOptions{HostVersion: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
}

// The plugin passes the conformance suite, the rules of a plugin that
// answers (13 to 20) included.
func TestConformance(t *testing.T) {
	account := &pluginv1.Account{Id: 1, Type: "lines",
		CredentialsJson: `{"api_key":"sk-lines-key"}`, SettingsJson: `{"base_url":"https://lines.e2e.invalid"}`}
	answer := &conformance.Answer{
		OK: pluginsdktest.Upstream{Status: 200, Headers: map[string]string{"content-type": "application/x-ndjson"},
			Chunks: [][]byte{[]byte(`{"text":"Hel"}` + "\n" + `{"text":"lo, world."}` + "\n" + `{"done":true,"in":12,"out":7}` + "\n")}},
		Error:      pluginsdktest.Upstream{Status: 429, Chunks: [][]byte{[]byte(`{"message":"slow down"}`)}},
		ErrorFirst: &pluginsdktest.Upstream{Status: 200, Chunks: [][]byte{[]byte(`{"error":"overloaded"}` + "\n")}},
	}
	meta := func(stream bool) *pluginv1.RequestMeta {
		return &pluginv1.RequestMeta{Protocol: "openai.chat", Model: "lines-1", Stream: stream, Endpoint: "/v1/chat/completions"}
	}
	conformance.Run(t, conformance.Plugin{
		Platform:    Plugin{},
		Manifest:    manifestJSON,
		Protocols:   []string{"openai.chat"},
		Credentials: []string{"authorization"},
	},
		conformance.Case{Account: account, Meta: meta(false), Body: []byte(`{"model":"lines-1","messages":[{"role":"user","content":"hi"}]}`), Answer: answer},
		conformance.Case{Account: account, Meta: meta(true), Body: []byte(`{"model":"lines-1","messages":[{"role":"user","content":"hi"}],"stream":true}`), Answer: answer},
	)
}
