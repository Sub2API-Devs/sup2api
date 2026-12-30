package account

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/netguard"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
)

// ProxyChoice is the proxy an account not saved yet would use, as the
// account form sends it (models/fetch, proxy-ticket): an existing proxy, a
// pasted proxy URL - only parsed and used, never looked up or stored
// (CONTRACTS §21.2), though models/fetch hands it to the plugin as
// Account.proxy with id 0 (§124.2) - or neither, a direct connection.
type ProxyChoice struct {
	ProxyID  *int64  `json:"proxy_id,omitempty"`
	ProxyURL *string `json:"proxy_url,omitempty"`
}

// egress is a ProxyChoice the caller may use: the proxy id, or the pasted
// URL as given and parsed, or neither.
type egress struct {
	proxyID *int64
	rawURL  string
	spec    *core.ProxySpec
}

func (e egress) proxied() bool { return e.proxyID != nil || e.spec != nil }

// choice is e as the account form would send it again.
func (e egress) choice() ProxyChoice {
	if e.spec != nil {
		return ProxyChoice{ProxyURL: &e.rawURL}
	}
	return ProxyChoice{ProxyID: e.proxyID}
}

// pasted is the pasted address of c, "" when it is blank; with a proxy_id as
// well the two conflict.
func (c ProxyChoice) pasted(ctx context.Context) (string, error) {
	raw := ""
	if c.ProxyURL != nil {
		raw = strings.TrimSpace(*c.ProxyURL)
	}
	if raw != "" && c.ProxyID != nil {
		return "", core.InvalidFields(core.FieldError{Field: "proxy_url", Code: "conflict",
			Message: t(ctx, "proxy_url and proxy_id cannot both be given", "proxy_url 与 proxy_id 不能同时给出")})
	}
	return raw, nil
}

// checkChoice is c as the caller of ctx may use it for an account written
// under action: a proxy_url (blank is none) needs a proxy write key and
// must parse (never echoed), a proxy_id must be one the caller may
// reference (§21.2), and both together conflict.
func (s *Service) checkChoice(ctx context.Context, c ProxyChoice, action perm.Key) (egress, error) {
	raw, err := c.pasted(ctx)
	if err != nil {
		return egress{}, err
	}
	if raw != "" {
		// Reaching a proxy by address takes a proxy write key, as when saving.
		byURL, err := s.parseProxyURL(ctx, raw)
		if err != nil {
			return egress{}, err
		}
		return egress{rawURL: raw, spec: &byURL.spec}, nil
	}
	if err := s.checkProxyRef(ctx, c.ProxyID, action); err != nil {
		return egress{}, err
	}
	return egress{proxyID: c.ProxyID}, nil
}

// egressClient is the way out through e: the proxy's client (cached), a
// transient one for a pasted URL (Proxy is that URL's address, id 0), or the
// direct one. release ends what a transient client holds.
func (s *Service) egressClient(ctx context.Context, pluginKey string, e egress) (eg core.Egress, release func(), err error) {
	if e.spec == nil {
		eg, err = s.pluginEgress(ctx, pluginKey, e.proxyID)
		return eg, func() {}, err
	}
	eg.Proxied = true
	baseClient, err := s.d.Proxies.HTTPClientFor(ctx, *e.spec)
	if err != nil {
		return eg, nil, err
	}
	ref := &core.ProxyRef{AllowPrivate: s.d.AllowPrivateUpstream, ProxySpec: *e.spec}
	if s.pluginUsesDirectSettingsEgress(pluginKey) {
		baseClient.CloseIdleConnections()
		eg, err = s.pluginEgress(ctx, pluginKey, nil)
		if err != nil {
			return eg, nil, err
		}
		eg.Proxy = ref
		return eg, func() {}, nil
	}
	eg.Client = baseClient
	eg.Proxy = ref
	eg = s.wrapEgress(pluginKey, eg)
	return eg, baseClient.CloseIdleConnections, nil
}

// ---------------------------------------------------------------- proxy tickets (CONTRACTS §117)

// AuditPluginProxyTicketResolve is the audit_logs action of one
// ResolveProxyTicket call that hands a proxy to a plugin.
const (
	AuditPluginProxyTicketResolve = "plugin.proxy_ticket.resolve"
	proxyTicketTTL                = 30 * time.Minute
)

var proxyTicketNow = time.Now

// proxyTicket is what a proxy ticket seals: the user it was issued to, its
// Unix expiration timestamp, and the proxy choice.
type proxyTicket struct {
	UserID int64 `json:"u"`
	Exp    int64 `json:"exp,omitempty"`
	ProxyChoice
}

func (tk proxyTicket) expired(now time.Time) bool {
	return tk.Exp > 0 && now.Unix() > tk.Exp
}

// ticketAAD binds a ticket to its plugin: another plugin's cannot be opened.
func ticketAAD(pluginKey string) []byte { return []byte("proxy-ticket:" + pluginKey) }

func (s *Service) sealTicket(pluginKey string, tk proxyTicket) (string, error) {
	plain, err := json.Marshal(tk)
	if err != nil {
		return "", err
	}
	sealed, err := s.d.Cipher.Encrypt(plain, ticketAAD(pluginKey))
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Service) openTicket(pluginKey, raw string) (proxyTicket, error) {
	var tk proxyTicket
	sealed, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return tk, err
	}
	plain, err := s.d.Cipher.Decrypt(sealed, ticketAAD(pluginKey))
	if err != nil {
		return tk, err
	}
	return tk, json.Unmarshal(plain, &tk)
}

// ticketAction is the account action a proxy ticket is checked under:
// creating when the caller may create some accounts, else re-authorizing
// (updating); neither is permission_denied.
func (s *Service) ticketAction(ctx context.Context) (perm.Key, error) {
	for _, action := range []perm.Key{perm.AccountCreate, perm.AccountUpdate} {
		scope, err := s.scopeOf(ctx, action)
		if err != nil {
			return "", err
		}
		if !scope.Empty() {
			return action, nil
		}
	}
	return "", core.ErrPermissionDenied.WithDetails(map[string]any{"permission": string(perm.AccountCreate)})
}

// issueProxyTicket is POST /account-types/:plugin_key/:type/proxy-ticket: the
// account form's proxy choice, checked as models/fetch checks it, sealed for
// the type's plugin and the caller. A native authorization flow hands the
// ticket to its plugin, whose fetches then go through that proxy.
func (s *Service) issueProxyTicket(c *gin.Context) {
	ctx := c.Request.Context()
	var in ProxyChoice
	if !httpapi.BindJSON(c, &in) {
		return
	}
	bt, ok := s.accountType(c.Param("plugin_key"), c.Param("type"))
	if !ok {
		httpapi.Fail(c, core.InvalidFields(core.FieldError{Field: "type", Code: "unknown",
			Message: t(ctx, "unknown account type (is its plugin enabled?)", "未知的账号类型（插件是否已启用？）")}))
		return
	}
	action, err := s.ticketAction(ctx)
	var e egress
	if err == nil {
		e, err = s.checkChoice(ctx, in, action)
	}
	uid, _ := core.UserID(ctx)
	var ticket string
	if err == nil {
		exp := proxyTicketNow().Add(proxyTicketTTL).Unix()
		ticket, err = s.sealTicket(bt.Plugin.Key, proxyTicket{UserID: uid, Exp: exp, ProxyChoice: e.choice()})
	}
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.OK(c, gin.H{"ticket": ticket})
}

// FetchWithProxyTicket implements core.ProxyTicketFetcher: the ticket must be
// pluginKey's and issued to the user of ctx (the route call), who must still
// be allowed to use its proxy; the fetch then goes through that proxy, or
// directly behind the SSRF guard, without redirects and without a timeout
// of its own (the route call bounds it).
func (s *Service) FetchWithProxyTicket(ctx context.Context, pluginKey string, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	tk, err := s.openTicket(pluginKey, in.GetProxyTicket())
	if uid, _ := core.UserID(ctx); err != nil || uid <= 0 || tk.UserID != uid || tk.expired(proxyTicketNow()) {
		return nil, core.ErrPermissionDenied.WithMessage("the proxy ticket was not issued to the caller of this route for this plugin")
	}
	action, err := s.ticketAction(ctx)
	if err != nil {
		return nil, err
	}
	e, err := s.checkChoice(ctx, tk.ProxyChoice, action)
	if err != nil {
		return nil, err
	}
	// A proxy that cannot be used (disabled since the ticket was issued) is
	// a refusal like the checks above: nothing was sent.
	return s.execRouteFetch(ctx, pluginKey, in, e)
}

// FetchDirectPluginRoute implements core.PluginRouteFetcher: a console route
// fetch without a proxy ticket to an upstream address configured in the
// plugin's own ui.settings.upstreamFields, sent directly behind the SSRF
// guard without redirects and without a timeout of its own.
func (s *Service) FetchDirectPluginRoute(ctx context.Context, pluginKey string, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	if uid, _ := core.UserID(ctx); uid <= 0 {
		return nil, core.ErrPermissionDenied.WithMessage("direct plugin route fetch requires an authenticated console user")
	}
	return s.execRouteFetch(ctx, pluginKey, in, egress{})
}

func (s *Service) execRouteFetch(ctx context.Context, pluginKey string, in *pluginv1.ExecutionHTTPRequest, e egress) (*pluginv1.ExecutionHTTPResponse, error) {
	eg, release, err := s.egressClient(ctx, pluginKey, e)
	if err != nil {
		return nil, err
	}
	defer release()
	return execfetch.Do(ctx, in, execfetch.Binding{
		CheckURL: func(ctx context.Context, raw string) (*url.URL, error) {
			u, err := netguard.CheckURLVia(ctx, raw, s.d.AllowPrivateUpstream, eg.Proxied, netguard.DefaultLookup)
			if err != nil {
				return nil, err
			}
			if ce := core.CheckPluginNetwork(ctx, s.d.NetworkAccess, pluginKey, u); ce != nil {
				return nil, ce
			}
			return u, nil
		},
		Client: func(context.Context) (*http.Client, error) { return eg.Client, nil },
	})
}

var (
	_ core.ProxyTicketFetcher  = (*Service)(nil)
	_ core.ProxyTicketResolver = (*Service)(nil)
	_ core.PluginRouteFetcher  = (*Service)(nil)
)

// ResolveProxyTicket implements core.ProxyTicketResolver: opens a proxy ticket
// issued to the console caller of ctx for pluginKey, verifies the caller's
// live permissions and proxy status, commits an audit row before returning any
// proxy secret, and returns nil when no proxy is selected or rawTicket is
// empty.
func (s *Service) ResolveProxyTicket(ctx context.Context, pluginKey string, rawTicket string) (*pluginv1.AccountProxy, error) {
	if pluginKey == "" {
		return nil, core.ErrInvalidArgument.WithMessage("plugin key is required")
	}
	uid, _ := core.UserID(ctx)
	if uid <= 0 {
		return nil, core.ErrPermissionDenied.WithMessage("resolving a proxy ticket requires an authenticated console user")
	}
	if rawTicket == "" {
		return nil, nil
	}
	tk, err := s.openTicket(pluginKey, rawTicket)
	if err != nil || tk.UserID != uid || tk.expired(proxyTicketNow()) {
		return nil, core.ErrPermissionDenied.WithMessage("the proxy ticket was not issued to the caller of this route for this plugin")
	}
	action, err := s.ticketAction(ctx)
	if err != nil {
		return nil, err
	}
	e, err := s.checkChoice(ctx, tk.ProxyChoice, action)
	if err != nil {
		return nil, err
	}
	if !e.proxied() {
		return nil, nil
	}
	var (
		ref    *core.ProxyRef
		target string
	)
	if e.spec != nil {
		if s.d.Proxies != nil {
			c, err := s.d.Proxies.HTTPClientFor(ctx, *e.spec)
			if err != nil {
				return nil, err
			}
			if c != nil {
				c.CloseIdleConnections()
			}
		}
		ref = &core.ProxyRef{AllowPrivate: s.d.AllowPrivateUpstream, ProxySpec: *e.spec}
		target = "url"
	} else {
		eg, err := s.proxyEgress(ctx, e.proxyID)
		if err != nil {
			return nil, err
		}
		ref = eg.Proxy
		target = itoa(*e.proxyID)
	}
	if err := audit.Audit(ctx, s.d.DB.Gorm, uid, AuditPluginProxyTicketResolve, "proxy", target, map[string]any{
		"plugin_key": pluginKey,
		"via":        "host.ResolveProxyTicket",
	}); err != nil {
		return nil, fmt.Errorf("audit plugin proxy ticket resolve: %w", err)
	}
	return core.PluginProxy(ref), nil
}
