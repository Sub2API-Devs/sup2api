package account

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// LifeSciencesOAuthStateSuffix is appended by OpenAI's Life Sciences onboarding
// redirect to the OAuth state parameter (codex-rs/login/src/server.rs:450-458).
const LifeSciencesOAuthStateSuffix = ".onboarding_entrypoint=life_sciences"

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
// parameter insertion order (authorization.rs:21-41, server.rs:664-680).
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
