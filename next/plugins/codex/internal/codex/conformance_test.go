package codex

import (
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest/conformance"
)

// TestConformance runs the platform conformance suite on the inputs of
// executeCases (both account types over HTTP & WebSocket /responses) and
// native Codex image generation & edit endpoints (JSON and streamed).
func TestConformance(t *testing.T) {
	var cases []conformance.Case
	var exceptions []conformance.Exception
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
			nonStreamName := typ + "/" + ep.id + " non-stream"
			cases = append(cases, conformance.Case{
				Name:    nonStreamName,
				Account: account(typ, deviceCreds),
				Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: ep.id, Model: "gpt-image-2", ApiKeyId: 7},
				Body:    []byte(ep.body),
			})
			streamName := typ + "/" + ep.id + " stream"
			cases = append(cases, conformance.Case{
				Name:    streamName,
				Account: account(typ, deviceCreds),
				Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: ep.id, Model: "gpt-image-2", Stream: true, ApiKeyId: 7},
				Body:    []byte(ep.streamBody),
			})
			exceptions = append(exceptions, conformance.Exception{
				Check:  "03_body",
				Case:   streamName,
				Reason: "ChatGPT Codex /backend-api/codex/images/{generations,edits} is a non-streaming JSON endpoint (ImageGenerationRequest/ImageEditRequest takes no stream field); sub2api-codex-cli converts its JSON reply into openai.images SSE when x-sub2api-codex-image-stream is set",
			})
		}
	}
	plg := mustPlugin(DefaultEndpoints)
	conformance.Run(t, conformance.Plugin{
		Platform:      plg,
		Manifest:      testManifest,
		Protocols:     []string{ProtocolResponses, ProtocolImages},
		Credentials:   []string{"authorization", "chatgpt-account-id"},
		Authoritative: authoritativeHeaders,
		FixClock:      func(now time.Time) { plg.fixedNowUnixNano.Store(now.UnixNano()) },
		Exceptions:    exceptions,
	}, cases...)
}
