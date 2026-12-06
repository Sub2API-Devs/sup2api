package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// endpointsConverter records the endpoints its conversion is given.
type endpointsConverter struct{ client, upstream *string }

func (c endpointsConverter) From() string         { return "openai.chat" }
func (c endpointsConverter) To() string           { return "gemini.generate" }
func (c endpointsConverter) Grade() convert.Grade { return convert.GradeFair }
func (c endpointsConverter) Prepare(body []byte, opt convert.Options) (convert.Converter, []byte, error) {
	*c.client, *c.upstream = opt.ClientEndpoint, opt.UpstreamEndpoint
	return c, body, nil
}
func (c endpointsConverter) Response(b []byte) ([]byte, error)  { return b, nil }
func (c endpointsConverter) NewStream() convert.StreamConverter { return nil }

// A conversion is told the endpoint the request came to and the one it
// goes upstream on (convert.Options, CONTRACTS §156).
func TestConversionGetsTheUpstreamEndpoint(t *testing.T) {
	var client, upstream string
	c := policyCall("{}")
	c.ep = manifest.Endpoint{ID: "chat_completions", Protocol: "openai.chat"}
	rt := &typeRoute{conv: endpointsConverter{&client, &upstream}, upstream: "gemini.generate", endpoint: "stream_generate_content"}
	if !c.prepareRoute(context.Background(), rt, &core.AccountRef{}) {
		t.Fatalf("not prepared: %+v", c.conversion)
	}
	if client != "chat_completions" || upstream != "stream_generate_content" {
		t.Fatalf("client endpoint %q, upstream endpoint %q", client, upstream)
	}
}

// The route of a converted request goes to the endpoint of its stream mode
// (core.UpstreamEndpoint), which the plugin is told: an OpenAI chat client
// on a Gemini type declaring every endpoint (formEnv's plugin takes its
// path from RequestMeta.upstream_endpoint).
func TestConvertedRouteEndpoint(t *testing.T) {
	for stream, want := range map[bool]string{false: ":generateContent", true: ":streamGenerateContent"} {
		u := newFormUpstream(t)
		e := formEnv(t, u, nil)
		e.accounts.open(31, "openai.chat")
		chat := map[string]any{"model": "gemini-2.5-pro", "stream": stream, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
		if r := e.post("/v1/chat/completions", chat, bearer()); r.status != 200 {
			t.Fatalf("stream=%v: %d %s", stream, r.status, r.body)
		}
		if rec := e.record(); rec.Conversion == nil || rec.Conversion.Kind != "" {
			t.Fatalf("stream=%v: conversion %+v", stream, rec.Conversion)
		}
		if p := u.last(); !strings.HasSuffix(p, want) {
			t.Fatalf("stream=%v: upstream path %s, want %s", stream, p, want)
		}
	}
}

// Native routing is per endpoint (core.ServesEndpoint): a type declaring
// only image generations serves them, never an image edit, though both are
// openai.images.
func TestImageEditsNeedTheirEndpoint(t *testing.T) {
	u := newAPIUpstream(t)
	e := newEnv(t, func(e *env) {
		e.addAccountType("gens", "apikey", apiPlatform(u), manifest.AccountPlatform{Platform: manifest.PlatformOpenAI,
			Answer: manifest.AnswerPassthrough, Endpoints: []string{"images_generations"}})
		e.accounts.addTyped(testGroup, 41, 99, "gens-41", "gens", "apikey")
		e.accounts.groups[testGroup] = []int64{41}
		e.pricer.rules["gpt-image-1.5"] = &core.PriceRule{ID: 12, Model: "gpt-image-1.5", Mode: "expression"}
	})
	gen := map[string]any{"model": "gpt-image-1.5", "prompt": "a red fox"}
	if r := e.post("/v1/images/generations", gen, bearer()); r.status != 200 {
		t.Fatalf("generations: %d %s", r.status, r.body)
	}
	e.record()
	edit := map[string]any{"model": "gpt-image-1.5", "prompt": "add a hat", "images": []any{map[string]any{"image_url": "data:image/png;base64,iVBORw0KGgo="}}}
	if r := e.post("/v1/images/edits", edit, bearer()); r.status != 404 {
		t.Fatalf("edits: %d %s", r.status, r.body)
	}
	if got := u.last(); got.path != "/v1/images/generations" {
		t.Fatalf("an edit went upstream: %+v", got)
	}
	e.record()
}
