package subhubclient

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const accountStatusAutoDisabled = "auto_disabled"

// credentialReasons are the blocks new credentials lift. A used-up quota is
// not one: it may be the same upstream account.
var credentialReasons = []string{ReasonAuthRejected, ReasonCredentialRejected, ReasonAccountBanned, ReasonVerificationRequired}

// ClientConfig is what one plugin's Client differs in.
type ClientConfig struct {
	Identity Identity
	// Connection returns the hub's address and management key of the saved
	// plugin settings, "" when not configured.
	Connection func() (hubBaseURL, hubAPIKey string)
	// KnownType reports whether an account type is the plugin's.
	KnownType func(accountType string) bool
	Now       func() time.Time // time.Now when nil

	// AccountRef, when set, reads credentials that may have an older form.
	AccountRef func(acc *pluginv1.Account) AccountRef
	// CustomClassifier is Classifier's.
	CustomClassifier func(ctx context.Context, in *pluginv1.ClassifyErrorRequest, parsed StandardError, now time.Time) (*pluginv1.ClassifyErrorResponse, bool)
	// CredentialReasons are further reasons of disables, as they start, that
	// new credentials lift.
	CredentialReasons []string
	// AfterEvent, when set, runs after each account event passed on, for
	// the caches of the platform.
	AfterEvent func(ctx context.Context, e AccountEvent)
}

// Client is one plugin's side of its hub: the stores, the sync of accounts and
// the verdicts, wired to each other. It is built before the host is known
// (SetHost) and is safe for concurrent use.
type Client struct {
	Bindings   *BindingStore
	Sessions   *AuthSessionStore
	Gate       *ModelGate
	Issues     *AccountIssueStore
	Syncer     *Syncer
	Classifier *Classifier

	cfg  ClientConfig
	host atomic.Pointer[pluginsdk.Host]
}

// NewClient returns the wired client of a plugin.
func NewClient(cfg ClientConfig) *Client {
	c := &Client{cfg: cfg}
	c.Bindings = NewBindingStore(c.Host)
	c.Sessions = NewAuthSessionStore(c.Host)
	c.Issues = NewAccountIssueStore(c.Host, "")
	c.Gate = NewModelGate(c.Host, "")
	c.Gate.Issues = c.Issues
	c.Syncer = &Syncer{
		Identity: cfg.Identity, Host: c.Host, Bindings: c.Bindings, Issues: c.Issues,
		Connection: cfg.Connection, AccountRef: cfg.AccountRef, AfterEvent: c.afterEvent,
	}
	c.Classifier = &Classifier{Identity: cfg.Identity, ModelGate: c.Gate, Issues: c.Issues, CustomClassifier: cfg.CustomClassifier}
	return c
}

// SetHost binds the host, in the plugin's Init.
func (c *Client) SetHost(h pluginsdk.Host) { c.host.Store(&h) }

// Host is the bound host, nil before Init.
func (c *Client) Host() pluginsdk.Host {
	if h := c.host.Load(); h != nil {
		return *h
	}
	return nil
}

// Log is the host's logger; before Init it discards.
func (c *Client) Log() *slog.Logger {
	if h := c.Host(); h != nil && h.Logger() != nil {
		return h.Logger()
	}
	return slog.New(slog.DiscardHandler)
}

func (c *Client) now() time.Time {
	if c.cfg.Now != nil {
		return c.cfg.Now()
	}
	return time.Now()
}

// Connection is the hub's normalized address and its management key, "" for
// what is not configured.
func (c *Client) Connection() (hubBaseURL, hubAPIKey string) { return c.Syncer.connection() }

// Send sends one JSON call.
func (c *Client) Send(ctx context.Context, r Request) (*pluginv1.ExecutionHTTPResponse, error) {
	return SendJSON(ctx, c.Host(), r)
}

// OnEvents answers PlatformService.OnEvents: what the core owns of an account
// goes to the hub in the order it changed. When only some of the events could
// be passed on it answers those: with an error the core would deliver them
// again.
func (c *Client) OnEvents(ctx context.Context, events []*pluginv1.Event) (*pluginv1.OnEventsResponse, error) {
	acked, err := c.Syncer.ProcessEvents(ctx, events)
	return c.EventsAnswer(ctx, acked, err)
}

// EventsAnswer is the answer of OnEvents after ProcessEvents.
func (c *Client) EventsAnswer(ctx context.Context, acked int64, err error) (*pluginv1.OnEventsResponse, error) {
	if err == nil {
		return &pluginv1.OnEventsResponse{AckedThroughId: acked}, nil
	}
	_, key := c.Connection()
	msg := RedactSecrets(err.Error(), key)
	if acked == 0 {
		return nil, errors.New(msg)
	}
	c.Log().WarnContext(ctx, "an account event waits for the hub", "acked_through_id", acked, "error", msg)
	return &pluginv1.OnEventsResponse{AckedThroughId: acked}, nil
}

func (c *Client) afterEvent(ctx context.Context, e AccountEvent) {
	deleted := e.Type == EventAccountDeleted
	rebound := e.Type == EventAccountUpdated && e.Changed("credentials")
	switch {
	case deleted:
		c.ForgetUpstream(ctx, e.AccountID)
		c.warn(ctx, "delete the account issue", e.AccountID, c.Issues.DeleteIssue(ctx, e.AccountID))
	case rebound:
		c.ForgetUpstream(ctx, e.AccountID)
	case e.Changed("proxy", "proxy_id"):
		c.Classifier.ForgetAccount(e.AccountID)
	}
	if c.cfg.AfterEvent != nil {
		c.cfg.AfterEvent(ctx, e)
	}
	if rebound {
		c.LiftCredentialBlocks(ctx, e.AccountID)
	}
}

// ForgetUpstream forgets what was known of the upstream account behind an
// account that was authorized anew: its model cooldowns, its ban or
// verification and how often it failed. A proxy the hub refused stays
// refused.
func (c *Client) ForgetUpstream(ctx context.Context, accountID int64) {
	c.Classifier.ForgetAccount(accountID)
	c.warn(ctx, "clear the model cooldowns", accountID, c.Gate.ClearAccount(ctx, accountID))
	c.warn(ctx, "clear the account issue", accountID, c.Issues.DeleteUpstreamIssue(ctx, accountID))
}

// LiftCredentialBlocks puts an account back into use that was disabled for
// what its former credentials ran into.
func (c *Client) LiftCredentialBlocks(ctx context.Context, accountID int64) {
	h := c.Host()
	if h == nil {
		return
	}
	acc, err := h.Account(ctx, accountID)
	if err != nil {
		c.warn(ctx, "read the account", accountID, err)
		return
	}
	if acc.GetProperties().GetStatus() != accountStatusAutoDisabled {
		return
	}
	for _, reason := range append(credentialReasons[:len(credentialReasons):len(credentialReasons)], c.cfg.CredentialReasons...) {
		_, err := pluginsdk.SetAccountAutomaticState(ctx, h, &pluginv1.SetAccountAutomaticStateRequest{
			AccountId: accountID,
			State:     &pluginv1.AccountAutomaticState{Action: pluginv1.AccountAutomaticState_ACTION_CLEAR, ClearReasonPrefix: reason},
		})
		if err != nil {
			c.warn(ctx, "enable the account after new credentials", accountID, err)
			return
		}
	}
}

// StoreBinding is Bindings.Store for a caller that can do without it: every
// later answer of the hub about the account writes the binding again.
func (c *Client) StoreBinding(ctx context.Context, accountID, remoteID int64, accountKey string) {
	_, err := c.Bindings.Store(ctx, accountID, remoteID, accountKey)
	c.warn(ctx, "store the hub binding", accountID, err)
}

// LoadBindings is Bindings.LoadMany with a failure logged.
func (c *Client) LoadBindings(ctx context.Context, accountIDs []int64) map[int64]HubBinding {
	out, err := c.Bindings.LoadMany(ctx, accountIDs)
	if err != nil {
		c.Log().WarnContext(ctx, "read the hub bindings", "accounts", len(accountIDs), "error", err.Error())
	}
	return out
}

func (c *Client) warn(ctx context.Context, what string, accountID int64, err error) {
	if err != nil {
		c.Log().WarnContext(ctx, what, "account_id", accountID, "error", err.Error())
	}
}

// CheckProxy is asked before a request of the core is built. While the hub
// refuses the account's proxy, the error ends the execution without anything
// sent: the request goes on to another account and this one is disabled.
func (c *Client) CheckProxy(ctx context.Context, in *pluginv1.ExecuteRequest) error {
	id := in.GetAccount().GetId()
	issue, refused := c.Issues.ProxyRejected(ctx, []int64{id})[id]
	if !refused {
		return nil
	}
	body := func(message string) []byte {
		raw, _ := json.Marshal(map[string]any{"error": map[string]string{"code": CodeProxySyncRejected, "type": "server_error", "message": message}})
		return raw
	}
	verdict := c.Classifier.Classify(ctx, &pluginv1.ClassifyErrorRequest{
		Account: in.GetAccount(), Meta: in.GetMeta(), Status: http.StatusServiceUnavailable,
		BodyPrefix: body(strings.TrimPrefix(issue.Message, ReasonProxySyncRejected+": ")),
	}, c.now())
	return pluginsdk.ClassifiedWithAnswer(verdict, http.StatusServiceUnavailable, body(accountUnavailableMessage))
}

// FetchAccount reads an account of the plugin for a console route, once the
// caller may do action to it. A host that cannot tell refuses.
func (c *Client) FetchAccount(ctx context.Context, req *pluginv1.HTTPRequest, action string, accountID int64) (*pluginv1.Account, *pluginv1.HTTPResponse) {
	if bad := c.SignedIn(req); bad != nil {
		return nil, bad
	}
	if accountID <= 0 {
		return nil, pluginsdk.BadRequest("account_id", "required", "account_id is required / 缺少 account_id")
	}
	if denied := pluginsdk.RequireAccounts(ctx, c.Host(), req, action, accountID); denied != nil {
		return nil, denied
	}
	acc, err := c.Host().Account(ctx, accountID)
	switch {
	case status.Code(err) == codes.NotFound || err == nil && c.cfg.KnownType != nil && !c.cfg.KnownType(acc.GetType()):
		return nil, pluginsdk.ErrorResponse(http.StatusNotFound, CodeAccountNotFound, "the plugin has no such account / 找不到该插件的账号")
	case err != nil:
		return nil, pluginsdk.Unavailable("cannot read the account / 读取账号失败: " + status.Convert(err).Message())
	}
	return acc, nil
}

func (c *Client) accountRef(acc *pluginv1.Account) AccountRef { return c.Syncer.accountRef(acc) }

// RemoteAccount reads the hub's account an account is bound to: by its id with
// the management key, else, or when the hub does not know the id, by the
// account's key. asked is false when it has neither.
func (c *Client) RemoteAccount(ctx context.Context, acc *pluginv1.Account) (r *pluginv1.ExecutionHTTPResponse, asked bool, err error) {
	ref, bound := c.accountRef(acc), c.LoadBindings(ctx, []int64{acc.GetId()})[acc.GetId()]
	base, adminKey := c.Connection()
	id := cmp.Or(ref.RemoteAccountID, bound.RemoteAccountID)
	byID := id > 0 && adminKey != ""
	if base == "" || !byID && ref.AccountAPIKey == "" {
		return nil, false, nil
	}
	if byID {
		r, err = c.Send(ctx, Request{
			Method: http.MethodGet, URL: base + HubAccountsPrefix + strconv.FormatInt(id, 10), Bearer: adminKey,
			Headers: VerifyKeyHashHeaders(c.cfg.Identity, ref.AccountAPIKey, bound.KeyHash),
		})
		if err != nil || r.GetStatus() != http.StatusNotFound || ref.AccountAPIKey == "" {
			return r, true, err
		}
	}
	r, err = c.Send(ctx, Request{Method: http.MethodGet, URL: base + HubAccountInfoPath, Bearer: ref.AccountAPIKey})
	return r, true, err
}
