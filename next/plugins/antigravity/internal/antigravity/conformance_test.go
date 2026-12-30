package antigravity

import (
	"context"
	"os"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest/conformance"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	defaultHubURL      = "https://hub.antigravity.test"
	defaultHubAdminKey = "agh_adm_test_secret_key"
	sampleCredsJSON    = `{"account_api_key":"agh_ak_primary_test_key","remote_account_id":101}`
)

var testManifest = func() []byte {
	b, err := os.ReadFile("../../manifest.json")
	if err != nil {
		panic(err)
	}
	return b
}()

func mustTestPlugin(hubBase string) *Plugin {
	p, err := New(testManifest)
	if err != nil {
		panic(err)
	}
	p.settings.Store(&hubcfg.Settings{
		HubBaseURL: hubBase,
		HubAPIKey:  defaultHubAdminKey,
	})
	return p
}

func conformanceCases() []conformance.Case {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
	acc := &pluginv1.Account{
		Id:              1,
		Type:            TypeOAuth,
		CredentialsJson: sampleCredsJSON,
		SettingsJson:    `{}`,
	}
	var out []conformance.Case
	for _, ep := range []struct {
		name, protocol, endpoint, upstream, model string
		stream                                    bool
	}{
		{"v1beta generate_content", ProtocolGenerate, "/v1beta/models/:model:generateContent", "generate_content", "gemini-4-carbon", false},
		{"v1beta stream_generate_content", ProtocolGenerate, "/v1beta/models/:model:streamGenerateContent", "stream_generate_content", "gemini-4-carbon-high", true},
		{"v1beta count_tokens", ProtocolCountTokens, "/v1beta/models/:model:countTokens", "count_tokens", "gemini-2.5-flash", false},
		{"v1 generate_content_v1", ProtocolGenerate, "/v1/models/:model:generateContent", "generate_content_v1", "gemini-2.5-pro", false},
		{"v1 stream_generate_content_v1", ProtocolGenerate, "/v1/models/:model:streamGenerateContent", "stream_generate_content_v1", "gemini-3.8-flash", true},
		{"v1 count_tokens_v1", ProtocolCountTokens, "/v1/models/:model:countTokens", "count_tokens_v1", "gemini-2.5-flash-lite", false},
	} {
		out = append(out, conformance.Case{
			Name:    ep.name,
			Account: acc,
			Meta: &pluginv1.RequestMeta{
				Protocol:         ep.protocol,
				ClientProtocol:   ep.protocol,
				Endpoint:         ep.endpoint,
				UpstreamEndpoint: ep.upstream,
				Model:            ep.model,
				Stream:           ep.stream,
				ApiKeyId:         7,
				UserId:           42,
				RequestId:        "req-conformance-1",
			},
			Body: body,
		})
	}
	return out
}

func TestConformance(t *testing.T) {
	cases := conformanceCases()
	exceptions := make([]conformance.Exception, 0, len(cases))
	for _, c := range cases {
		exceptions = append(exceptions, conformance.Exception{
			Check:  "07_failover",
			Case:   c.Name,
			Reason: "forwards meta.request_id to internal antigravity-hub in x-antigravity-hub-request-id (07_failover compares distinct request IDs); no-cache failover construction is verified by TestFailoverBuildsFromScratch",
		})
	}
	plg := mustTestPlugin(defaultHubURL)
	conformance.Run(t, conformance.Plugin{
		Platform:    plg,
		Manifest:    testManifest,
		Config:      map[string]any{"hub_base_url": defaultHubURL, "hub_api_key": defaultHubAdminKey},
		Protocols:   []string{ProtocolGenerate, ProtocolCountTokens},
		Credentials: []string{"authorization", HeaderHubGatewaySig},
		Authoritative: map[string]string{
			HeaderHubAPIKeyID: "covered by the gateway signature v2: another value would not verify",
			HeaderHubUserID:   "covered by the gateway signature v2: another value would not verify",
			HeaderHubIsProbe:  "covered by the gateway signature v2; empty on client requests so none can pass for a probe",
		},
		Exceptions: exceptions,
		FixClock:   func(now time.Time) { plg.fixedNowUnixNano.Store(now.UnixNano()) },
	}, cases...)
}

func TestFailoverBuildsFromScratch(t *testing.T) {
	ctx := context.Background()
	plg := mustTestPlugin(defaultHubURL)
	inbound := map[string]string{
		"user-agent":        "google-genai-sdk/1.0",
		"x-goog-api-client": "gl-python/3.12",
	}
	for _, c := range conformanceCases() {
		t.Run(c.Name, func(t *testing.T) {
			failoverAcc := &pluginv1.Account{
				Id:              c.Account.GetId() + 100,
				Type:            c.Account.GetType(),
				CredentialsJson: `{"account_api_key":"agh_ak_failover_other"}`,
			}
			build := func(acc *pluginv1.Account, attempt int32) *pluginv1.UpstreamRequest {
				t.Helper()
				meta := proto.Clone(c.Meta).(*pluginv1.RequestMeta)
				meta.RequestId = "req-failover-same-id"
				meta.AccountId = acc.GetId()
				up, err := plg.BuildUpstream(ctx, &pluginv1.ExecuteRequest{
					Account:        acc,
					Meta:           meta,
					Body:           c.Body,
					InboundHeaders: inbound,
					Attempt:        attempt,
				})
				if err != nil {
					t.Fatalf("BuildUpstream(attempt=%d): %v", attempt, err)
				}
				return up
			}
			fresh := build(failoverAcc, 0)
			first := build(c.Account, 0)
			if proto.Equal(fresh, first) {
				t.Fatal("failover account produced identical request to primary account")
			}
			again := build(failoverAcc, 1)
			if !proto.Equal(fresh, again) {
				t.Fatalf("attempt 1 on failover account differed from fresh build:\ngot:  %v\nwant: %v", again, fresh)
			}
		})
	}
}

func TestBuildUpstreamAndTestRequestURLsAndSignatures(t *testing.T) {
	ctx := context.Background()
	plg := mustTestPlugin("https://hub.antigravity.test/prefix")
	acc := &pluginv1.Account{
		Id:              11,
		Type:            TypeOAuth,
		CredentialsJson: `{"account_api_key":"agh_ak_acct_11"}`,
	}

	checks := []struct {
		name, proto, upstreamEp, model string
		stream                         bool
		wantURL                        string
	}{
		{"v1beta generate", ProtocolGenerate, "generate_content", "models/gemini-4-carbon", false, "https://hub.antigravity.test/prefix/v1beta/models/gemini-4-carbon:generateContent"},
		{"v1beta stream", ProtocolGenerate, "stream_generate_content", "gemini-4-carbon-high", true, "https://hub.antigravity.test/prefix/v1beta/models/gemini-4-carbon-high:streamGenerateContent?alt=sse"},
		{"v1beta count", ProtocolCountTokens, "count_tokens", "gemini-2.5-flash", false, "https://hub.antigravity.test/prefix/v1beta/models/gemini-2.5-flash:countTokens"},
		{"v1 generate", ProtocolGenerate, "generate_content_v1", "gemini-2.5-pro", false, "https://hub.antigravity.test/prefix/v1/models/gemini-2.5-pro:generateContent"},
		{"v1 stream", ProtocolGenerate, "stream_generate_content_v1", "gemini-3.8-flash", true, "https://hub.antigravity.test/prefix/v1/models/gemini-3.8-flash:streamGenerateContent?alt=sse"},
		{"v1 count", ProtocolCountTokens, "count_tokens_v1", "gemini-2.5-flash-lite", false, "https://hub.antigravity.test/prefix/v1/models/gemini-2.5-flash-lite:countTokens"},
		{"empty ep stream=true", ProtocolGenerate, "", "custom/model-1", true, "https://hub.antigravity.test/prefix/v1beta/models/custom%2Fmodel-1:streamGenerateContent?alt=sse"},
		{"empty ep stream=false", ProtocolGenerate, "", "claude-opus-5-5", false, "https://hub.antigravity.test/prefix/v1beta/models/claude-opus-5-5:generateContent"},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			up, err := plg.BuildUpstream(ctx, &pluginv1.ExecuteRequest{
				Account: acc,
				Meta: &pluginv1.RequestMeta{
					Protocol:           tc.proto,
					ClientProtocol:     "openai.chat",
					UpstreamEndpoint:   tc.upstreamEp,
					Model:              tc.model,
					Stream:             tc.stream,
					SessionFingerprint: "fp-xyz",
					RequestId:          "req-123",
					UserId:             9,
					ApiKeyId:           21,
				},
				Body: []byte(`{"contents":[]}`),
				InboundHeaders: map[string]string{
					"authorization":                 "Bearer client-should-be-dropped",
					"x-antigravity-hub-gateway-sig": "forged",
					"user-agent":                    "client-ua/1.0",
				},
			})
			if err != nil {
				t.Fatalf("BuildUpstream: %v", err)
			}
			if up.GetUrl() != tc.wantURL {
				t.Fatalf("url = %q, want %q", up.GetUrl(), tc.wantURL)
			}
			wantSig := subhubclient.ComputeGatewaySigV2("antigravity-hub-gw-v2", defaultHubAdminKey, "agh_ak_acct_11", false, 9, 21)
			if got := up.GetHeaders()[HeaderHubGatewaySig]; got != wantSig {
				t.Fatalf("gateway sig = %q, want %q", got, wantSig)
			}
			if _, hasV2 := up.GetHeaders()["x-antigravity-hub-gateway-sig-v2"]; hasV2 {
				t.Fatal("unexpected -v2 signature header when GatewaySigV1Tag is empty")
			}
			if got := up.GetHeaders()["authorization"]; got != "Bearer agh_ak_acct_11" {
				t.Fatalf("authorization = %q", got)
			}
			if got := up.GetHeaders()[HeaderHubIsProbe]; got != "" {
				t.Fatalf("is-probe on client request = %q, want removed (empty)", got)
			}
			wantModel := normalizeGeminiModel(tc.model)
			if got := up.GetDefaultHeaders()[HeaderHubUpstreamModel]; got != wantModel {
				t.Fatalf("upstream-model header = %q, want %q", got, wantModel)
			}
			if got := up.GetDefaultHeaders()[HeaderHubClientProtocol]; got != "openai.chat" {
				t.Fatalf("client-protocol = %q", got)
			}
			if got := up.GetDefaultHeaders()[HeaderHubSessionFingerprint]; got != "fp-xyz" {
				t.Fatalf("session-fingerprint = %q", got)
			}
			if got := up.GetDefaultHeaders()["user-agent"]; got != "client-ua/1.0" {
				t.Fatalf("user-agent = %q", got)
			}
		})
	}

	testReq, err := plg.BuildTestRequest(ctx, &pluginv1.BuildTestRequestRequest{
		Account:   acc,
		Model:     "gemini-4-carbon",
		Protocols: []string{ProtocolGenerate, ProtocolCountTokens},
		Endpoints: []string{"stream_generate_content_v1", "count_tokens_v1"},
	})
	if err != nil {
		t.Fatalf("BuildTestRequest: %v", err)
	}
	if testReq.GetUrl() != "https://hub.antigravity.test/prefix/v1/models/gemini-4-carbon:streamGenerateContent?alt=sse" {
		t.Fatalf("testReq.Url = %q", testReq.GetUrl())
	}
	wantProbeSig := subhubclient.ComputeGatewaySigV2("antigravity-hub-gw-v2", defaultHubAdminKey, "agh_ak_acct_11", true, 0, 0)
	if testReq.GetHeaders()[HeaderHubIsProbe] != "1" || testReq.GetHeaders()[HeaderHubGatewaySig] != wantProbeSig {
		t.Fatalf("testReq headers = %v", testReq.GetHeaders())
	}
}
