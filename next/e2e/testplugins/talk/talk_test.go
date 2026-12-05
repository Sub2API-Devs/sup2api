package main

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irtest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// The manifest passes the checks the core runs when it installs the
// package, built for this machine.
func TestManifest(t *testing.T) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"manifest.json": manifestJSON,
		"runtimes/" + manifest.PlatformKey(runtime.GOOS, runtime.GOARCH) + "/plugin": []byte("binary"),
	}
	if err := check.Validate(&m, files, check.ValidateOptions{HostVersion: "0.3.0"}); err != nil {
		t.Fatal(err)
	}
}

// Both sides pass the conformance kit of a converter, each with the other
// as its peer.
func TestInbound(t *testing.T) {
	irtest.RunInbound(t, Inbound{}, irtest.InboundCases{
		Protocol: Protocol,
		Requests: irtest.Samples(t, "testdata/requests/*.json"),
		Invalid: []irtest.Sample{
			{Name: "not_json", Body: []byte(`{"model":`)},
			{Name: "no_model", Body: []byte(`{"turns":[{"who":"user","say":"hi"}]}`)},
			{Name: "no_turns", Body: []byte(`{"model":"talk-1"}`)},
			{Name: "unknown_speaker", Body: []byte(`{"model":"talk-1","turns":[{"who":"system","say":"hi"}]}`)},
		},
		Peer:   Outbound{},
		Golden: "testdata/golden",
	})
}

func TestOutbound(t *testing.T) {
	var replies []irtest.Upstream
	for _, s := range irtest.Samples(t, "testdata/replies/*.json") {
		replies = append(replies, irtest.Upstream{Name: s.Name + ".body", Body: s.Body})
	}
	for _, s := range irtest.Samples(t, "testdata/replies/*.sse") {
		replies = append(replies, irtest.Upstream{Name: s.Name + ".stream", Stream: true, Body: s.Body})
	}
	replies = append(replies, irtest.Upstream{Name: "error.body", Status: 429, Body: []byte(`{"error":"slow down"}`)})
	irtest.RunOutbound(t, Outbound{}, irtest.OutboundCases{Protocol: Protocol, Replies: replies, Peer: Inbound{}, Golden: "testdata/golden"})
}

// Served as the plugin serves it, the host gets the same conversion over
// ConverterService: a request parsed, and a reply read event by event and
// batched alike, then written back.
func TestServed(t *testing.T) {
	conv := pluginsdktest.StartConverters(t, converter.Plugin{}, pluginsdktest.Options{
		Manifest: manifestJSON,
		SDK:      []pluginsdk.Option{pluginsdk.WithConverter(Protocol, Inbound{}, Outbound{})},
	})
	ctx := &pluginv1.ConvertContext{Protocol: Protocol, EndpointId: "say", RequestId: "served"}
	parsed, err := conv.ParseRequest(ctx, []byte(`{"model":"talk-1","turns":[{"who":"user","say":"hi"}],"stream":true}`))
	if err != nil || parsed.GetRequest().GetModel() != "talk-1" || !parsed.GetRequest().GetStream() {
		t.Fatalf("parse: %v %v", err, parsed)
	}
	body := "data: {\"say\":\"Hel\"}\n\ndata: {\"say\":\"lo.\"}\n\ndata: {\"end\":\"stop\",\"used\":{\"in\":3,\"out\":2}}\n\n"
	read, err := conv.ReadResponse(ctx, pluginsdktest.UpstreamReply{Status: 200, Stream: true, Chunks: pluginsdktest.Chunked([]byte(body), 7)})
	if err != nil || irtest.Digest(read.Events) != "text: Hello.\nfinish stop" {
		t.Fatalf("read: %v %q", err, irtest.Digest(read.Events))
	}
	written, err := conv.WriteResponse(ctx, pluginsdktest.ClientReply{Stream: true, ClientModel: "talk-1", Batches: [][]*irv1.Event{read.Events}})
	if err != nil || string(written.Body) != body || !strings.HasPrefix(written.Head.GetContentType(), "text/event-stream") {
		t.Fatalf("write: %v %q %v", err, written.Body, written.Head)
	}
}
