package grpcruntime

import (
	"context"
	"errors"
	"io"
	"runtime/debug"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// checkUpstreamRequest is the part of validating a relay that needs nothing
// of the gateway: the request is there, and its method and headers follow
// protocol.CheckRelayHeaders, the rule the SDK applies before it relays.
// Its body has no bound here: the client's body was admitted by the
// gateway's request body limit, and what the plugin makes of it is its own.
func checkUpstreamRequest(req *pluginv1.UpstreamRequest) error {
	if req == nil || req.GetUrl() == "" {
		return status.Error(codes.InvalidArgument, "request with a url is required")
	}
	if err := protocol.CheckRelayHeaders(req); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return nil
}

// RelayUpstream takes the final upstream request of an execution. Without
// wait it is only checked and kept: platformAdapter.Execute hands it to the
// gateway once the plugin returned host_usage, so nothing is sent while the
// plugin is still in its call. With wait the gateway sends and relays now
// and the plugin gets the observation.
func (h *hostServer) RelayUpstream(ctx context.Context, in *pluginv1.RelayUpstreamRequest) (out *pluginv1.RelayUpstreamResponse, err error) {
	sc, err := h.enter(in.GetExecutionToken())
	if err != nil {
		return nil, err
	}
	defer func() {
		if v := recover(); v != nil {
			out, err = nil, h.panicked(v, "relay failed internally")
		}
		sc.leave()
	}()
	switch {
	case !sc.relay:
		return nil, status.Error(codes.PermissionDenied, "RelayUpstream is for Execute calls")
	case sc.relayed:
		return nil, status.Error(codes.FailedPrecondition, "upstream already relayed")
	case in.GetWait() && (!sc.wait || sc.client.Relay == nil):
		return nil, status.Error(codes.FailedPrecondition, "a waiting relay needs extract_usage or task_submission")
	}
	req := in.GetRequest()
	if err := checkUpstreamRequest(req); err != nil {
		return nil, err
	}
	cctx, cancel := sc.hostContext(ctx)
	defer cancel()
	if sc.client.Check != nil {
		if err := sc.client.Check(cctx, req); err != nil {
			return nil, status.Error(codes.InvalidArgument, refusal(err))
		}
	}
	sc.relayed = true
	if !in.GetWait() {
		sc.parked = req
		return &pluginv1.RelayUpstreamResponse{}, nil
	}
	out, err = sc.client.Relay(cctx, req)
	if err != nil {
		return nil, status.Error(codes.Unavailable, refusal(err))
	}
	if (out.GetObservation() == nil) == (out.GetError() == nil) {
		return nil, status.Error(codes.Internal, "relay ended without exactly one of observation and error")
	}
	return out, nil
}

// panicked is the answer to a host call that panicked in the core: Internal
// with msg for the plugin, an ERROR with the panic and its stack for the
// operator, who would otherwise see only msg.
func (h *hostServer) panicked(v any, msg string) error {
	h.i.log.Error("host call panicked", "panic", v, "stack", string(debug.Stack()))
	return status.Error(codes.Internal, msg)
}

// refusal is the text of a host refusal for the plugin: the message of a
// core error, without its internal cause.
func refusal(err error) string {
	var ce *core.Error
	if errors.As(err, &ce) {
		return ce.Message
	}
	return err.Error()
}

// ExecuteHTTP is the fetch form: one bounded exchange for the plugin, during
// an Execute, a Monitor or a console route call (CONTRACTS §117).
func (h *hostServer) ExecuteHTTP(ctx context.Context, in *pluginv1.ExecutionHTTPRequest) (out *pluginv1.ExecutionHTTPResponse, err error) {
	sc, err := h.enter(in.GetExecutionToken())
	if err != nil {
		return nil, err
	}
	defer func() {
		if v := recover(); v != nil {
			out, err = nil, h.panicked(v, "execution HTTP failed internally")
		}
		sc.leave()
	}()
	if sc.client.Fetch == nil {
		return nil, status.Error(codes.FailedPrecondition, "this call has no fetch capability")
	}
	host, err := h.requireFetchHost(ctx, sc, in.GetUrl())
	if err != nil {
		return nil, err
	}
	if err := h.requireFetchTicket(sc, host, in.GetProxyTicket()); err != nil {
		return nil, err
	}
	cctx, cancel := sc.hostContext(ctx)
	defer cancel()
	out, err = sc.client.Fetch(cctx, in)
	if err != nil {
		return nil, toStatus(err)
	}
	if out == nil {
		return nil, status.Error(codes.Internal, "fetch returned no response")
	}
	if cctx.Err() == nil && out.GetStatus() >= 200 && out.GetStatus() <= 599 && out.GetTransportError() == "" {
		sc.evidence = true
	}
	return out, nil
}

// ResolveProxyTicket opens a proxy ticket issued to the console caller of a
// HandleHTTP route call, only for plugins declaring ui.settings.upstreamFields.
func (h *hostServer) ResolveProxyTicket(ctx context.Context, in *pluginv1.ResolveProxyTicketRequest) (out *pluginv1.ResolveProxyTicketResponse, err error) {
	sc, err := h.enter(in.GetExecutionToken())
	if err != nil {
		return nil, err
	}
	defer func() {
		if v := recover(); v != nil {
			out, err = nil, h.panicked(v, "proxy ticket resolution failed internally")
		}
		sc.leave()
	}()
	if !sc.route {
		return nil, status.Error(codes.PermissionDenied, "ResolveProxyTicket is only for console route calls")
	}
	m := h.i.pkg.Manifest
	if m == nil || m.UI == nil || m.UI.Settings == nil || len(m.UI.Settings.UpstreamFields) == 0 {
		return nil, status.Error(codes.PermissionDenied, "ResolveProxyTicket requires manifest ui.settings.upstreamFields")
	}
	resolver, ok := h.i.rt.o.Accounts.(core.ProxyTicketResolver)
	if !ok {
		return nil, status.Error(codes.Unavailable, "proxy tickets are unavailable")
	}
	cctx, cancel := sc.hostContext(ctx)
	defer cancel()
	proxy, err := resolver.ResolveProxyTicket(cctx, h.key(), in.GetProxyTicket())
	if err != nil {
		return nil, toStatus(err)
	}
	return &pluginv1.ResolveProxyTicketResponse{Proxy: proxy}, nil
}

// requireFetchHost accepts the http(s) URL of a fetch whose host the
// manifest allows for the account or plugin settings (externalServices, the
// account's own upstream addresses, or ui.settings.upstreamFields) and the
// administrator's plugin network access lets the plugin reach
// (core.CheckPluginUpstreamWithSettings, CONTRACTS §112.17, §113). Whether
// the address may be reached at all (the SSRF policy, the account's proxy) is
// the fetch's to decide, not this check's.
func (h *hostServer) requireFetchHost(ctx context.Context, sc *callScope, raw string) (string, error) {
	host, err := httpHost(raw)
	if err != nil {
		return "", err
	}
	if ce := core.CheckPluginUpstreamWithSettings(ctx, h.i.rt.o.NetworkAccess, h.key(), h.i.pkg.Manifest, h.i.ConfigJSON(), raw,
		sc.account.GetType(), sc.account.GetSettingsJson(), sc.account.GetCredentialsJson()); ce != nil {
		return "", toStatus(ce)
	}
	return host, nil
}

func (h *hostServer) requireFetchTicket(sc *callScope, host, ticket string) error {
	if !sc.route {
		if ticket != "" {
			return status.Error(codes.PermissionDenied, "a fetch carries a proxy ticket in a console route call, and only there")
		}
		return nil
	}
	if ticket != "" || h.i.settingsAddressHost(host) {
		return nil
	}
	return status.Error(codes.PermissionDenied, "a fetch carries a proxy ticket in a console route call, and only there")
}

// Execute runs PlatformService.Execute for one attempt (core.ExecutePlugin).
func (a platformAdapter) Execute(ctx context.Context, in *pluginv1.ExecuteRequest, client core.ExecutionClient) (res core.ExecutionResult, err error) {
	if in == nil {
		return res, errors.New("Execute requires a request")
	}
	// Execute may span a whole upstream exchange (a relay that waits), so
	// it takes no call slot and has no timeout at all: long streams never
	// hold the slots of the request-path RPCs (CONTRACTS §43.1), and the
	// plugin's own work is not timed either. A hung plugin ends with ctx
	// (the client leaving, the upstream's timeouts on a relay) or with its
	// process.
	err = a.i.call(ctx, classNoSlot, 0, func(ctx context.Context, p *proc) error {
		sc := &callScope{client: client, account: in.GetAccount(), relay: true, wait: in.GetExtractUsage() || in.GetTaskSubmission()}
		out, err := withScope(ctx, p, sc, func(ctx context.Context, token string) (*pluginv1.ExecuteResponse, error) {
			req := shallowClone(in)
			req.ExecutionToken = token
			return p.platform.Execute(ctx, req)
		})
		if err != nil {
			return err
		}
		if out == nil {
			return errors.New("Execute returned no response")
		}
		res.Response = out
		// A parked request leaves the runtime only with host_usage: any
		// other answer, like any error above, leaves it unsent.
		if out.GetHostUsage() != nil {
			res.Relay = sc.parked
		}
		return nil
	})
	return res, err
}

var _ core.ExecutePlugin = platformAdapter{}

// ExecuteStream runs PlatformService.ExecuteStream for one attempt
// (core.AnswerPlugin). Like Execute it takes no call slot and has no
// timeout: the stream spans a whole upstream exchange.
func (a platformAdapter) ExecuteStream(ctx context.Context, in *pluginv1.ExecuteRequest, client core.ExecutionClient, drive func(core.AnswerStream)) error {
	if in == nil {
		return errors.New("ExecuteStream requires a request")
	}
	return a.i.call(ctx, classNoSlot, 0, func(ctx context.Context, p *proc) error {
		sc := &callScope{client: client, account: in.GetAccount()}
		_, err := withScope(ctx, p, sc, func(ctx context.Context, token string) (struct{}, error) {
			stream, err := p.platform.ExecuteStream(ctx)
			if err != nil {
				return struct{}{}, err
			}
			req := shallowClone(in)
			req.ExecutionToken = token
			s := &answerStream{stream: stream, sc: sc}
			if err := s.Send(&pluginv1.ExecHostFrame{Kind: &pluginv1.ExecHostFrame_Open{Open: req}}); err != nil {
				return struct{}{}, s.ended(err)
			}
			drive(s)
			return struct{}{}, nil
		})
		return err
	})
}

var _ core.AnswerPlugin = platformAdapter{}

// answerStream is the host's side of one ExecuteStream call.
type answerStream struct {
	stream pluginv1.PlatformService_ExecuteStreamClient
	sc     *callScope
	send   sync.Mutex // a gRPC stream takes one Send at a time
}

func (s *answerStream) Send(f *pluginv1.ExecHostFrame) error {
	s.send.Lock()
	defer s.send.Unlock()
	return s.stream.Send(f)
}

// ended is why a Send failed: gRPC reports io.EOF there and keeps the
// stream's status for Recv.
func (s *answerStream) ended(err error) error {
	if !errors.Is(err, io.EOF) {
		return err
	}
	if _, rerr := s.stream.Recv(); rerr != nil && !errors.Is(rerr, io.EOF) {
		return rerr
	}
	return err
}

// Recv is the plugin's next frame. Its upstream request is checked like a
// relay's (RelayUpstream): a refused one ends the attempt, and the stream
// with it once the driver returns.
func (s *answerStream) Recv() (*pluginv1.ExecPluginFrame, error) {
	f, err := s.stream.Recv()
	if err != nil {
		return nil, err
	}
	req := f.GetUpstream()
	if f.GetKind() == nil {
		return nil, status.Error(codes.InvalidArgument, "an ExecuteStream frame without a kind")
	}
	if _, ok := f.GetKind().(*pluginv1.ExecPluginFrame_Upstream); !ok {
		return f, nil
	}
	if err := checkUpstreamRequest(req); err != nil {
		return nil, err
	}
	if check := s.sc.client.Check; check != nil {
		if err := check(s.sc.ctx, req); err != nil {
			return nil, status.Error(codes.InvalidArgument, refusal(err))
		}
	}
	return f, nil
}
