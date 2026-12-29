package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/session"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// lineageTTL is how long the Hub knows whose response an ID is. It is longer than a conversation lives: once forgotten,
// another caller could continue the response.
const lineageTTL = 7 * 24 * time.Hour

// ForwardRequest is an authenticated data-plane call.
type ForwardRequest struct {
	Account *store.AccountRuntime
	Kind    grok.Kind
	Path    string // below the account's base URL
	Header  http.Header
	Body    []byte
	// Caller must be verified: it decides whose conversations the call may continue.
	Caller             hubcore.CallerScope
	SessionFingerprint string
	Probe              bool
	// UpstreamModel is the caller's name for the model, echoed when that model's quota is used up.
	UpstreamModel string
}

// Answer is a successful answer. Body must be closed; reading it to the end records the outcome.
type Answer struct {
	Status int
	Header http.Header
	Body   io.ReadCloser
}

// content is what the Hub needs to know about a request body.
type content struct {
	stream bool
	model  string
}

func badRequest(param, msg string) *hubcore.HubError {
	return &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest, Param: param, Message: msg}
}

func inspect(r ForwardRequest) (content, error) {
	if r.Kind.Method() == http.MethodGet {
		return content{}, nil
	}
	media, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media == "multipart/form-data" && !r.Kind.HasSession() {
		return inspectForm(r.Body, params["boundary"]), nil
	}
	if !gjson.ValidBytes(r.Body) || !gjson.ParseBytes(r.Body).IsObject() {
		return content{}, badRequest("", "The request body must be a JSON object / 请求体必须是 JSON 对象")
	}
	return content{
		stream: gjson.GetBytes(r.Body, "stream").Bool(),
		model:  strings.TrimSpace(gjson.GetBytes(r.Body, "model").String()),
	}, nil
}

// inspectForm reads the two small fields; the upstream judges the form itself.
func inspectForm(body []byte, boundary string) content {
	var c content
	form := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := form.NextRawPart()
		if err != nil {
			return c
		}
		if part.FileName() != "" {
			continue
		}
		value, _ := io.ReadAll(io.LimitReader(part, 256))
		switch text := strings.TrimSpace(string(value)); part.FormName() {
		case "model":
			c.model = text
		case "stream":
			c.stream = strings.EqualFold(text, "true")
		}
	}
}

// Forward sends r to xAI. The error is a *hubcore.HubError to answer with, or the context's error.
func (e *Engine) Forward(ctx context.Context, r ForwardRequest) (*Answer, error) {
	info, err := inspect(r)
	if err != nil {
		return nil, err
	}
	target := e.baseURLOf(r.Account.ClientOverrides, r.Kind) + r.Path
	// The caller's own body names its conversation, so this comes before the rewrite.
	ids := &grok.Session{}
	if r.Kind.HasSession() || r.Kind.IsMedia() {
		if ids, err = e.sessionFor(ctx, r); err != nil {
			return nil, err
		}
	}
	body, err := grok.RewriteBody(r.Kind, r.Body, grok.Rewrite{
		Stream: info.stream, CLIProxy: e.cfg.Endpoints.IsCLIProxy(target), Model: info.model, ConversationID: ids.ConversationID,
	})
	if err != nil {
		return nil, badRequest("", "The request body cannot be processed: "+err.Error()+" / 请求体无法处理")
	}
	resp, err := e.call(ctx, r.Account, func(token string) outbound {
		return outbound{
			account: r.Account, proxyURL: r.Account.ProxyURL, method: r.Kind.Method(), target: target, body: body,
			headers: e.cfg.Endpoints.APIHeaders(grok.APICall{
				Kind: r.Kind, Target: target, AccessToken: token, UserID: r.Account.UserID, Email: r.Account.Email,
				Client: e.clientOf(r.Account.ClientOverrides), Stream: info.stream, ContentType: contentTypeOf(r), Model: info.model, Session: ids,
			}),
		}
	})
	model := cmp.Or(r.UpstreamModel, info.model)
	if err != nil {
		return nil, e.failed(ctx, r, model, err)
	}
	return e.answer(ctx, r, resp, ids, model)
}

// contentTypeOf returns the content type to send. Only that of a form carries anything the upstream needs.
func contentTypeOf(r ForwardRequest) string {
	given := r.Header.Get("Content-Type")
	media, _, _ := mime.ParseMediaType(given)
	switch {
	case r.Kind.Method() == http.MethodGet:
		return ""
	case strings.HasPrefix(media, "multipart/"):
		return given
	}
	return "application/json"
}

func (e *Engine) sessionFor(ctx context.Context, r ForwardRequest) (*grok.Session, error) {
	settings, body := e.Settings(), r.Body
	if strings.HasPrefix(contentTypeOf(r), "multipart/") {
		body = nil // files, not fields
	}
	req := session.Request{
		AccountID: r.Account.ID, Caller: r.Caller, Seed: grok.ConversationSeed(body, r.Header, r.SessionFingerprint),
		PoolSize: settings.poolSize(), TTL: settings.sessionTTL(), NoTurn: !r.Kind.HasSession(),
	}
	if prev := strings.TrimSpace(gjson.GetBytes(r.Body, "previous_response_id").String()); prev != "" && r.Kind == grok.KindResponses {
		conversation, lineage := e.sessions.LookupResponse(ctx, r.Account.ID, r.Caller, prev)
		if lineage == session.LineageForeign {
			// xAI would continue it: for xAI both callers are the same account.
			return nil, badRequest("previous_response_id", "The previous response was not found / 找不到 previous_response_id 对应的响应")
		}
		if lineage == session.LineageOwn {
			e.remember(ctx, r, prev, conversation) // for as long again
		}
		req.ConversationID = conversation
	}
	// A health check is a conversation of its own, and so is a call that was overtaken by a change of the account.
	ids, err := session.NewIDs(), error(nil)
	if !r.Probe {
		e.whileCurrent(r.Account, func() { ids, err = e.sessions.Resolve(ctx, req) })
	}
	if err != nil {
		return nil, &hubcore.HubError{HTTPStatus: http.StatusServiceUnavailable, Type: hubcore.TypeServer, Code: hubcore.CodeUpstreamUnavailable,
			Message: "The session store is unavailable / 会话存储不可用"}
	}
	return &grok.Session{ConversationID: ids.ConversationID, SessionID: ids.SessionID, TurnIdx: ids.TurnIdx,
		AgentID: r.Account.AgentID, RequestID: hubcore.NewUUIDv4()}, nil
}

// remember records whose response this is, and of which conversation.
func (e *Engine) remember(ctx context.Context, r ForwardRequest, responseID, conversationID string) {
	e.whileCurrent(r.Account, func() {
		e.sessions.RememberResponse(ctx, r.Account.ID, r.Caller, responseID, conversationID, max(e.Settings().sessionTTL(), lineageTTL))
	})
}

// failed records a failed call and returns what to answer.
func (e *Engine) failed(ctx context.Context, r ForwardRequest, model string, err error) error {
	failure, ok := err.(*callError)
	if !ok {
		return err
	}
	if failure.Code == hubcore.CodeModelQuotaExhausted {
		failure.Model = model
	}
	e.record(ctx, r.Account, outcome{failure: failure, uncounted: r.Probe})
	return failure.HubError
}

func (e *Engine) answer(ctx context.Context, r ForwardRequest, resp *http.Response, ids *grok.Session, model string) (*Answer, error) {
	done := func(failure *callError, completed bool) {
		e.record(ctx, r.Account, outcome{failure: failure, completed: completed, uncounted: r.Probe})
	}
	remember := func(responseID string) {
		if r.Kind == grok.KindResponses && responseID != "" {
			e.remember(ctx, r, responseID, ids.ConversationID)
		}
	}
	out := &Answer{Status: resp.StatusCode, Header: resp.Header, Body: resp.Body}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case media == "text/event-stream":
		out.Body = newEventStream(resp.Body, r.Kind, streamHooks{
			responseID: remember,
			classify: func(event []byte) *callError {
				hub, effect := grok.StreamFailure(grok.Failure{Header: http.Header{}, Body: event, Model: model, QuotaResets: quotaResets(r.Account), Now: e.cfg.Now()})
				hub.Message = e.redact(r.Account, hub.Message)
				return &callError{HubError: hub, effect: effect, detail: hub.Message}
			},
			canceled: func() bool { return ctx.Err() != nil },
			done:     done,
		})
	case r.Kind == grok.KindResponses:
		defer resp.Body.Close()
		body, err := readWhole(resp.Body, maxJSONBody)
		if err != nil {
			return nil, e.failed(ctx, r, model, e.unreadable(ctx, r.Account, err))
		}
		remember(gjson.GetBytes(body, "id").String())
		done(nil, true)
		out.Body = io.NopCloser(bytes.NewReader(body))
	default:
		out.Body = &plainBody{src: resp.Body, done: func(err error) {
			if err == nil {
				done(nil, true)
				return
			}
			failure, _ := e.transportError(ctx, r.Account, err).(*callError)
			done(failure, false)
		}}
	}
	return out, nil
}

var errTooLarge = errors.New("the answer is too large")

// readWhole reads src to its end. More than limit bytes are an error: half a JSON object is of no use.
func readWhole(src io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err == nil && int64(len(body)) > limit {
		return nil, errTooLarge
	}
	return body, err
}

func (e *Engine) unreadable(ctx context.Context, acc *store.AccountRuntime, err error) error {
	if !errors.Is(err, errTooLarge) {
		return e.transportError(ctx, acc, err)
	}
	return &callError{effect: grok.EffectNote, detail: err.Error(), HubError: &hubcore.HubError{HTTPStatus: http.StatusBadGateway,
		Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway, Message: "The answer of xAI is too large / xAI 的响应过大"}}
}

// plainBody passes an answer through and reports how it ended.
type plainBody struct {
	src      io.ReadCloser
	done     func(err error)
	reported bool
}

func (b *plainBody) Read(p []byte) (int, error) {
	n, err := b.src.Read(p)
	if err != nil && !b.reported {
		b.reported = true
		if err == io.EOF {
			b.done(nil)
		} else {
			b.done(err)
		}
	}
	return n, err
}

func (b *plainBody) Close() error { return b.src.Close() }
