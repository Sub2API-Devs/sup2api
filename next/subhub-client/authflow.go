package subhubclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// KVAuthSessionNamespace holds the pending authorizations.
const KVAuthSessionNamespace = "auth_session"

// Lifetimes of the usual flows' sessions.
const (
	OAuthSessionTTL  = 30 * time.Minute
	DeviceSessionTTL = 15 * time.Minute
)

var (
	// ErrAuthSessionExpired: there is no such session (any more).
	ErrAuthSessionExpired = errors.New("the authorization session expired or does not exist; start again / 授权会话不存在或已过期，请重新发起授权")
	// ErrAuthSessionForeign: the session is another user's or for another
	// account.
	ErrAuthSessionForeign = errors.New("the authorization session does not belong to this caller or account / 该授权会话不属于当前操作人或目标账号")
)

// AuthSession ties a pending OAuth or device code authorization of a hub to
// the console user who started it and the account it is for. The session id
// is a bearer secret of the hub: a route that takes one must check it here, or
// one administrator could finish another's authorization.
type AuthSession struct {
	Flow      string `json:"-"` // e.g. "oauth", "device"
	SessionID string `json:"-"`
	UserID    int64  `json:"caller_user_id"`
	AccountID int64  `json:"account_id"` // 0: an account not saved yet
	// Data is what the platform needs to finish the flow.
	Data json.RawMessage `json:"data,omitempty"`
}

// The id itself is not stored.
func (s AuthSession) kvKey() string { return s.Flow + ":" + NormalizeKeyHash(s.SessionID) }

func (s AuthSession) valid() bool {
	return s.Flow != "" && strings.TrimSpace(s.SessionID) != "" && s.UserID > 0
}

// AuthSessionStore keeps the sessions in Host.KV, so that any node can finish
// what another started.
type AuthSessionStore struct {
	host HostFunc
}

// NewAuthSessionStore returns the store of the plugin's sessions.
func NewAuthSessionStore(host HostFunc) *AuthSessionStore { return &AuthSessionStore{host: host} }

// Save keeps a session the hub has just started for ttl.
func (a *AuthSessionStore) Save(ctx context.Context, s AuthSession, ttl time.Duration) error {
	if !s.valid() || ttl < time.Second {
		return errors.New("subhubclient: an authorization session needs a flow, an id, a user and a lifetime")
	}
	s.AccountID = max(s.AccountID, 0)
	kv, err := a.host.kv()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return kv.Set(ctx, KVAuthSessionNamespace, s.kvKey(), raw, ttl)
}

// Verify returns the session of flow with sessionID when userID started it for
// accountID, else ErrAuthSessionExpired or ErrAuthSessionForeign.
func (a *AuthSessionStore) Verify(ctx context.Context, flow, sessionID string, userID, accountID int64) (AuthSession, error) {
	want := AuthSession{Flow: flow, SessionID: sessionID, UserID: userID, AccountID: max(accountID, 0)}
	if !want.valid() {
		return AuthSession{}, ErrAuthSessionExpired
	}
	kv, err := a.host.kv()
	if err != nil {
		return AuthSession{}, err
	}
	raw, found, err := kv.Get(ctx, KVAuthSessionNamespace, want.kvKey())
	if err != nil {
		return AuthSession{}, err
	}
	got := AuthSession{Flow: flow, SessionID: sessionID}
	if !found || json.Unmarshal(raw, &got) != nil || !got.valid() {
		return AuthSession{}, ErrAuthSessionExpired
	}
	if got.UserID != want.UserID || got.AccountID != want.AccountID {
		return AuthSession{}, ErrAuthSessionForeign
	}
	return got, nil
}

// Delete ends a session, once its authorization is finished.
func (a *AuthSessionStore) Delete(ctx context.Context, flow, sessionID string) error {
	kv, err := a.host.kv()
	if err != nil {
		return err
	}
	return kv.Delete(ctx, KVAuthSessionNamespace, AuthSession{Flow: flow, SessionID: sessionID}.kvKey())
}

// AuthSessionErrorResponse is the answer of a console route for an error of
// Save or Verify, nil for none.
func AuthSessionErrorResponse(err error) *pluginv1.HTTPResponse {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrAuthSessionExpired):
		return pluginsdk.ErrorResponse(http.StatusNotFound, "session_expired", err.Error())
	case errors.Is(err, ErrAuthSessionForeign):
		return pluginsdk.ErrorResponse(http.StatusForbidden, "forbidden", err.Error())
	}
	return pluginsdk.Unavailable("the authorization session is unavailable / 授权会话暂时不可用: " + status.Convert(err).Message())
}

// ResolveProxyTicket opens the proxy ticket of a console route call (its
// HeaderProxyTicket) and returns the proxy's URL, "" for a direct connection
// or without a ticket. bad is the answer to a ticket that cannot be used. ctx
// must be the call's own.
func ResolveProxyTicket(ctx context.Context, req *pluginv1.HTTPRequest) (proxyURL string, bad *pluginv1.HTTPResponse) {
	ticket := strings.TrimSpace(pluginsdk.Header(req, HeaderProxyTicket))
	if ticket == "" {
		return "", nil
	}
	proxy, err := pluginsdk.ResolveProxyTicket(ctx, ticket)
	if err != nil {
		msg := status.Convert(err).Message()
		switch status.Code(err) {
		case codes.InvalidArgument, codes.NotFound, codes.PermissionDenied:
			return "", pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_proxy_ticket", "invalid proxy ticket / 代理票据无效: "+msg)
		}
		return "", pluginsdk.Unavailable("resolve the proxy ticket / 解析代理票据失败: " + msg)
	}
	proxyURL = FormatAccountProxyURL(proxy)
	if proxy != nil && proxyURL == "" {
		// Going on would authorize the account without its proxy.
		return "", pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_proxy_ticket", "the proxy of the ticket is incomplete / 代理票据中的代理信息不完整")
	}
	return proxyURL, nil
}
