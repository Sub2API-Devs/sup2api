package subhubclient

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// NormalizeBaseURL is the address of a hub as scheme://host[:port][/prefix], ""
// for an empty one. The prefix is where a reverse proxy serves the hub. An
// address without a scheme is https, or http for an IP address, localhost or
// an address with a port. Credentials, a query, a fragment and a path with ".."
// are refused.
func NormalizeBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !validSecret(s) {
		return "", errors.New("the service URL must not contain spaces or control characters / 服务地址不能包含空格或控制字符")
	}
	if !strings.Contains(s, "://") {
		s = defaultScheme(s) + s
	}
	u, err := url.Parse(s)
	if err != nil {
		// The error of url.Parse repeats the address, and a password in it.
		return "", errors.New("the service URL must be an http(s) URL or host:port / 服务地址必须是合法的 http(s) URL 或 主机:端口")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("the service URL must be http or https / 服务地址协议必须是 http 或 https")
	}
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("the service URL must be only scheme, host[:port] and an optional path prefix / 服务地址只能包含协议、主机[:端口]和可选的路径前缀，不能带查询参数、用户信息或片段")
	}
	if port := u.Port(); port != "" {
		if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
			return "", errors.New("the service URL port must be between 1 and 65535 / 服务地址端口必须在 1 到 65535 之间")
		}
	}
	// Path is decoded, so an escaped ".." is found as well.
	if slices.Contains(strings.Split(u.Path, "/"), "..") {
		return "", errors.New("the path of the service URL must not contain .. / 服务地址的路径不能包含 ..")
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

func defaultScheme(address string) string {
	host, _, _ := strings.Cut(address, "/")
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	_, err := netip.ParseAddr(host)
	if err == nil || strings.Contains(host, ":") || name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return "http://"
	}
	return "https://"
}

// validSecret reports whether s can be a key or an address: no space and
// nothing a header cannot carry.
func validSecret(s string) bool {
	return !strings.ContainsAny(s, " \t\r\n") && protocol.ValidHeader("authorization", s)
}

// Request is one JSON call to a hub.
type Request struct {
	Method  string
	URL     string
	Bearer  string
	Headers map[string]string
	Payload any // nil: no body
	// Background marks work nobody waits for.
	Background bool
}

// SendJSON sends r through the host. An exchange that failed on the way comes
// back with status 0 and a transport error.
func SendJSON(ctx context.Context, h pluginsdk.Host, r Request) (*pluginv1.ExecutionHTTPResponse, error) {
	headers := map[string]string{"Accept": "application/json"}
	for k, v := range r.Headers {
		if k != "" && v != "" {
			headers[k] = v
		}
	}
	if bearer := strings.TrimSpace(r.Bearer); bearer != "" {
		headers["Authorization"] = "Bearer " + bearer
	}
	var body []byte
	if r.Payload != nil {
		var err error
		if body, err = json.Marshal(r.Payload); err != nil {
			return nil, err
		}
		headers["Content-Type"] = "application/json"
	}
	return pluginsdk.SendPluginRequest(ctx, h, &pluginv1.SendPluginRequestRequest{
		Method: r.Method, Url: r.URL, Headers: headers, Body: body, Background: r.Background,
	})
}

func succeeded(r *pluginv1.ExecutionHTTPResponse) bool {
	return r.GetStatus() >= 200 && r.GetStatus() <= 299
}

// UnwrapData is the "data" object or array of a hub's answer, or the whole
// body without one; nil when the body is not JSON.
func UnwrapData(body []byte) json.RawMessage {
	if !json.Valid(body) {
		return nil
	}
	data := bytes.TrimSpace(parseObject(body)["data"])
	if len(data) > 0 && (data[0] == '{' || data[0] == '[') {
		return data
	}
	return body
}

// ExtractError is the code and message of a hub's failed answer.
func ExtractError(body []byte) (code, message string) {
	e := ParseStandardError(body)
	return e.Code, e.Message
}

// failureText is what a failed answer says: its message, else the start of
// its body. The console splits messages at " / ", so the JSON around one must
// not get in.
func failureText(body []byte, secrets ...string) string {
	_, msg := ExtractError(body)
	return snippet(cmp.Or(msg, string(body)), secrets...)
}

// DescribeFailure is one line about a call that did not succeed, for a
// warning in the console or a log.
func DescribeFailure(id Identity, r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) string {
	switch {
	case err != nil:
		return RedactSecrets(status.Convert(err).Message(), secrets...)
	case r.GetStatus() == 0:
		return fmt.Sprintf("cannot reach %[1]s / 无法连接 %[1]s: %[2]s", id.HubDisplayName, snippet(r.GetTransportError(), secrets...))
	}
	return fmt.Sprintf("%[1]s returned HTTP %[2]d / %[1]s 返回 HTTP %[2]d: %[3]s", id.HubDisplayName, r.GetStatus(), failureText(r.GetBody(), secrets...))
}

// MapHTTPFailure is the answer of a console route whose call to the hub did
// not succeed, nil when it did. A rejected key is a 400: a 401 would sign the
// administrator out.
func MapHTTPFailure(id Identity, r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) *pluginv1.HTTPResponse {
	if err == nil && succeeded(r) {
		return nil
	}
	if resp := unreachable(id, r, err, secrets...); resp != nil {
		return resp
	}
	st := int(r.GetStatus())
	code, msg := ExtractError(r.GetBody())
	if st < 400 || st > 499 {
		return pluginsdk.ErrorResponse(http.StatusBadGateway, cmp.Or(code, "upstream_error"), DescribeFailure(id, r, nil, secrets...))
	}
	msg = RedactSecrets(msg, secrets...)
	if st == http.StatusUnauthorized || st == http.StatusForbidden {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, cmp.Or(code, "hub_auth_rejected"),
			cmp.Or(msg, fmt.Sprintf("%[1]s rejected the key (HTTP %[2]d) / %[1]s 拒绝了密钥（HTTP %[2]d）", id.HubDisplayName, st)))
	}
	msg = cmp.Or(msg, fmt.Sprintf("%[1]s refused the request (HTTP %[2]d) / %[1]s 拒绝了请求（HTTP %[2]d）", id.HubDisplayName, st))
	if st != http.StatusNotFound && st != http.StatusConflict {
		st = http.StatusBadRequest
	}
	return pluginsdk.ErrorResponse(st, cmp.Or(code, "hub_rejected"), msg)
}

// unreachable answers for a call the hub never answered, nil when it did.
func unreachable(id Identity, r *pluginv1.ExecutionHTTPResponse, err error, secrets ...string) *pluginv1.HTTPResponse {
	if err == nil && r.GetStatus() != 0 {
		return nil
	}
	text := r.GetTransportError()
	if err != nil {
		text = status.Convert(err).Message()
	}
	switch {
	case strings.Contains(strings.ToLower(text), "private, loopback"):
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "ssrf_private_upstream_blocked", fmt.Sprintf(
			"Blocked by the private address guard: set SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true on every Sup2API node when %[1]s has a private, loopback or LAN address / 被内网地址防护拦截：若 %[1]s 部署在内网、局域网或本机，请在所有 Sup2API 节点设置环境变量 SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true", id.HubDisplayName))
	case IsUnsavedHostError(err):
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "hub_url_not_saved", fmt.Sprintf(
			"Save the plugin settings first so that Sup2API allows the new %[1]s address / 请先保存插件设置，使 Sup2API 放行新的 %[1]s 服务地址", id.HubDisplayName))
	case err != nil:
		return pluginsdk.Unavailable(fmt.Sprintf("cannot send the request to %[1]s / 无法向 %[1]s 发送请求: %[2]s", id.HubDisplayName, snippet(text, secrets...)))
	}
	return pluginsdk.ErrorResponse(http.StatusBadGateway, "hub_unreachable", DescribeFailure(id, r, nil, secrets...))
}

// IsUnsavedHostError reports whether the host refused a call because the
// hub's address is not in the saved plugin settings yet.
func IsUnsavedHostError(err error) bool {
	if status.Code(err) != codes.PermissionDenied {
		return false
	}
	msg := status.Convert(err).Message()
	return strings.Contains(msg, "ui.settings.upstreamFields") || strings.Contains(msg, "neither one of the manifest's externalServices")
}

// retryable reports whether a call may succeed when it is made again: the
// hub was not reached, is overloaded or failed.
func retryable(r *pluginv1.ExecutionHTTPResponse, err error) bool {
	if err != nil {
		code := status.Code(err)
		return code != codes.Unimplemented && code != codes.InvalidArgument
	}
	st := r.GetStatus()
	return st == 0 || st == http.StatusRequestTimeout || st == http.StatusTooManyRequests || st >= http.StatusInternalServerError
}
