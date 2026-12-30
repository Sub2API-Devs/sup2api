package subhubclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	pollLockTTL        = 50 * time.Second
	lockReleaseTimeout = 5 * time.Second
	upsertField        = "upsert_by_identity"
)

// AuthTarget is what every authorization route takes: the account it is for.
type AuthTarget struct {
	// AccountID is a saved account to authorize again. An account not saved
	// yet is named by the key its form already has.
	AccountID       int64  `json:"account_id,omitempty"`
	AccountAPIKey   string `json:"account_api_key,omitempty"`
	RemoteAccountID int64  `json:"remote_account_id,omitempty"`
	ClearProxy      bool   `json:"clear_proxy,omitempty"`

	// Refused: they would hand the proxy's password to the browser, or
	// authorize the account without its proxy.
	ProxyURL    string `json:"proxy_url,omitempty"`
	ProxyTicket string `json:"proxy_ticket,omitempty"`
}

// AuthFlow makes the calls of a hub that authorize an account, new or again.
type AuthFlow struct {
	Client *Client
	// RemoteIDFields are the names the hub takes its account id under
	// ("account_id" when empty).
	RemoteIDFields []string
	// ByID: the hub authorizes an account again by its id alone when its key
	// was replaced.
	ByID bool
	// Detached, when set, completes the call for a saved account the hub has
	// no account of (any more).
	Detached func(c *AuthCall)
}

// authDropped is what the hub no longer knows of the account to authorize
// again. Finishing an authorization has to leave out the same as its start.
type authDropped struct {
	All bool `json:"drop_reauth,omitempty"`
	Key bool `json:"drop_reauth_key,omitempty"`
}

// AuthCall is one call of an authorization route.
type AuthCall struct {
	Payload map[string]any
	Secrets []string          // kept out of error texts
	Account *pluginv1.Account // the saved account, nil without one

	flow          *AuthFlow
	base, hubKey  string
	proxyURL      string
	withoutProxy  bool
	dropped       authDropped
	key           string
	remoteID      int64
	remoteIDNames []string
}

// Begin prepares a call with payload: it resolves the proxy ticket and the
// account to authorize again. session is the one the call goes on with, the
// zero one for a call that starts something.
func (f *AuthFlow) Begin(ctx context.Context, req *pluginv1.HTTPRequest, in AuthTarget, payload map[string]any, session AuthSession) (*AuthCall, *pluginv1.HTTPResponse) {
	if bad := f.Client.SignedIn(req); bad != nil {
		return nil, bad
	}
	base, hubKey, bad := f.Client.ManagedHub()
	if bad != nil {
		return nil, bad
	}
	if strings.TrimSpace(in.ProxyURL) != "" || strings.TrimSpace(in.ProxyTicket) != "" {
		return nil, pluginsdk.ErrorResponse(http.StatusBadRequest, "proxy_ticket_required",
			"send the proxy as a ticket in the X-Sub2API-Proxy-Ticket header, not in the body / 请通过请求头 X-Sub2API-Proxy-Ticket 传递代理票据，不能在请求体中传入代理")
	}
	c := &AuthCall{Payload: payload, flow: f, base: base, hubKey: hubKey, remoteIDNames: f.RemoteIDFields}
	if len(c.remoteIDNames) == 0 {
		c.remoteIDNames = []string{"account_id"}
	}
	_ = json.Unmarshal(session.Data, &c.dropped)
	if bad := c.target(ctx, req, in); bad != nil {
		return nil, bad
	}
	if c.proxyURL, bad = ResolveProxyTicket(ctx, req); bad != nil {
		return nil, bad
	}
	c.withoutProxy = in.ClearProxy || strings.TrimSpace(pluginsdk.Header(req, HeaderProxyTicket)) != ""
	c.Secrets = append(c.Secrets, hubKey, c.proxyURL, c.key)
	c.fill()
	return c, nil
}

// target finds the hub's account to authorize again: the one a submitted key
// belongs to, else the saved account's. An id alone proves nothing.
func (c *AuthCall) target(ctx context.Context, req *pluginv1.HTTPRequest, in AuthTarget) *pluginv1.HTTPResponse {
	client := c.flow.Client
	if in.AccountID > 0 {
		acc, bad := client.FetchAccount(ctx, req, manifest.AccountsUpdate, in.AccountID)
		if bad != nil {
			return bad
		}
		c.Account = acc
	}
	c.key = CleanSecret(in.AccountAPIKey)
	if c.key == "" && c.Account != nil {
		ref := client.accountRef(c.Account)
		c.key, c.remoteID = ref.AccountAPIKey, ref.RemoteAccountID
		if c.remoteID <= 0 && c.flow.ByID {
			c.remoteID = client.LoadBindings(ctx, []int64{in.AccountID})[in.AccountID].RemoteAccountID
		}
	}
	if bad := client.cfg.Identity.checkAccountKey(c.key); c.key != "" && bad != nil {
		return bad
	}
	idAlone := c.Account == nil && in.RemoteAccountID > 0 || !c.flow.ByID && max(c.remoteID, in.RemoteAccountID) > 0
	if c.key == "" && idAlone {
		return pluginsdk.ErrorResponse(http.StatusForbidden, CodeAccountKeyRequired, fmt.Sprintf(
			"the account key is needed to authorize an account of %[1]s again / 重新授权 %[1]s 账号需要提供其单号密钥", client.cfg.Identity.HubDisplayName))
	}
	return nil
}

// fill writes the target and the proxy into the payload.
func (c *AuthCall) fill() {
	for _, k := range append([]string{"account_api_key", "proxy_url", "clear_proxy"}, c.remoteIDNames...) {
		delete(c.Payload, k)
	}
	key, id := c.key, c.remoteID
	if c.dropped.Key || c.dropped.All {
		key = ""
	}
	if c.dropped.All {
		id = 0
	}
	if key != "" {
		c.Payload["account_api_key"] = key
	}
	if id > 0 {
		for _, name := range c.remoteIDNames {
			c.Payload[name] = id
		}
	}
	if key == "" && id <= 0 && c.Account != nil && c.flow.Detached != nil {
		c.flow.Detached(c)
	}
	switch {
	case c.proxyURL != "":
		c.Payload["proxy_url"] = c.proxyURL
	case c.withoutProxy && (key != "" || id > 0 || c.Payload[upsertField] == true):
		// The hub's account may still have the proxy of an earlier
		// authorization. A new one has none.
		c.Payload["clear_proxy"] = true
	}
}

// Post sends the call to path. When the hub no longer has the account to
// authorize again it is sent once more by the account's id, where the hub
// takes that, and at last for a new account.
func (c *AuthCall) Post(ctx context.Context, path string) (*pluginv1.ExecutionHTTPResponse, *pluginv1.HTTPResponse) {
	r, err := c.send(ctx, path)
	for err == nil && isAccountGone(r) && c.dropNext() {
		r, err = c.send(ctx, path)
	}
	if bad := MapHTTPFailure(c.flow.Client.cfg.Identity, r, err, c.Secrets...); bad != nil {
		return nil, bad
	}
	c.noteProxy(ctx, r)
	return r, nil
}

func (c *AuthCall) send(ctx context.Context, path string) (*pluginv1.ExecutionHTTPResponse, error) {
	return c.flow.Client.Send(ctx, Request{Method: http.MethodPost, URL: c.base + path, Bearer: c.hubKey, Payload: c.Payload})
}

// dropNext leaves out the next part of the target the hub does not know, false
// when nothing is left of it.
func (c *AuthCall) dropNext() bool {
	hasKey := c.key != "" && !c.dropped.Key
	switch {
	case c.dropped.All || c.key == "" && c.remoteID <= 0:
		return false
	case hasKey && c.remoteID > 0 && c.flow.ByID:
		c.dropped.Key = true
	default:
		c.dropped = authDropped{All: true}
	}
	c.fill()
	return true
}

func isAccountGone(r *pluginv1.ExecutionHTTPResponse) bool {
	if r.GetStatus() != http.StatusNotFound {
		return false
	}
	code, _ := ExtractError(r.GetBody())
	return slices.Contains([]string{CodeAccountNotFound, "not_found"}, code)
}

// SaveSession keeps the session the hub started for c, for whoever made req.
func (c *AuthCall) SaveSession(ctx context.Context, req *pluginv1.HTTPRequest, flow, sessionID string, ttl time.Duration) *pluginv1.HTTPResponse {
	data, _ := json.Marshal(c.dropped)
	return AuthSessionErrorResponse(c.flow.Client.Sessions.Save(ctx, AuthSession{
		Flow: flow, SessionID: sessionID, UserID: req.GetCaller().GetUserId(), AccountID: c.Account.GetId(), Data: data,
	}, ttl))
}

// Session finds the session a call goes on with, when its caller started it for
// the same account.
func (f *AuthFlow) Session(ctx context.Context, req *pluginv1.HTTPRequest, flow, sessionID string, accountID int64) (AuthSession, *pluginv1.HTTPResponse) {
	if bad := f.Client.SignedIn(req); bad != nil {
		return AuthSession{}, bad
	}
	if strings.TrimSpace(sessionID) == "" {
		return AuthSession{}, pluginsdk.BadRequest("session_id", "required", "session_id is required / 缺少 session_id")
	}
	s, err := f.Client.Sessions.Verify(ctx, flow, sessionID, req.GetCaller().GetUserId(), accountID)
	return s, AuthSessionErrorResponse(err)
}

// End forgets a session that is done.
func (f *AuthFlow) End(ctx context.Context, s AuthSession) {
	if err := f.Client.Sessions.Delete(ctx, s.Flow, s.SessionID); err != nil {
		f.Client.Log().WarnContext(ctx, "delete the authorization session", "flow", s.Flow, "error", err.Error())
	}
}

// PollLockName is the cluster lock of a device code session.
func PollLockName(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "device_poll:" + hex.EncodeToString(sum[:16])
}

// Poll asks the hub once whether the device code of a session was used. One
// poll of a session runs at a time in the whole cluster: the hub gives out the
// finished account once. pending is true when another one runs, and while the
// hub is away: the user may have approved already, so that must not end the
// flow.
func (c *AuthCall) Poll(ctx context.Context, path, sessionID string) (r *pluginv1.ExecutionHTTPResponse, pending bool, bad *pluginv1.HTTPResponse) {
	lock, ok, err := c.flow.Client.Host().Locks().TryAcquire(ctx, PollLockName(sessionID), pollLockTTL)
	if err != nil {
		return nil, false, pluginsdk.Unavailable("cannot lock the session / 锁定会话失败: " + status.Convert(err).Message())
	}
	if !ok {
		return nil, true, nil
	}
	defer c.flow.Client.Release(ctx, lock)
	r, bad = c.Post(ctx, path)
	if st := bad.GetStatus(); st == http.StatusBadGateway || st == http.StatusServiceUnavailable {
		return nil, true, nil
	}
	return r, false, bad
}

// Release releases a lock, also for a caller that is gone.
func (c *Client) Release(ctx context.Context, l *pluginsdk.Lock) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
	defer cancel()
	if err := l.Release(ctx); err != nil {
		c.Log().WarnContext(ctx, "release a lock", "lock", l.Name(), "error", err.Error())
	}
}
