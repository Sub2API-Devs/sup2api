package gateway

import (
	"context"
	"errors"
	"io"
	"testing"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// brokenConverter is a plugin's ConverterService whose outbound side reads a reply
// into events that skip a seq.
type brokenConverter struct {
	core.ConverterPlugin
}

func (b *brokenConverter) BuildRequest(context.Context, *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	return &pluginv1.BuildRequestOut{Body: []byte(`{"q_model":"m"}`)}, nil
}

func (b *brokenConverter) ReadResponse(context.Context) (core.ConverterReadStream, error) {
	return &gapStream{}, nil
}

// gapStream answers the reply's end with an event numbered 2.
type gapStream struct{ ended bool }

func (s *gapStream) Send(in *pluginv1.ReadResponseIn) error {
	s.ended = s.ended || in.GetEnd() != nil
	return nil
}
func (s *gapStream) CloseSend() error { return nil }
func (s *gapStream) Recv() (*pluginv1.ReadResponseOut, error) {
	if !s.ended {
		return &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Ack{Ack: &pluginv1.ConvertAck{}}}, nil
	}
	if s.ended {
		s.ended = false
		return &pluginv1.ReadResponseOut{Kind: &pluginv1.ReadResponseOut_Events{Events: &irv1.EventBatch{Events: []*irv1.Event{
			{Seq: 2, Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}}}}}}, nil
	}
	return nil, io.EOF
}

// remoteEnv is convEnv with the q.chat protocol read and built by a
// plugin's converter, and two accounts of the type serving it.
func remoteEnv(t *testing.T, client core.ConverterPlugin) (*env, *qUpstream, *convert.Health) {
	q := newQUpstream(t)
	qp := &fakePlatform{urlFor: func(*pluginv1.Account) string { return q.srv.URL + "/q" }}
	health := &convert.Health{}
	e := newEnv(t, func(e *env) {
		remote := convert.Remote(convert.RemoteConfig{Client: client, Plugin: "qplug", Version: "1.0.0", IRVersion: "1.0", Health: health,
			Converter: manifest.Converter{Protocol: "q.chat", Outbound: true}})
		reg, _, err := convert.Bind(convert.Selection{
			Units: []convert.Unit{builtinSides(t, "anthropic.messages", ""), remote},
			Owner: func(protocol string) (string, bool) {
				if protocol == "q.chat" {
					return "qplug", true
				}
				return convert.ProviderCore, true
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		e.conv = reg
		info := e.addAccountType("qplug", "q_key", qp, manifest.AccountPlatform{Platform: "q", Answer: manifest.AnswerPassthrough})
		e.gen.addPlatform(info, manifest.Platform{ID: "q", Usage: *qUsage, Endpoints: []manifest.Endpoint{{
			ID: "chat", Method: "POST", Path: "/q/chat", Protocol: "q.chat", Kind: "proxy", Response: sseOrJSON,
			Auth: manifest.EndpointAuth{Headers: []string{"x-api-key"}}, Request: manifest.EndpointRequest{ModelPath: "q_model"},
			ErrorFormat: "plain", Billing: "usage", BillingTypes: []string{"per_request", "per_token", "expression"}}}})
		for id := int64(6); id <= 7; id++ {
			e.accounts.addTyped(testGroup, id, 100, "q", "qplug", "q_key")
			e.accounts.serveOn(id, "anthropic.messages")
		}
	})
	return e, q, health
}

// A plugin converter that breaks the invariants of a reply fails the
// request with 502 and nothing else: the upstream answered and was paid,
// so no other account is tried, and the failure counts against the
// converter (design #25 §C.4).
func TestRemoteConverterFailureIsFinal(t *testing.T) {
	e, q, health := remoteEnv(t, &brokenConverter{})
	r := e.messages(body(testModel, false))
	if r.status != 502 || r.json().Get("error.type").String() == "" {
		t.Fatalf("answer %d %s", r.status, r.body)
	}
	if n := len(q.bodies); n != 1 {
		t.Fatalf("the upstream was called %d times: a converter failure must not try another account", n)
	}
	got := health.Stats(convert.Provider{Protocol: "q.chat", Side: convert.SideOutbound, Plugin: "qplug", Version: "1.0.0"})
	if got.Failures != 1 {
		t.Fatalf("health %+v", got)
	}
}

// A plugin converter that fails on the request is not the request's fault:
// when no account could take it the answer is 502, not the 400 of a
// request the conversion cannot express.
func TestRemoteConverterRequestFailure(t *testing.T) {
	count := 0
	broken := &convert.ConverterError{Provider: convert.Provider{Protocol: "q.chat", Side: convert.SideOutbound, Plugin: "qplug"},
		Step: "build", Err: errors.New("the plugin crashed")}
	c, route := policyCall("a"), &typeRoute{conv: failedPrepared{calls: &count, err: broken}, upstream: "q.chat"}
	c.routes = map[core.AccountTypeKey]*typeRoute{{}: route}
	if c.usable(context.Background(), &core.AccountRef{}) {
		t.Fatal("a route whose converter failed is usable")
	}
	if e := c.unsupportedConversion(); e == nil || e.Status != 502 || e.Code != "converter_failed" || e.RecordType != errTypeInternal {
		t.Fatalf("refusal %+v", e)
	}
}
