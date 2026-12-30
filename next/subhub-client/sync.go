package subhubclient

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The account events of the core a hub is told about.
const (
	EventAccountCreated = "account.created"
	EventAccountUpdated = "account.updated"
	EventAccountDeleted = "account.deleted"
)

// codeAccountKeyMismatch: the hub's account has another key by now.
const codeAccountKeyMismatch = "account_key_mismatch"

// AccountEvent is one account event of the core.
type AccountEvent struct {
	ID        int64
	Type      string
	AccountID int64
	// ChangedFields are the fields an update changed, lower-cased; the
	// core's own token renewals name none.
	ChangedFields []string
}

// Changed reports whether the event changed one of fields.
func (e AccountEvent) Changed(fields ...string) bool {
	return slices.ContainsFunc(fields, func(f string) bool { return slices.Contains(e.ChangedFields, f) })
}

// DecodeAccountEvent reads an event of the core, false when it is not about an
// account of the plugin.
func DecodeAccountEvent(id Identity, ev *pluginv1.Event) (AccountEvent, bool) {
	var p struct {
		PluginKey     string   `json:"plugin_key"`
		AccountID     int64    `json:"account_id"`
		ChangedFields []string `json:"changed_fields"`
	}
	if json.Unmarshal([]byte(ev.GetPayloadJson()), &p) != nil || p.AccountID <= 0 || p.PluginKey != "" && p.PluginKey != id.PluginKey {
		return AccountEvent{}, false
	}
	e := AccountEvent{ID: ev.GetId(), Type: ev.GetType(), AccountID: p.AccountID}
	for _, f := range p.ChangedFields {
		e.ChangedFields = append(e.ChangedFields, strings.ToLower(strings.TrimSpace(f)))
	}
	return e, true
}

// AccountRef are the credentials a thin plugin keeps of an account.
type AccountRef struct {
	AccountAPIKey   string `json:"account_api_key"`
	RemoteAccountID int64  `json:"remote_account_id"`
}

// Syncer passes on to the hub what the core owns of an account: its name and
// proxy, as they change, and its deletion. Whether an account is in use is the
// core's alone: the status is never sent.
type Syncer struct {
	Identity Identity
	Host     HostFunc
	Bindings *BindingStore
	// Connection returns the hub's address and management key of the plugin
	// settings, "" when not configured.
	Connection func() (hubBaseURL, hubAPIKey string)
	// AfterEvent, when set, runs after each event passed on, for the caches
	// of one platform.
	AfterEvent func(ctx context.Context, e AccountEvent)
	// AccountRef, when set, reads the credentials of an account that may
	// have them in an older form.
	AccountRef func(acc *pluginv1.Account) AccountRef
	// Issues, when set, takes an account whose proxy the hub refuses out of
	// use until one is accepted: see AccountIssueStore.ProxyRejected.
	Issues *AccountIssueStore
}

// ProcessEvents passes events on in order and returns the id of the last one
// done. It stops at the first the hub could not take for now: with the error
// the core delivers it, and the ones after it, again.
func (s *Syncer) ProcessEvents(ctx context.Context, events []*pluginv1.Event) (acked int64, err error) {
	for _, ev := range events {
		if e, ok := DecodeAccountEvent(s.Identity, ev); ok {
			if err := s.HandleEvent(ctx, e); err != nil {
				return acked, err
			}
		}
		acked = max(acked, ev.GetId())
	}
	return acked, nil
}

// HandleEvent passes one event on. An error means: try again.
func (s *Syncer) HandleEvent(ctx context.Context, e AccountEvent) error {
	var err error
	switch e.Type {
	case EventAccountCreated, EventAccountUpdated:
		err = s.syncAccount(ctx, e)
	case EventAccountDeleted:
		err = s.deleteAccount(ctx, e.AccountID)
	default:
		return nil
	}
	if err == nil && s.AfterEvent != nil {
		s.AfterEvent(ctx, e)
	}
	return err
}

func (s *Syncer) connection() (base, key string) {
	if s.Connection == nil {
		return "", ""
	}
	base, key = s.Connection()
	base, err := NormalizeBaseURL(base)
	if err != nil {
		return "", ""
	}
	return base, CleanSecret(key)
}

func (s *Syncer) syncAccount(ctx context.Context, e AccountEvent) error {
	h := s.Host.host()
	created := e.Type == EventAccountCreated
	if h == nil || !created && !e.Changed("name", "proxy", "proxy_id", "proxy_url", "credentials") {
		return nil
	}
	acc, err := h.Account(ctx, e.AccountID)
	if c := status.Code(err); c == codes.NotFound || c == codes.Unimplemented {
		return nil // deleted since
	}
	if err != nil {
		return err
	}
	ref := s.accountRef(acc)
	binding, err := s.Bindings.Store(ctx, e.AccountID, ref.RemoteAccountID, ref.AccountAPIKey)
	if err != nil {
		return err
	}
	if !binding.known() {
		if binding, _, err = s.Bindings.Load(ctx, e.AccountID); err != nil {
			return err
		}
	}
	patch := s.accountPatch(ctx, acc, e)
	dropped, err := s.dropAuthProxy(ctx, acc, e, ref.AccountAPIKey, patch)
	if err != nil {
		return err
	}
	base, adminKey := s.connection()
	if len(patch) == 0 || base == "" {
		return nil
	}
	res, err := s.patchAccount(ctx, h, base, adminKey, ref.AccountAPIKey, binding, patch)
	if err != nil {
		return err
	}
	if err := s.settleProxy(ctx, e.AccountID, patch, res); err != nil {
		return err
	}
	if dropped && res.taken {
		s.forgetAuthProxy(ctx, e.AccountID, ref.AccountAPIKey)
	}
	_, err = s.Bindings.Store(ctx, e.AccountID, res.remoteID, ref.AccountAPIKey)
	return err
}

func (s *Syncer) accountRef(acc *pluginv1.Account) AccountRef {
	var ref AccountRef
	if s.AccountRef != nil {
		ref = s.AccountRef(acc)
	} else {
		_ = json.Unmarshal([]byte(acc.GetCredentialsJson()), &ref)
	}
	ref.AccountAPIKey = CleanSecret(ref.AccountAPIKey)
	return ref
}

// accountPatch is what the event changed of the fields the core owns. New
// credentials may name another account of the hub, which knows neither the name
// nor the proxy yet: it gets both. They cannot be compared with the binding for
// that, which other calls may have moved on before the event came. While the hub
// refuses the account's proxy any save sends the proxy again: once the hub is
// put right, saving the account is how the administrator has it retried, and
// the core names no proxy field then.
func (s *Syncer) accountPatch(ctx context.Context, acc *pluginv1.Account, e AccountEvent) map[string]any {
	bound := e.Type == EventAccountCreated || e.Changed("credentials")
	proxyChanged := e.Changed("proxy", "proxy_id") || s.proxyRejected(ctx, e.AccountID)
	patch := map[string]any{}
	if name := strings.TrimSpace(acc.GetName()); name != "" && (bound || e.Changed("name")) {
		patch["name"] = name
	}
	proxyURL := FormatAccountProxyURL(acc.GetProxy())
	switch {
	case proxyURL != "" && (bound || proxyChanged || e.Changed("proxy_url")):
		patch["proxy_url"] = proxyURL
	case acc.GetProxy() == nil && proxyChanged && e.Type != EventAccountCreated:
		// "proxy_url" alone never clears: it names an address that was given.
		// Only for an account without a proxy: clearing it for one whose
		// proxy cannot be read would send its traffic out directly. A new
		// account is left to dropAuthProxy: the hub's account may have
		// been there before, with a proxy of its own.
		patch["clear_proxy"] = true
	case acc.GetProxy() != nil && proxyURL == "" && (bound || proxyChanged):
		s.Host.warn(ctx, "account proxy not sent to the hub: its protocol, host or port is missing", "account_id", e.AccountID)
	}
	return patch
}

// proxyRejected reports whether the hub refused the proxy, or its removal, the
// account was last saved with.
func (s *Syncer) proxyRejected(ctx context.Context, accountID int64) bool {
	if s.Issues == nil || accountID <= 0 {
		return false
	}
	issue, ok, err := s.Issues.GetIssue(ctx, accountID)
	return err == nil && ok && issue.Code == CodeProxySyncRejected
}

// patchAccount changes the hub's account by its id and, when the hub does not
// know that, by the account key.
func (s *Syncer) patchAccount(ctx context.Context, h pluginsdk.Host, base, adminKey, accountKey string, b HubBinding, patch map[string]any) (patchResult, error) {
	proxyURL, _ := patch["proxy_url"].(string)
	secrets := []string{adminKey, accountKey, proxyURL}
	if b.RemoteAccountID > 0 && adminKey != "" {
		r, err := SendJSON(ctx, h, Request{
			Method: http.MethodPatch, URL: base + HubAccountsPrefix + strconv.FormatInt(b.RemoteAccountID, 10), Bearer: adminKey,
			Headers: VerifyKeyHashHeaders(s.Identity, accountKey, b.KeyHash), Payload: patch, Background: true,
		})
		if r.GetStatus() != http.StatusNotFound || accountKey == "" {
			res, err := s.patched(ctx, r, err, b.RemoteAccountID, secrets)
			res.adminKeyRefused = r.GetStatus() == http.StatusUnauthorized || r.GetStatus() == http.StatusForbidden
			return res, err
		}
	}
	if accountKey == "" {
		return patchResult{}, nil
	}
	r, err := SendJSON(ctx, h, Request{Method: http.MethodPatch, URL: base + HubAccountSelfPath, Bearer: accountKey, Payload: patch, Background: true})
	return s.patched(ctx, r, err, 0, secrets)
}

// patchResult is what became of a patch: the hub took it, refused it for good,
// or (the zero value) has no account to change.
type patchResult struct {
	remoteID int64 // of the account changed, 0 when the hub does not say
	taken    bool
	refusal  string // the hub's words, without secrets
	// adminKeyRefused: refused with a 401 or 403 to the management key,
	// which may be what is wrong instead of the proxy.
	adminKeyRefused bool
}

// patched reads the answer to a patch. One the hub will never take is logged
// and dropped, so that it does not hold up the events behind it.
func (s *Syncer) patched(ctx context.Context, r *pluginv1.ExecutionHTTPResponse, err error, remoteID int64, secrets []string) (patchResult, error) {
	switch {
	case err == nil && succeeded(r):
		return patchResult{remoteID: cmp.Or(accountOf(r.GetBody()).RemoteAccountID, remoteID), taken: true}, nil
	case retryable(r, err):
		return patchResult{}, fmt.Errorf("update the account on the hub: %s", DescribeFailure(s.Identity, r, err, secrets...))
	}
	s.Host.warn(ctx, "the hub refused an account update", "remote_account_id", remoteID, "error", DescribeFailure(s.Identity, r, err, secrets...))
	if st := r.GetStatus(); err != nil || st < 400 || st == http.StatusNotFound {
		return patchResult{}, nil // no account there that could use a wrong proxy
	}
	return patchResult{refusal: fmt.Sprintf("HTTP %d: %s", r.GetStatus(), failureText(r.GetBody(), secrets...))}, nil
}

// deleteAccount deletes the hub's account and the binding. The binding goes
// as well when the hub no longer has the account, or has it under another key
// (it was bound anew elsewhere), and when there is no hub to ask.
func (s *Syncer) deleteAccount(ctx context.Context, accountID int64) error {
	h := s.Host.host()
	if h == nil {
		return pluginsdk.ErrHostNotReady
	}
	b, _, err := s.Bindings.Load(ctx, accountID)
	if err != nil {
		return err
	}
	base, adminKey := s.connection()
	verify := VerifyKeyHashHeaders(s.Identity, "", b.KeyHash)
	if b.RemoteAccountID <= 0 || base == "" || adminKey == "" {
		return s.Bindings.Delete(ctx, accountID)
	}
	if verify == nil {
		// Without it the hub would delete whatever has the id.
		s.Host.warn(ctx, "hub account kept: the key of its binding is unknown", "account_id", accountID, "remote_account_id", b.RemoteAccountID)
		return s.Bindings.Delete(ctx, accountID)
	}
	r, err := SendJSON(ctx, h, Request{
		Method: http.MethodDelete, URL: base + HubAccountsPrefix + strconv.FormatInt(b.RemoteAccountID, 10), Bearer: adminKey,
		Headers: verify, Background: true,
	})
	if retryable(r, err) {
		return fmt.Errorf("delete the account on the hub: %s", DescribeFailure(s.Identity, r, err, adminKey))
	}
	code, _ := ExtractError(r.GetBody())
	gone := err != nil || succeeded(r) || r.GetStatus() == http.StatusNotFound ||
		r.GetStatus() == http.StatusConflict && (code == "" || code == codeAccountKeyMismatch)
	if !gone {
		s.Host.warn(ctx, "the hub refused to delete an account", "account_id", accountID, "remote_account_id", b.RemoteAccountID,
			"error", DescribeFailure(s.Identity, r, err, adminKey))
		return nil
	}
	return s.Bindings.Delete(ctx, accountID)
}
