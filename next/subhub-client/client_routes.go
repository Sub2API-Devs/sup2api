package subhubclient

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// SignedIn is the answer to a console call without a user or before Init, nil
// for any other.
func (c *Client) SignedIn(req *pluginv1.HTTPRequest) *pluginv1.HTTPResponse {
	switch {
	case req.GetCaller().GetUserId() <= 0:
		return pluginsdk.Unauthenticated()
	case c.Host() == nil:
		return notReady()
	}
	return nil
}

// ManagedHub is the connection for a route that manages the hub, which takes
// the management key; bad says what is missing.
func (c *Client) ManagedHub() (hubBaseURL, hubAPIKey string, bad *pluginv1.HTTPResponse) {
	base, key := c.Connection()
	name := c.cfg.Identity.HubDisplayName
	switch {
	case base == "":
		return "", "", c.notConfigured()
	case key == "":
		return "", "", pluginsdk.ErrorResponse(http.StatusBadRequest, "hub_key_not_configured", fmt.Sprintf(
			"enter the management key (%[2]s...) of %[1]s in the plugin settings first / 请先在插件设置中填写 %[1]s 的管理密钥（%[2]s...）", name, c.cfg.Identity.AdminKeyPrefix))
	}
	return base, key, nil
}

func (c *Client) notConfigured() *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadRequest, "hub_not_configured", fmt.Sprintf(
		"enter the %[1]s address in the plugin settings first / 请先在插件设置中填写 %[1]s 服务地址", c.cfg.Identity.HubDisplayName))
}

// HandleHubTest serves the connection test for the saved settings and those of
// the open form. The hub is told apart from another service by the answers
// isHealth and isOverview recognize (ConnectionTest).
func (c *Client) HandleHubTest(ctx context.Context, req *pluginv1.HTTPRequest, isHealth func(body []byte) bool, isOverview func(data json.RawMessage) bool) (*pluginv1.HTTPResponse, error) {
	return ConnectionTest{
		Identity: c.cfg.Identity, Host: c.Host, Saved: c.cfg.Connection, IsHealth: isHealth, IsAuthAnswer: isOverview,
	}.HandleTestConnection(ctx, req)
}

// KeyVerifyRequest is the body of the route HandleKeyVerify serves.
type KeyVerifyRequest struct {
	AccountAPIKey string `json:"account_api_key"`
	AccountID     int64  `json:"account_id,omitempty"` // a saved account the key is for
}

// HandleKeyVerify asks the hub which account a pasted key belongs to, at path
// (HubAccountSelfPath when empty), and answers what answer makes of it. It
// only reads: nothing is bound before the account is saved.
func (c *Client) HandleKeyVerify(ctx context.Context, req *pluginv1.HTTPRequest, path string, answer func(self AccountSelf, key string) any) (*pluginv1.HTTPResponse, error) {
	if bad := c.SignedIn(req); bad != nil {
		return bad, nil
	}
	var in KeyVerifyRequest
	if bad := decodeOptionalJSON(req, &in); bad != nil {
		return bad, nil
	}
	if in.AccountID > 0 {
		if denied := pluginsdk.RequireAccounts(ctx, c.Host(), req, manifest.AccountsUpdate, in.AccountID); denied != nil {
			return denied, nil
		}
	}
	id := c.cfg.Identity
	key := CleanSecret(in.AccountAPIKey)
	if key == "" {
		return pluginsdk.BadRequest("account_api_key", "required", fmt.Sprintf("enter the full %[1]s... key / 请填写完整的 %[1]s... 单号密钥", id.AccountKeyPrefix)), nil
	}
	if bad := id.checkAccountKey(key); bad != nil {
		return bad, nil
	}
	base, _ := c.Connection()
	if base == "" {
		return c.notConfigured(), nil
	}
	r, err := c.Send(ctx, Request{Method: http.MethodGet, URL: base + cmp.Or(path, HubAccountSelfPath), Bearer: key})
	if st := r.GetStatus(); err == nil && (st == http.StatusUnauthorized || st == http.StatusForbidden) {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_account_key", fmt.Sprintf(
			"%[1]s rejected the account key; copy a valid %[2]s... key from %[1]s / %[1]s 拒绝了该单号密钥，请从 %[1]s 复制有效的 %[2]s... 密钥", id.HubDisplayName, id.AccountKeyPrefix)), nil
	}
	if bad := MapHTTPFailure(id, r, err, key); bad != nil {
		return bad, nil
	}
	self := accountOf(r.GetBody())
	if self.RemoteAccountID <= 0 {
		return IncompleteAnswer(id), nil
	}
	return pluginsdk.DataResponse(answer(self, key)), nil
}

// checkAccountKey is the answer to an account key that cannot be one.
func (id Identity) checkAccountKey(key string) *pluginv1.HTTPResponse {
	switch {
	case !validSecret(key):
		return pluginsdk.BadRequest("account_api_key", "pattern", "account_api_key must not contain spaces or control characters / account_api_key 不能包含空格或控制字符")
	case id.AdminKeyPrefix != "" && strings.HasPrefix(key, id.AdminKeyPrefix):
		return pluginsdk.BadRequest("account_api_key", "wrong_key_kind", fmt.Sprintf(
			"account_api_key must not be a management key (%[1]s...) / account_api_key 不能填写管理密钥（%[1]s...）", id.AdminKeyPrefix))
	}
	return nil
}

// IncompleteAnswer is the answer of a route whose hub left out what it needs.
func IncompleteAnswer(id Identity) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadGateway, "upstream_error",
		fmt.Sprintf("the answer of %[1]s is incomplete / %[1]s 返回的信息不完整", id.HubDisplayName))
}
