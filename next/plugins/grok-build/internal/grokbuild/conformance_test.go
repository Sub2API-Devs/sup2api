package grokbuild

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest/conformance"
)

func TestConformance(t *testing.T) {
	manifestBytes, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	plg, err := New(manifestBytes)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	oauthAcc := &pluginv1.Account{
		Id:              101,
		Type:            TypeOAuth,
		CredentialsJson: `{"access_token":"grok-oauth-at","user_id":"u-101"}`,
	}
	apiAcc := &pluginv1.Account{
		Id:              102,
		Type:            TypeAPIKey,
		CredentialsJson: `{"api_key":"xai-test-key"}`,
	}

	cases := []conformance.Case{
		{
			Name:    "oauth responses",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6", Stream: true},
			Body:    []byte(`{"model":"grok-4.6","input":"hi","stream":true}`),
		},
		{
			Name:    "oauth chat stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolChat, Model: "grok-4.6", Stream: true},
			Body:    []byte(`{"model":"grok-4.6","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		},
		{
			Name:    "oauth chat non-stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolChat, Model: "grok-4.6", Stream: false},
			Body:    []byte(`{"model":"grok-4.6","messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			Name:    "apikey responses",
			Account: apiAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6", Stream: false},
			Body:    []byte(`{"model":"grok-4.6","input":"hi","stream":false}`),
		},
		{
			Name:    "oauth images",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, Model: "grok-imagine-image"},
			Body:    []byte(`{"model":"grok-imagine-image","prompt":"a cat"}`),
		},
		{
			Name:    "oauth images stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, Model: "grok-imagine-image", Stream: true},
			Body:    []byte(`{"model":"grok-imagine-image","prompt":"a cat","stream":true}`),
		},
	}

	conformance.Run(t, conformance.Plugin{
		Platform:    plg,
		Manifest:    manifestBytes,
		Protocols:   []string{ProtocolResponses, ProtocolChat, ProtocolImages},
		Credentials: []string{"authorization"},
		Authoritative: map[string]string{
			"authorization":            "account credential",
			"accept":                   "protocol response media type",
			"content-type":             "protocol request media type",
			"user-agent":               "grok-build 1.0.45 identity",
			"x-authenticateresponse":   "cli-chat-proxy auth response gate",
			"x-xai-token-auth":         "cli-chat-proxy auth",
			"x-grok-client-version":    "grok-build version gate",
			"x-grok-client-identifier": "grok-build client identifier",
			"x-grok-client-mode":       "grok-build interactive client mode",
			"x-grok-user-id":           "grok account user id",
			"x-grok-conv-id":           "deterministic conversation affinity id for prompt cache",
			"x-grok-session-id":        "deterministic session correlation uuid",
			"x-grok-agent-id":          "deterministic agent correlation uuid",
			"x-grok-req-id":            "per-request correlation uuid",
			"x-grok-model-override":    "cli-chat-proxy model override header",
		},
		FixClock: func(now time.Time) { plg.now = func() time.Time { return now } },
	}, cases...)
}
