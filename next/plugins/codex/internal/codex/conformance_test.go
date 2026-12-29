package codex

import (
	"context"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest/conformance"
)

func conformanceCases() []conformance.Case {
	var cases []conformance.Case
	for _, tc := range executeCases() {
		in := tc.in
		cases = append(cases, conformance.Case{Name: tc.name, Account: in.GetAccount(), Meta: in.GetMeta(), Body: in.GetBody()})
		meta := &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: in.GetMeta().GetModel(), ApiKeyId: in.GetMeta().GetApiKeyId()}
		cases = append(cases, conformance.Case{Name: tc.name + " non-stream", Account: in.GetAccount(), Meta: meta, Body: in.GetBody()})
		wsMeta := &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: in.GetMeta().GetModel(), ApiKeyId: in.GetMeta().GetApiKeyId()}
		cases = append(cases, conformance.Case{Name: tc.name + " ws", Account: in.GetAccount(), Meta: wsMeta, Body: wsTurn(in.GetBody()), WebSocket: true})
	}
	for _, typ := range accountTypes {
		for _, ep := range []struct{ id, body, streamBody string }{
			{
				"images_generations",
				`{"model":"gpt-image-2","prompt":"a small white dot","size":"1024x1024","quality":"low"}`,
				`{"model":"gpt-image-2","prompt":"a small white dot","size":"1024x1024","quality":"low","stream":true}`,
			},
			{
				"images_edits",
				`{"model":"gpt-image-2","prompt":"add a hat","images":[{"image_url":"data:image/png;base64,Zm9v"}]}`,
				`{"model":"gpt-image-2","prompt":"add a hat","images":[{"image_url":"data:image/png;base64,Zm9v"}],"stream":true}`,
			},
		} {
			cases = append(cases,
				conformance.Case{
					Name:    typ + "/" + ep.id + " non-stream",
					Account: account(typ, deviceCreds),
					Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: ep.id, Model: "gpt-image-2", ApiKeyId: 7},
					Body:    []byte(ep.body),
				},
				conformance.Case{
					Name:    typ + "/" + ep.id + " stream",
					Account: account(typ, deviceCreds),
					Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: ep.id, Model: "gpt-image-2", Stream: true, ApiKeyId: 7},
					Body:    []byte(ep.streamBody),
				},
			)
		}
	}
	return cases
}

// TestConformance runs the full SDK platform conformance suite across both
// account types over HTTP & WebSocket /v1/responses and /v1/images/{generations,edits}.
func TestConformance(t *testing.T) {
	cases := conformanceCases()
	exceptions := make([]conformance.Exception, 0, len(cases))
	for _, c := range cases {
		exceptions = append(exceptions, conformance.Exception{
			Check:  "07_failover",
			Case:   c.Name,
			Reason: "forwards meta.request_id to internal codex-hub in x-codex-hub-request-id (07_failover compares distinct request IDs); no-cache failover construction is verified by TestFailoverBuildsFromScratch",
		})
	}
	plg := mustPlugin(defaultHubURL)
	conformance.Run(t, conformance.Plugin{
		Platform:    plg,
		Manifest:    testManifest,
		Config:      map[string]any{"hub_base_url": defaultHubURL, "hub_api_key": defaultHubAdminKey},
		Protocols:   []string{ProtocolResponses, ProtocolImages},
		Credentials: []string{"authorization", HeaderHubGatewaySig, HeaderHubGatewaySigV2},
		Authoritative: map[string]string{
			HeaderHubAPIKeyID: "covered by the gateway signature v2: another value would not verify",
			HeaderHubUserID:   "covered by the gateway signature v2: another value would not verify",
			HeaderHubIsProbe:  "covered by both gateway signatures; empty on client requests, so that none can pass for a probe",
		},
		Exceptions: exceptions,
		FixClock:   func(now time.Time) { plg.fixedNowUnixNano.Store(now.UnixNano()) },
	}, cases...)
}

// TestFailoverBuildsFromScratch verifies that attempt > 0 on a failover account
// builds the exact same UpstreamRequest as a fresh attempt 0 on that account
// under the same RequestId, never reusing cached state from attempt 0.
func TestFailoverBuildsFromScratch(t *testing.T) {
	ctx := context.Background()
	plg := mustPlugin(defaultHubURL)
	for _, c := range conformanceCases() {
		t.Run(c.Name, func(t *testing.T) {
			failoverAcc := &pluginv1.Account{
				Id:              c.Account.GetId() + 100,
				Type:            c.Account.GetType(),
				CredentialsJson: `{"account_api_key":"cxh_ak_failover_other"}`,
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
					InboundHeaders: clientHeaders,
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
