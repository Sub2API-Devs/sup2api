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
		CredentialsJson: `{"access_token":"grok-oauth-at","user_id":"u-101","agent_id":"11111111-1111-4111-8111-111111111111"}`,
		SettingsJson:    `{"client_version":"1.0.45","client_identifier":"grok-shell"}`,
	}
	deviceAcc := &pluginv1.Account{
		Id:              102,
		Type:            TypeDevice,
		CredentialsJson: `{"access_token":"grok-device-at","user_id":"u-102","agent_id":"22222222-2222-4222-8222-222222222222"}`,
		SettingsJson:    `{"base_url":"https://api.x.ai/v1"}`,
	}
	ssoAcc := &pluginv1.Account{
		Id:              103,
		Type:            TypeSSO,
		CredentialsJson: `{"access_token":"grok-sso-at","user_id":"u-103","agent_id":"33333333-3333-4333-8333-333333333333"}`,
	}

	cases := []conformance.Case{
		{
			Name:    "oauth responses stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6", Stream: true},
			Body:    []byte(`{"model":"grok-4.6","input":"hi","stream":true}`),
		},
		{
			Name:    "device responses non-stream",
			Account: deviceAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6", Stream: false},
			Body:    []byte(`{"model":"grok-4.6","input":"hi","stream":false}`),
		},
		{
			Name:    "oauth chat stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolChat, Model: "grok-4.6", Stream: true},
			Body:    []byte(`{"model":"grok-4.6","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		},
		{
			Name:    "device chat non-stream",
			Account: deviceAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolChat, Model: "grok-4.6", Stream: false},
			Body:    []byte(`{"model":"grok-4.6","messages":[{"role":"user","content":"hi"}]}`),
		},
		{
			Name:    "oauth images non-stream",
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
		{
			Name:    "device images edit non-stream",
			Account: deviceAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: "images_edits", Model: "grok-imagine-image"},
			Body:    []byte(`{"model":"grok-imagine-image","prompt":"edit cat"}`),
		},
		{
			Name:    "oauth images edit stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: "images_edits", Model: "grok-imagine-image", Stream: true},
			Body:    []byte(`{"model":"grok-imagine-image","prompt":"edit cat","stream":true}`),
		},
		{
			Name:    "oauth videos generations",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosGenerations, Model: "grok-imagine-video"},
			Body:    []byte(`{"model":"grok-imagine-video","prompt":"ocean waves"}`),
		},
		{
			Name:    "sso videos edits",
			Account: ssoAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosEdits, Model: "grok-imagine-video"},
			Body:    []byte(`{"model":"grok-imagine-video","prompt":"add sunset"}`),
		},
		{
			Name:    "device videos extensions",
			Account: deviceAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosExtensions, Model: "grok-imagine-video"},
			Body:    []byte(`{"model":"grok-imagine-video","prompt":"continue panning"}`),
		},
		{
			Name:    "oauth videos status non-stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosStatus, Model: "grok-imagine-video", PathParams: map[string]string{"id": "vid_123"}},
			Body:    []byte(`{}`),
		},
		{
			Name:    "oauth videos status stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolVideosStatus, Model: "grok-imagine-video", Stream: true, PathParams: map[string]string{"id": "vid_123"}},
			Body:    []byte(`{}`),
		},
		{
			Name:    "sso audio tts non-stream",
			Account: ssoAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolAudioTTS, Model: "grok-voice"},
			Body:    []byte(`{"model":"grok-voice","input":"hello","voice":"ara"}`),
		},
		{
			Name:    "sso audio tts stream",
			Account: ssoAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolAudioTTS, Model: "grok-voice", Stream: true},
			Body:    []byte(`{"model":"grok-voice","input":"hello","voice":"ara","stream":true}`),
		},
		{
			Name:    "oauth audio stt non-stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolAudioSTT, Model: "grok-voice"},
			Body:    []byte(`{"model":"grok-voice","audio":"base64data"}`),
		},
		{
			Name:    "oauth audio stt stream",
			Account: oauthAcc,
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolAudioSTT, Model: "grok-voice", Stream: true},
			Body:    []byte(`{"model":"grok-voice","audio":"base64data","stream":true}`),
		},
	}

	conformance.Run(t, conformance.Plugin{
		Platform: plg,
		Manifest: manifestBytes,
		Protocols: []string{
			ProtocolResponses,
			ProtocolChat,
			ProtocolImages,
			ProtocolVideosGenerations,
			ProtocolVideosEdits,
			ProtocolVideosExtensions,
			ProtocolVideosStatus,
			ProtocolAudioTTS,
			ProtocolAudioSTT,
		},
		Credentials: []string{"authorization"},
		Authoritative: map[string]string{
			"accept":                      "protocol response media type",
			"content-type":                "protocol request media type",
			"user-agent":                  "grok-build 1.0.45 identity",
			"x-authenticateresponse":      "cli-chat-proxy auth response gate",
			"x-xai-token-auth":            "cli-chat-proxy auth",
			"x-grok-client-version":       "grok-build version gate",
			"x-grok-client-identifier":    "grok-build client identifier",
			"x-grok-client-mode":          "grok-build interactive client mode",
			"x-grok-user-id":              "grok account user id",
			"x-grok-conv-id":              "deterministic conversation affinity id for prompt cache",
			"x-grok-session-id":           "deterministic session correlation uuid",
			"x-grok-agent-id":             "deterministic agent correlation uuid",
			"x-grok-req-id":               "per-request correlation uuid",
			"x-grok-model-override":       "cli-chat-proxy model override header",
			"x-sub2api-grok-pool-size":    "internal Rust CLI session/conversation pool size setting (stripped before upstream)",
			"x-sub2api-grok-pool-ttl-min": "internal Rust CLI session/conversation idle TTL in minutes (stripped before upstream)",
		},
		Exceptions: []conformance.Exception{
			{
				Check:  "03_body",
				Case:   "oauth videos status non-stream",
				Reason: "GET /grok/v1/videos/:id carries no HTTP request body",
			},
			{
				Check:  "03_body",
				Case:   "oauth videos status stream",
				Reason: "GET /grok/v1/videos/:id carries no HTTP request body",
			},
		},
		FixClock: func(now time.Time) { plg.fixedNowUnixNano.Store(now.UnixNano()) },
	}, cases...)
}
