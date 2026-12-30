package core

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm"
)

// ============================================================ proxies (owner: A)

// Egress is the way out of one outbound request: the HTTP client (the
// proxy's, or the direct one) and whether it goes through a proxy, which
// the SSRF guard needs (netguard.CheckURLVia). Proxied is set even when the
// proxy's client cannot be had (disabled, gone): the request then fails, it
// never goes out directly. Proxy is the proxy the client goes through,
// password included, from the same cache entry as Client: what a plugin is
// shown as Account.proxy (CONTRACTS §124). It is nil for a direct
// connection, and nil whenever the client cannot be had.
type Egress struct {
	Client    *http.Client
	Proxied   bool
	Proxy     *ProxyRef
	AccountID int64
}

// PluginEgress wraps outbound HTTP clients for plugins that use a dedicated
// native transport stack (such as codex). Non-matching plugins receive eg as is.
type PluginEgress interface {
	WrapEgress(pluginKey string, eg Egress) Egress
}

// ProxyRef is a proxy: its id and address, password included. ID is 0 for a
// proxy URL an account form pasted, which is not stored. AllowPrivate reports
// whether the proxy itself may resolve to a private or loopback address
// (proxies.allow_private or SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM, CONTRACTS §43.3).
type ProxyRef struct {
	ID           int64
	AllowPrivate bool
	ProxySpec
}

// String describes the proxy without its password.
func (r ProxyRef) String() string { return fmt.Sprintf("proxy %d %s", r.ID, r.ProxySpec) }

// GoString keeps %#v from printing the password.
func (r ProxyRef) GoString() string { return r.String() }

// Format keeps every verb (%d, %x ...) from printing the password.
func (r ProxyRef) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, r.String()) }

// LogValue keeps slog from printing the password.
func (r ProxyRef) LogValue() slog.Value {
	return slog.GroupValue(slog.Int64("id", r.ID), slog.Any("spec", r.ProxySpec))
}

// ProxyClient is the HTTP client of a proxy and the proxy it goes through;
// Proxy is nil for the direct client.
type ProxyClient struct {
	Client *http.Client
	Proxy  *ProxyRef
}

// ProxyDirectory hands out HTTP clients per proxy (nil = direct), cached and
// rebuilt when a proxy changes.
type ProxyDirectory interface {
	HTTPClient(ctx context.Context, proxyID *int64) (ProxyClient, error)
	// HTTPClientFor builds a transient client for a proxy that is not (or
	// not yet) stored, e.g. a proxy_url given to a models/fetch request
	// (CONTRACTS §21.4). Nothing is cached or written; the caller should
	// CloseIdleConnections when done. spec must already be validated
	// (proxy.ParseURL).
	HTTPClientFor(ctx context.Context, spec ProxySpec) (*http.Client, error)
}

// ProxySpec is a parsed proxy address (proxy.ParseURL, CONTRACTS §21.4).
// Protocol is http, https, socks5 or socks5h; Host is lower-case without IPv6
// brackets. String, GoString, Format and LogValue leave the password out, so a
// logged spec never shows it.
type ProxySpec struct {
	Protocol string
	Host     string
	Port     int
	Username string
	Password string
}

// String describes the proxy without its password.
func (s ProxySpec) String() string {
	return fmt.Sprintf("%s://%s username=%q password=%t", s.Protocol, net.JoinHostPort(s.Host, strconv.Itoa(s.Port)), s.Username, s.Password != "")
}

// GoString keeps %#v from printing the password.
func (s ProxySpec) GoString() string { return s.String() }

// Format keeps every verb (%d, %x ...) from printing the password.
func (s ProxySpec) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue keeps slog from printing the password.
func (s ProxySpec) LogValue() slog.Value {
	return slog.GroupValue(slog.String("protocol", s.Protocol), slog.String("host", s.Host), slog.Int("port", s.Port),
		slog.String("username", s.Username), slog.Bool("password", s.Password != ""))
}

// Display is the address of the proxy without its credentials.
func (s ProxySpec) Display() string {
	return s.Protocol + "://" + net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
}

// URL is the proxy URL of s, credentials included.
func (s ProxySpec) URL() *url.URL {
	u := &url.URL{Scheme: s.Protocol, Host: net.JoinHostPort(s.Host, strconv.Itoa(s.Port))}
	if s.Username != "" || s.Password != "" {
		u.User = url.UserPassword(s.Username, s.Password)
	}
	return u
}

// minScrubbedPassword is the shortest password Scrub looks for outside of
// URLs: a shorter one would blank out ordinary text.
const minScrubbedPassword = 4

var urlUserinfoRE = regexp.MustCompile(`(://)[^/\s]*@`)

// Scrub removes the credentials of every URL in msg, and the password of s
// wherever it is quoted.
func (s ProxySpec) Scrub(msg string) string {
	msg = urlUserinfoRE.ReplaceAllString(msg, "${1}***@")
	if len(s.Password) < minScrubbedPassword {
		return msg
	}
	for _, form := range []string{s.Password, url.PathEscape(s.Password), url.QueryEscape(s.Password)} {
		msg = strings.ReplaceAll(msg, form, ProxyPasswordMask)
	}
	return msg
}

// ProxyLocation is where the exit address of a proxy is.
type ProxyLocation struct {
	IP          string `json:"ip"`
	CountryCode string `json:"country_code"`
	Timezone    string `json:"timezone"`
}

// ProxyProbe is what this node found out about a proxy. Location is looked up
// for the first proxy of a probe that works.
type ProxyProbe struct {
	OK        bool
	Status    int
	LatencyMs int64
	IP        string
	Message   string
	Location  *ProxyLocation
}

// ProxyProber tests proxies an account form names, from this node and without
// storing anything (CONTRACTS §179.7). Implemented by proxy.Service.
type ProxyProber interface {
	// SavedProxy is proxy id as it is stored, a disabled one too. The caller
	// has checked that it may be used.
	SavedProxy(ctx context.Context, id int64) (ProxyRef, error)
	// PastedProxies parses an address: one proxy when it has a scheme, else
	// one per protocol it is tried as (socks5, http, https). manage is the
	// caller's proxy:manage: it must be able to create proxies, and to save
	// one at a private address when this is one.
	PastedProxies(ctx context.Context, raw string, manage DataScope) ([]ProxyRef, error)
	// ProbeProxies tests every proxy at once, answering in their order.
	ProbeProxies(ctx context.Context, refs []ProxyRef) []ProxyProbe
}

// ProxyResolver finds or creates the proxy row matching a parsed proxy URL
// when an account is saved with proxy_url (CONTRACTS §21.4). Implemented by
// proxy.Service, injected into account.Deps.
type ProxyResolver interface {
	// FindOrCreate returns the id of the enabled proxy equal to spec in
	// protocol, host, port, username and password among the rows of scope
	// (the caller's proxy:manage, CONTRACTS §21.0), or, when scope may
	// create (every row or own), inserts a new one owned by ownerID (name
	// "<protocol>://<host>:<port>", status active). It must
	// run inside the caller's transaction (tx) together with the account
	// write; it takes pg_advisory_xact_lock on the match key first so two
	// concurrent saves of the same URL never create duplicates.
	//
	// It writes no audit row and sends no broadcast: the account id the
	// audit detail needs does not exist yet when the account is being
	// created. After the account row is written, callers pass created ==
	// true rows to AuditAutoCreate in the same transaction.
	FindOrCreate(ctx context.Context, tx *gorm.DB, spec ProxySpec, ownerID int64, scope DataScope) (id int64, created bool, err error)
	// AuditAutoCreate records the audit row proxy.create {auto:true,
	// account_id} (actor = ownerID, ip from audit.WithClientIP on ctx) for a
	// proxy FindOrCreate just inserted, and announces the new proxy on
	// config:changed. Call it once per created proxy, in the same
	// transaction, after the account id is known.
	AuditAutoCreate(ctx context.Context, tx *gorm.DB, proxyID, ownerID, accountID int64) error
}
