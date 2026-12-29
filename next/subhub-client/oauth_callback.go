package subhubclient

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// OAuthCallback is the address an authorization sent the browser back to.
type OAuthCallback struct {
	Code             string
	State            string
	Error            string
	ErrorDescription string
}

var errNoOAuthCode = errors.New("the callback address has no code: paste the whole address of the page the browser ended on / 回调网址中没有 code：请粘贴浏览器最后停留页面的完整地址")

// ParseOAuthCallback reads a pasted callback address, or its query or fragment
// alone. The code by itself is not enough: the state that belongs to it proves
// which authorization it answers. Without a code and an error of the
// authorization server it fails.
func ParseOAuthCallback(raw string) (OAuthCallback, error) {
	s := strings.ReplaceAll(strings.Trim(raw, "\"'<>` \t\r\n"), "&amp;", "&")
	if s == "" {
		return OAuthCallback{}, errors.New("the callback address is empty / 回调网址为空")
	}
	s, fragment, _ := strings.Cut(s, "#")
	_, query, found := strings.Cut(s, "?")
	if !found && !strings.Contains(s, "://") && strings.Contains(s, "=") {
		query = s
	}
	v, err := url.ParseQuery(query)
	if err != nil {
		// Its error repeats the address, and the code in it.
		return OAuthCallback{}, errors.New("cannot read the callback address / 无法解析回调网址")
	}
	if v.Get("code") == "" && v.Get("error") == "" {
		if fv, err := url.ParseQuery(fragment); err == nil && fragment != "" {
			v = fv
		}
	}
	cb := OAuthCallback{
		Code: strings.TrimSpace(v.Get("code")), State: strings.TrimSpace(v.Get("state")),
		Error: strings.TrimSpace(v.Get("error")), ErrorDescription: strings.TrimSpace(v.Get("error_description")),
	}
	if cb.Code == "" && cb.Error == "" {
		return cb, errNoOAuthCode
	}
	return cb, nil
}

// Refusal is the answer of a console route for an authorization that failed or
// was denied, nil for any other.
func (cb OAuthCallback) Refusal() *pluginv1.HTTPResponse {
	if cb.Error == "" {
		return nil
	}
	detail := RedactSecrets(strings.TrimSuffix(cb.Error+": "+cb.ErrorDescription, ": "), cb.Code)
	if cb.Error == "access_denied" {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "access_denied", "the authorization was denied / 授权被拒绝 ("+detail+")")
	}
	return pluginsdk.ErrorResponse(http.StatusBadRequest, "authorization_failed", "the authorization failed / 授权失败 ("+detail+")")
}
