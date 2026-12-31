package convert

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// A plugin's converter as the two sides of its protocol (design #25 §C.3):
// the calls of its ConverterService behind Inbound and Outbound, so the
// registry and the gateway treat it as they treat a built-in protocol. The
// plugin speaks the wire format of the IR (sub2api.ir.v1); what crosses is
// mapped here (irwire), and what only the core may do stays here:
//
//   - the values of the signature codec (gts1): a plugin never sees how
//     they are made. Its parse hands them on as it found them and the core
//     reads them (canon.Unsign); for a reply the core makes them and the
//     plugin's writer only places them: each comes with the event that
//     brings its signature (IR v1 client_token), those of the first events
//     also when the reply opens (WriteOpen.client_tokens);
//   - who issued a signature: what a plugin's reader gives is signed by the
//     account the request went to, whatever the plugin said;
//   - which signatures an outbound side is given: those of its own platform
//     and of the families its manifest lists, issued by this account or by
//     an issuer unknown; the others stay behind as reasoning losses;
//   - the invariants of a reply (irconv.EventChecker): events breaking one
//     are a failure of the converter, as are a call that fails and frames
//     out of order (ConverterError). The gateway answers 502 and neither
//     tries another account nor cools this one: the upstream did its part.
//
// A reply is converted under the context of its attempt
// (Replier): the stream of a reader or a writer ends with it.
//
// A call is given the time the administrators set (RemoteConfig.CallTimeout,
// the gateway's converter_call_timeout_ms): a unary call as a whole, a
// reply's stream each time it waits for the plugin (limit.go). A converter
// that takes longer has failed as one that answers wrongly has.
//
// Every call counts in the converter's Health; one that failed without the
// converter's doing (remote.failed) is no failure there.

// RemoteConfig is one converter a plugin's manifest declares.
type RemoteConfig struct {
	Client core.ConverterPlugin
	// Plugin and Version are the plugin's key and version.
	Plugin, Version string
	Converter       manifest.Converter
	// IRVersion is the IR version negotiated with the plugin
	// (irwire.Negotiate).
	IRVersion string
	// Health counts the calls; nil counts nothing.
	Health *Health
	// CallTimeout is how long the converter may take over one call, read
	// at every call: 0, as nil, is no limit.
	CallTimeout func(context.Context) time.Duration
}

// Remote returns the unit of a plugin's converter: the sides its manifest
// declares, at the grade it states, for the task its protocol is of
// (protocolTask). It offers no capability: a manifest cannot declare one
// yet. The inbound side of an image protocol needs image output
// (protocolNeeds), as the built-in image protocol's does.
func Remote(cfg RemoteConfig) Unit {
	r := &remote{RemoteConfig: cfg, platform: canon.PlatformOf(cfg.Converter.Protocol)}
	u := Unit{Protocol: cfg.Converter.Protocol, Plugin: cfg.Plugin, Version: cfg.Version, Grade: GradeFair, Task: protocolTask(cfg.Converter.Protocol)}
	if cfg.Converter.Grade == manifest.ConverterGradeGood {
		u.Grade = GradeGood
	}
	if cfg.Converter.Inbound {
		u.Inbound, u.Needs = remoteInbound{r}, protocolNeeds(cfg.Converter.Protocol)
	}
	if cfg.Converter.Outbound {
		u.Outbound = remoteOutbound{r}
	}
	return u
}

// protocolTask is the task of a protocol by its domain
// (core.ProtocolDomain): a converter of an embeddings or count_tokens
// protocol embeds or counts, one of any other protocol, or of a plugin's
// protocol, replies. A plugin replacing a built-in side of embeddings or
// counts so pairs as the side it replaces.
func protocolTask(protocol string) canon.Task {
	switch core.ProtocolDomain(protocol, manifest.Endpoint{}) {
	case core.ProtocolDomainEmbeddings:
		return canon.TaskEmbed
	case core.ProtocolDomainCountTokens:
		return canon.TaskCount
	}
	return canon.TaskGenerate
}

// protocolNeeds are the capabilities the inbound side of a protocol needs
// of an outbound side, by its domain: an image request needs an upstream
// that answers with images, not a chat or Anthropic one.
func protocolNeeds(protocol string) []string {
	if core.ProtocolDomain(protocol, manifest.Endpoint{}) == core.ProtocolDomainImages {
		return []string{canon.CapImageOutput}
	}
	return nil
}

// ConverterError is the failure of a plugin's converter itself: a call that
// failed, frames out of order, events breaking the invariants of a reply.
type ConverterError struct {
	Provider
	// Step is what the converter was doing: parse, build, read or write.
	Step string
	Err  error
}

func (e *ConverterError) Error() string {
	return fmt.Sprintf("converter of %s (%s) by plugin %s: %s: %v", e.Protocol, e.Side, e.Plugin, e.Step, e.Err)
}

func (e *ConverterError) Unwrap() error { return e.Err }

type remote struct {
	RemoteConfig
	platform string
}

func (r *remote) provider(side Side) Provider {
	return Provider{Protocol: r.Converter.Protocol, Side: side, Plugin: r.Plugin, Version: r.Version}
}

// failed returns the ConverterError of a call of side that failed under
// ctx, and counts it unless the converter had no part in it: the call was
// given up (ctx ended: the client left, the attempt ended), or the
// plugin's instance was not serving (an upgrade, a restart).
func (r *remote) failed(ctx context.Context, side Side, step string, err error) error {
	p := r.provider(side)
	if ctx.Err() == nil && !errors.Is(err, core.ErrPluginNotServing) {
		r.Health.note(p, true, 0)
	}
	return &ConverterError{Provider: p, Step: step, Err: err}
}

// callContext is what a call knows about its request.
func (r *remote) callContext(ctx context.Context, endpointID string) *pluginv1.ConvertContext {
	return &pluginv1.ConvertContext{Protocol: r.Converter.Protocol, EndpointId: endpointID, RequestId: core.RequestID(ctx), IrVersion: r.IRVersion}
}

// ------------------------------------------------------------------ inbound

type remoteInbound struct{ r *remote }

// requestTook is the elapsed duration of a timed request call, at least 1ns so
// sub-tick calls on coarse monotonic clocks (Windows) do not hit Health.note's
// zero sentinel reserved for untimed reply streams.
func requestTook(start time.Time) time.Duration {
	return max(time.Since(start), time.Nanosecond)
}

// Parse implements Inbound. The plugin's rejection is the request's fault;
// anything else that fails is the converter's.
func (in remoteInbound) Parse(ctx context.Context, input ParseInput) (*Request, []Loss, error) {
	r := in.r
	cc := r.callContext(ctx, input.EndpointID)
	cc.PathParams, cc.Headers = input.PathParams, passedHeaders(input.Headers, r.Converter.PassHeaders)
	start := time.Now()
	lctx, done := r.limited(ctx)
	out, err := r.Client.ParseRequest(lctx, &pluginv1.ParseRequestIn{Ctx: cc, Body: input.Body})
	done()
	switch {
	case err != nil:
		return nil, nil, r.failed(ctx, SideInbound, "parse", overdue(lctx, err))
	case out.GetRejectReason() != "":
		r.Health.note(r.provider(SideInbound), false, requestTook(start))
		return nil, nil, &RequestError{Cause: errors.New(out.GetRejectReason())}
	case out.GetRequest() == nil:
		return nil, nil, r.failed(ctx, SideInbound, "parse", errors.New("neither a request nor a reject reason"))
	}
	req, env, err := irwire.DecodeRequest(out.GetRequest())
	if err != nil {
		return nil, nil, r.failed(ctx, SideInbound, "parse", err)
	}
	r.Health.note(r.provider(SideInbound), false, requestTook(start))
	// The request is of the converter's protocol, whatever it wrote.
	req.Protocol, req.Platform = r.Converter.Protocol, r.platform
	lost := append(irwire.DecodeLosses(out.GetLosses()), env.Losses...)
	lost = append(lost, canon.Unsign(req, input.Signature)...)
	return req, canon.SortLosses(lost), nil
}

// passedHeaders are the client headers a converter's manifest lets through,
// by lower-cased name.
func passedHeaders(h http.Header, names []string) map[string]string {
	var out map[string]string
	for _, name := range names {
		if v := h.Get(name); v != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[strings.ToLower(name)] = v
		}
	}
	return out
}

// NewWriter implements Inbound. The plugin is called with the first events:
// the tokens of a reply are made from them.
func (in remoteInbound) NewWriter(open WriteOpen) (Writer, error) {
	return &remoteWriter{r: in.r, open: open}, nil
}

// ------------------------------------------------------------------ outbound

type remoteOutbound struct{ r *remote }

// Build implements Outbound. A request the plugin's protocol cannot express
// (INVALID_ARGUMENT) is the request's fault; anything else that fails is
// the converter's.
func (out remoteOutbound) Build(ctx context.Context, req *Request, opt BuildOptions) (*Built, error) {
	r := out.r
	wire, lost, err := r.wireRequest(req, opt)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	lctx, done := r.limited(ctx)
	built, err := r.Client.BuildRequest(lctx, &pluginv1.BuildRequestIn{
		Ctx: r.callContext(ctx, opt.EndpointID), Request: wire, NoSignatureReplay: opt.NoSignatureReplay, Options: opt.Options,
	})
	done()
	var refused *core.Error
	switch {
	case errors.As(err, &refused) && refused.Code == core.ErrInvalidArgument.Code:
		r.Health.note(r.provider(SideOutbound), false, requestTook(start))
		return nil, &RequestError{Cause: errors.New(refused.Message)}
	case err != nil:
		return nil, r.failed(ctx, SideOutbound, "build", overdue(lctx, err))
	}
	r.Health.note(r.provider(SideOutbound), false, requestTook(start))
	if built.GetPathSuffix() != "" || len(built.GetHeaders()) > 0 {
		// The account's plugin builds the upstream request from the body
		// alone: there is nowhere to hand it a path suffix or headers yet.
		// A converter that needs them cannot serve, whatever the request.
		return nil, r.failed(ctx, SideOutbound, "build", errors.New("it sets a path suffix or headers, which the gateway does not carry"))
	}
	b := &Built{Body: built.GetBody(), Losses: canon.SortLosses(append(lost, irwire.DecodeLosses(built.GetLosses())...)), EndpointID: opt.EndpointID}
	return b.SignedBy(opt.SignatureBinding), nil
}

// wireRequest is req as the plugin's IR carries it, with what that left
// out: the reasoning state its upstream cannot read (withheld) and what its
// IR version has no field for. A request of a task the IR does not have is
// the request's fault.
func (r *remote) wireRequest(req *Request, opt BuildOptions) (*irv1.Request, []Loss, error) {
	wire := irwire.EncodeRequest(req, irwire.Envelope{Version: r.IRVersion, UpstreamModel: opt.UpstreamModel})
	lost := r.withheld(wire, opt.SignatureBinding)
	task := wire.GetTask()
	older, err := irwire.Strip(wire, r.IRVersion)
	if err != nil {
		return nil, nil, err
	}
	if task != wire.GetTask() {
		// A plugin of an IR without the request's task (an embedding or a
		// count for a 1.0 converter) would read it as a conversation.
		return nil, nil, &RequestError{Cause: fmt.Errorf("the converter of IR %s cannot express a %s request", r.IRVersion, task)}
	}
	return wire, append(lost, irwire.DecodeLosses(older)...), nil
}

// withheld takes out of a request for the plugin the reasoning state its
// upstream cannot read (IR v1 signed_by): a signature of another family,
// or one issued under another account's binding. Each is a reasoning loss.
func (r *remote) withheld(w *irv1.Request, binding string) []Loss {
	reads := func(family string) bool {
		return family == r.platform || slices.Contains(r.Converter.SignatureFamilies, family)
	}
	var lost []Loss
	for _, m := range w.GetMessages() {
		for _, p := range m.GetParts() {
			by := p.GetSignedBy()
			keep := reads(by.GetFamily()) && (by.GetBinding() == "" || by.GetBinding() == binding)
			// unsigned: the signature went; unsealed: the sealed reasoning
			// did, which says nothing of the signature.
			unsigned, unsealed := false, false
			switch k := p.GetKind().(type) {
			case *irv1.Part_Text:
				unsigned = !keep && len(k.Text.GetSignature()) > 0
				if unsigned {
					k.Text.Signature = nil
				}
			case *irv1.Part_ToolCall:
				unsigned = !keep && len(k.ToolCall.GetSignature()) > 0
				if unsigned {
					k.ToolCall.Signature = nil
				}
			case *irv1.Part_Thinking:
				t := k.Thinking
				if !keep && len(t.GetSignature()) > 0 {
					t.Signature, unsigned = nil, true
				}
				if len(t.GetSealed()) > 0 && !reads(t.GetSealedBy()) {
					t.Sealed, t.SealedBy, unsealed = nil, "", true
				}
			}
			if unsigned {
				p.SignedBy = nil
			}
			if unsigned || unsealed {
				lost = append(lost, Loss{Category: LossReasoning, Path: p.GetSrc()})
			}
		}
	}
	return lost
}

// NewReader implements Outbound.
func (out remoteOutbound) NewReader(open ReadOpen) (Reader, error) {
	rd := &remoteReader{r: out.r, open: open, by: canon.Signer{Family: out.r.platform}}
	if open.Built != nil {
		rd.by.Binding, rd.endpoint = open.Built.Binding(), open.Built.EndpointID
	}
	return rd, nil
}
