package main

import (
	"encoding/json"
	"runtime"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/sdk/pluginsdk/pluginsdktest/conformance"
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
	if err := check.Validate(&m, files, check.ValidateOptions{HostVersion: "0.3.38"}); err != nil {
		t.Fatal(err)
	}
}

func TestConformance(t *testing.T) {
	account := &pluginv1.Account{Id: 1, Type: "hub_key", CredentialsJson: `{"account_key":"hk-1"}`, SettingsJson: `{}`}
	meta := func(protocol, endpoint string, stream bool) *pluginv1.RequestMeta {
		return &pluginv1.RequestMeta{Protocol: protocol, Model: "hub-1", Stream: stream, Endpoint: endpoint}
	}
	conformance.Run(t, conformance.Plugin{
		Platform:    New(),
		Manifest:    manifestJSON,
		Config:      map[string]any{"hub_base_url": "https://hub.e2e.invalid", "hub_api_key": "hub-key"},
		Protocols:   []string{"openai.responses", "openai.images"},
		Credentials: []string{"authorization"},
	},
		conformance.Case{Account: account, Meta: meta("openai.responses", "/v1/responses", false), Body: []byte(`{"model":"hub-1","input":"hi"}`)},
		conformance.Case{Account: account, Meta: meta("openai.responses", "/v1/responses", true), Body: []byte(`{"model":"hub-1","input":"hi","stream":true}`)},
		conformance.Case{Account: account, Meta: meta("openai.images", "/v1/images/generations", false), Body: []byte(`{"model":"hub-1","prompt":"a dot"}`)},
		conformance.Case{Account: account, Meta: meta("openai.images", "/v1/images/generations", true), Body: []byte(`{"model":"hub-1","prompt":"a dot","stream":true}`)},
		conformance.Case{Account: account, Meta: meta("openai.responses_ws", "/v1/responses", true), WebSocket: true,
			Body: []byte(`{"type":"response.create","model":"hub-1","input":"hi"}`)},
	)
}
