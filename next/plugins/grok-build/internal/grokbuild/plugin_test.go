package grokbuild

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestValidateCredentials(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}

	// API Key requires api_key.
	res, err := p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeAPIKey,
		CredentialsJson: `{}`,
	})
	if err != nil || len(res.GetErrors()) == 0 {
		t.Fatalf("expected api_key required error, got %+v err=%v", res, err)
	}

	// OAuth strips ephemeral sso_token and trims whitespace.
	res, err = p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeSSO,
		CredentialsJson: `{"access_token":"  tok-1  ","sso_token":"secret-cookie"}`,
	})
	if err != nil || len(res.GetErrors()) > 0 {
		t.Fatalf("unexpected validation error: %+v err=%v", res, err)
	}
	if strings.Contains(res.GetNormalizedCredentialsJson(), "sso_token") {
		t.Fatalf("sso_token must be stripped from persisted credentials: %s", res.GetNormalizedCredentialsJson())
	}
}

func TestBuildUpstreamAllProtocols(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}

	oauthAcc := &pluginv1.Account{
		Id:              10,
		Type:            TypeOAuth,
		CredentialsJson: `{"access_token":"at-123","user_id":"u-99"}`,
	}
	apiAcc := &pluginv1.Account{
		Id:              11,
		Type:            TypeAPIKey,
		CredentialsJson: `{"api_key":"xai-key"}`,
	}

	cases := []struct {
		name     string
		acc      *pluginv1.Account
		proto    string
		params   map[string]string
		wantURL  string
		wantMeth string
		wantCLI  bool
	}{
		{"responses oauth", oauthAcc, ProtocolResponses, nil, DefaultCLIBaseURL + "/responses", http.MethodPost, true},
		{"chat apikey", apiAcc, ProtocolChat, nil, DefaultAPIBaseURL + "/chat/completions", http.MethodPost, false},
		{"images gen", oauthAcc, ProtocolImages, nil, DefaultCLIBaseURL + "/images/generations", http.MethodPost, true},
		{"images edit", apiAcc, ProtocolImagesEdit, nil, DefaultAPIBaseURL + "/images/edits", http.MethodPost, false},
		{"videos gen", oauthAcc, ProtocolVideosGenerations, nil, DefaultCLIBaseURL + "/videos/generations", http.MethodPost, true},
		{"videos status", oauthAcc, ProtocolVideosStatus, map[string]string{"id": "vid_1"}, DefaultCLIBaseURL + "/videos/vid_1", http.MethodGet, true},
		{"audio tts", apiAcc, ProtocolAudioTTS, nil, DefaultAPIBaseURL + "/tts", http.MethodPost, false},
		{"audio stt", oauthAcc, ProtocolAudioSTT, nil, DefaultCLIBaseURL + "/stt", http.MethodPost, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
				Account: tc.acc,
				Meta: &pluginv1.RequestMeta{
					Protocol:   tc.proto,
					PathParams: tc.params,
				},
				Body: []byte(`{"model":"grok-4.6"}`),
			})
			if err != nil {
				t.Fatalf("BuildUpstream failed: %v", err)
			}
			if up.GetMethod() != tc.wantMeth || up.GetUrl() != tc.wantURL {
				t.Fatalf("got %s %s, want %s %s", up.GetMethod(), up.GetUrl(), tc.wantMeth, tc.wantURL)
			}
			hasCLI := up.GetHeaders()["x-grok-client-version"] == OfficialCLIVersion
			if hasCLI != tc.wantCLI {
				t.Fatalf("CLI headers mismatch: got %v want %v headers=%v", hasCLI, tc.wantCLI, up.GetHeaders())
			}
		})
	}
}

func TestBuildRefreshAndParse(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	req, err := p.BuildRefreshRequest(context.Background(), &pluginv1.BuildRefreshRequestRequest{
		Account: &pluginv1.Account{
			Id:              1,
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"old","refresh_token":"rt-1"}`,
		},
	})
	if err != nil {
		t.Fatalf("BuildRefreshRequest: %v", err)
	}
	if req.GetUrl() != DefaultAuthBase+"/oauth2/token" {
		t.Fatalf("unexpected refresh URL: %s", req.GetUrl())
	}

	res, err := p.ParseRefreshResponse(context.Background(), &pluginv1.ParseRefreshResponseRequest{
		Status: 200,
		Body:   []byte(`{"access_token":"new-at","refresh_token":"new-rt","expires_in":3600}`),
	})
	if err != nil {
		t.Fatalf("ParseRefreshResponse: %v", err)
	}
	var patch map[string]any
	if err := json.Unmarshal([]byte(res.GetCredentialsPatchJson()), &patch); err != nil {
		t.Fatal(err)
	}
	if patch["access_token"] != "new-at" || patch["refresh_token"] != "new-rt" {
		t.Fatalf("unexpected refresh patch: %+v", patch)
	}
}

func TestMergeBillingJSON(t *testing.T) {
	w := []byte(`{"config":{"creditUsagePercent":18.5,"prepaidBalance":10,"currentPeriod":{"type":"weekly"}}}`)
	m := []byte(`{"config":{"monthlyLimit":150000,"used":4500}}`)
	out := mergeBillingJSON(200, w, 200, m)
	if out["plan"] != "SuperGrok Heavy" {
		t.Fatalf("expected SuperGrok Heavy, got %v", out["plan"])
	}
	if out["usage_percent"] != 18.5 {
		t.Fatalf("expected 18.5, got %v", out["usage_percent"])
	}
}

func TestDeriveConvIDAndRefreshErrorClassification(t *testing.T) {
	id1 := deriveConvID(10, 20, []byte(`{"prompt_cache_key":"sess-abc"}`))
	id2 := deriveConvID(10, 20, []byte(`{"prompt_cache_key":"sess-abc"}`))
	id3 := deriveConvID(11, 20, []byte(`{"prompt_cache_key":"sess-abc"}`))
	if id1 != id2 || len(id1) != 36 {
		t.Fatalf("expected deterministic UUID, got %q vs %q", id1, id2)
	}
	if id1 == id3 {
		t.Fatalf("different accounts must derive distinct conv IDs")
	}

	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	rejected, err := p.ParseRefreshResponse(context.Background(), &pluginv1.ParseRefreshResponseRequest{
		Status: 400,
		Body:   []byte(`{"error":"invalid_grant"}`),
	})
	if err != nil || rejected.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED {
		t.Fatalf("expected AUTH_REJECTED for invalid_grant, got %+v err=%v", rejected, err)
	}
	transient, err := p.ParseRefreshResponse(context.Background(), &pluginv1.ParseRefreshResponseRequest{
		Status: 503,
		Body:   []byte(`{"error":"temporarily_unavailable"}`),
	})
	if err != nil || transient.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT {
		t.Fatalf("expected TRANSIENT for 503, got %+v err=%v", transient, err)
	}
}
