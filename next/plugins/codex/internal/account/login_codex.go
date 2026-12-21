package account

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// LifeSciencesOAuthStateSuffix is appended by OpenAI's Life Sciences onboarding
// redirect to the OAuth state parameter (codex-rs/login/src/server.rs:450-458).
const LifeSciencesOAuthStateSuffix = ".onboarding_entrypoint=life_sciences"

type codexSession struct {
	State    string `json:"state"`
	Verifier string `json:"code_verifier"`
}

// CodexStartResponse answers POST /auth/codex/start.
type CodexStartResponse struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
}

// CodexExchangeRequest is the body of POST /auth/codex/exchange.
type CodexExchangeRequest struct {
	SessionID   string `json:"session_id"`
	CallbackURL string `json:"callback_url"`
}

// CodexExchangeResponse answers POST /auth/codex/exchange.
type CodexExchangeResponse struct {
	Credentials Credentials `json:"credentials"`
}

// CallbackParams holds the parsed OAuth callback parameters pasted by the operator.
type CallbackParams struct {
	Code             string
	State            string
	Error            string
	ErrorDescription string
}

// PKCEChallenge computes the S256 PKCE code challenge for verifier.
func PKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthorizeURL builds the official Sign in with Codex browser authorization URL
// matching codex-rs/login/src/server.rs:build_authorize_url, keeping the official
// parameter insertion order (authorization.rs:21-41, server.rs:591-595).
func AuthorizeURL(authBase, state, verifier, originator string) string {
	q := EncodeOrderedForm([]FormPair{
		{Key: "response_type", Val: "code"},
		{Key: "client_id", Val: CodexClientID},
		{Key: "redirect_uri", Val: CodexRedirectURI},
		{Key: "code_challenge", Val: PKCEChallenge(verifier)},
		{Key: "code_challenge_method", Val: "S256"},
		{Key: "state", Val: state},
		{Key: "scope", Val: CodexScope},
		{Key: "id_token_add_organizations", Val: "true"},
		{Key: "codex_cli_simplified_flow", Val: "true"},
		{Key: "originator", Val: originator},
	})
	return strings.TrimRight(authBase, "/") + "/oauth/authorize?" + string(q)
}

// ParseCallback extracts code/state/error from a pasted callback URL, query string, or fragment.
func ParseCallback(raw string) (CallbackParams, error) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "\"'<>` \t\r\n")
	s = strings.ReplaceAll(s, "&amp;", "&")
	if s == "" {
		return CallbackParams{}, errors.New("the callback address is empty / 回调网址为空")
	}
	var query, fragment string
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s, fragment = s[:i], s[i+1:]
	}
	switch i := strings.IndexByte(s, '?'); {
	case i >= 0:
		query = s[i+1:]
	case strings.Contains(s, "://") || (!strings.Contains(s, "=") && strings.Contains(s, "/")):
		query = ""
	default:
		query = s
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return CallbackParams{}, fmt.Errorf("cannot read the callback address / 无法解析回调网址: %w", err)
	}
	if values.Get("code") == "" && values.Get("error") == "" && fragment != "" {
		if fv, ferr := url.ParseQuery(fragment); ferr == nil {
			values = fv
		}
	}
	cb := CallbackParams{
		Code:             strings.TrimSpace(values.Get("code")),
		State:            strings.TrimSpace(values.Get("state")),
		Error:            strings.TrimSpace(values.Get("error")),
		ErrorDescription: strings.TrimSpace(values.Get("error_description")),
	}
	if cb.Code == "" && cb.Error == "" {
		return cb, errors.New("the callback address has no code: paste the whole address of the page that failed to open / 回调网址中没有 code：请粘贴打不开的那个页面的完整地址")
	}
	return cb, nil
}

// HandleCodexStart creates a PKCE authorization session and returns the authorize URL.
func (s *Service) HandleCodexStart(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	call, refused := s.StartCall(req)
	if refused != nil {
		return refused, nil
	}
	sess := codexSession{
		State:    randomToken(32),
		Verifier: randomToken(64),
	}
	sessionID, err := s.newSession(ctx, KVCodexNamespace, req, sess, codexSessionTTL)
	if err != nil {
		return sessionNotStored(err), nil
	}
	return pluginsdk.DataResponse(CodexStartResponse{
		SessionID:    sessionID,
		AuthorizeURL: AuthorizeURL(s.ep.Auth, sess.State, sess.Verifier, call.Agent.Originator),
	}), nil
}

// HandleCodexExchange verifies the pasted callback state (including Life Sciences suffix)
// and exchanges the authorization code for Codex credentials using raw auth headers.
func (s *Service) HandleCodexExchange(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in CodexExchangeRequest
	if err := decodeOptionalJSON(req, &in); err != nil {
		return errInvalidJSON(), nil
	}
	id := strings.TrimSpace(in.SessionID)
	if id == "" {
		return errNoSession(), nil
	}
	call, refused := s.ReadCall(req)
	if refused != nil {
		return refused, nil
	}
	cb, err := ParseCallback(in.CallbackURL)
	if err != nil {
		return flowError("invalid_callback", err.Error()), nil
	}
	var sess codexSession
	found, err := s.loadSession(ctx, KVCodexNamespace, id, req, &sess)
	if err != nil {
		return sessionUnreadable(err), nil
	}
	if !found {
		return pluginsdk.ErrorResponse(http.StatusNotFound, "session_expired", "the authorization session expired; generate a new link / 授权会话已过期，请重新生成链接"), nil
	}
	cbState := cb.State
	if cbState != sess.State && strings.TrimSuffix(cbState, LifeSciencesOAuthStateSuffix) == sess.State {
		cbState = sess.State
	}
	if cbState != sess.State {
		return flowError("state_mismatch", "the callback does not belong to this authorization (state mismatch); paste the address from the latest link / 回调与本次授权不匹配（state 不一致），请粘贴最新链接的回调地址"), nil
	}
	if cb.Error != "" {
		return s.callbackRefused(ctx, id, cb), nil
	}
	c, f := s.redeemCode(ctx, "Sign in with Codex", call, cb.Code, sess.Verifier, CodexRedirectURI)
	if f != nil && f.code == codeProxyRefused {
		return flowError(f.code, refusedMessage(f.msg)), nil
	}
	if f != nil {
		return upstreamError(f.code, f.msg), nil
	}
	s.deleteEntry(ctx, KVCodexNamespace, id)
	s.tryObtainAPIKey(ctx, call, c.IDToken)
	return pluginsdk.DataResponse(CodexExchangeResponse{Credentials: c}), nil
}

func (s *Service) callbackRefused(ctx context.Context, id string, cb CallbackParams) *pluginv1.HTTPResponse {
	msg := cb.Error
	if cb.ErrorDescription != "" {
		msg += ": " + cb.ErrorDescription
	}
	msg = RedactSecrets(msg, cb.Code)
	s.log().Warn("codex: Sign in with Codex authorization failed", "oauth_error", textutil.Clip(cb.Error, 64))
	if cb.Error == "access_denied" {
		s.deleteEntry(ctx, KVCodexNamespace, id)
		return flowError("access_denied", "authorization was denied / 授权被拒绝 ("+msg+")")
	}
	return flowError("authorization_failed", "authorization failed / 授权失败 ("+msg+")")
}
