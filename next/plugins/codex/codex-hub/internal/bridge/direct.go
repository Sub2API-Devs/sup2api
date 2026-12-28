package bridge

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxCachedDirectScopes = 256

type directScopeKey struct {
	scope    string
	proxyURL string
}

type scopedHTTPClient struct {
	transport *http.Transport
	jar       http.CookieJar
	lastUsed  int64
}

// DirectHTTPClient executes outbound HTTP and WebSocket upgrade calls natively in Go
// when AllowDirectFallback or ForceDirect is enabled in dev/test environments.
type DirectHTTPClient struct {
	baseTransport     http.RoundTripper
	allowPrivate      bool
	allowPrivateProxy bool
	lookupNetIP       lookupNetIPFunc
	mu                sync.Mutex
	scoped            map[directScopeKey]*scopedHTTPClient
	wsConns           map[string]int
}

func newDirectHTTPClient(baseTransport http.RoundTripper, allowPrivate, allowPrivateProxy bool) *DirectHTTPClient {
	return &DirectHTTPClient{
		baseTransport:     baseTransport,
		allowPrivate:      allowPrivate,
		allowPrivateProxy: allowPrivateProxy,
		scoped:            make(map[directScopeKey]*scopedHTTPClient),
		wsConns:           make(map[string]int),
	}
}

func (d *DirectHTTPClient) close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	entries := make([]*scopedHTTPClient, 0, len(d.scoped))
	for _, entry := range d.scoped {
		entries = append(entries, entry)
	}
	clear(d.scoped)
	clear(d.wsConns)
	d.mu.Unlock()

	for _, entry := range entries {
		if entry.transport != nil {
			entry.transport.CloseIdleConnections()
		}
	}
	return nil
}

func (d *DirectHTTPClient) acquireWSConn(scope, rawMax string) (func(), error) {
	trimmed := strings.TrimSpace(rawMax)
	if trimmed == "" {
		return func() {}, nil
	}
	maxConns, err := strconv.Atoi(trimmed)
	if err != nil {
		return func() {}, nil
	}
	if maxConns <= 0 {
		return nil, fmt.Errorf("%w: account has reached ws_max_connections", ErrLocalWSCapacity)
	}
	d.mu.Lock()
	cur := d.wsConns[scope]
	if cur >= maxConns {
		d.mu.Unlock()
		return nil, fmt.Errorf("%w: websocket connection limit for this account reached (%d)", ErrLocalWSCapacity, maxConns)
	}
	d.wsConns[scope] = cur + 1
	d.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			if next := d.wsConns[scope] - 1; next > 0 {
				d.wsConns[scope] = next
			} else {
				delete(d.wsConns, scope)
			}
			d.mu.Unlock()
		})
	}, nil
}

func (d *DirectHTTPClient) acquireClient(scope, proxyURL string, ephemeral, followRedirects bool) (*http.Client, bool, func(), error) {
	cleanProxy := strings.TrimSpace(proxyURL)
	parsedProxy, err := parseAndValidateDirectProxy(cleanProxy, d.allowPrivateProxy)
	if err != nil {
		return nil, false, nil, err
	}

	if d.baseTransport != nil {
		jar, _ := cookiejar.New(nil)
		cl := d.applyRedirectPolicy(&http.Client{Transport: d.baseTransport, Jar: jar}, followRedirects, false)
		return cl, false, func() {}, nil
	}
	viaProxy := parsedProxy != nil
	if ephemeral {
		tr := d.newDirectTransport(parsedProxy)
		jar, _ := cookiejar.New(nil)
		cl := d.applyRedirectPolicy(&http.Client{Transport: tr, Jar: jar}, followRedirects, viaProxy)
		return cl, viaProxy, tr.CloseIdleConnections, nil
	}

	sc := d.getOrCreateScoped(directScopeKey{scope: scope, proxyURL: cleanProxy}, parsedProxy)
	cl := d.applyRedirectPolicy(&http.Client{Transport: sc.transport, Jar: sc.jar}, followRedirects, viaProxy)
	return cl, viaProxy, func() {}, nil
}

func (d *DirectHTTPClient) getOrCreateScoped(key directScopeKey, parsedProxy *url.URL) *scopedHTTPClient {
	nowUnix := time.Now().Unix()
	d.mu.Lock()
	defer d.mu.Unlock()
	if existing, ok := d.scoped[key]; ok {
		existing.lastUsed = nowUnix
		return existing
	}
	if len(d.scoped) >= maxCachedDirectScopes {
		d.evictOldestScopedLocked()
	}
	tr := d.newDirectTransport(parsedProxy)
	jar, _ := cookiejar.New(nil)
	entry := &scopedHTTPClient{
		transport: tr,
		jar:       jar,
		lastUsed:  nowUnix,
	}
	d.scoped[key] = entry
	return entry
}

func (d *DirectHTTPClient) evictOldestScopedLocked() {
	var oldestKey directScopeKey
	var oldestTs int64
	first := true
	for k, v := range d.scoped {
		if first || v.lastUsed < oldestTs {
			oldestKey, oldestTs, first = k, v.lastUsed, false
		}
	}
	if !first {
		if victim := d.scoped[oldestKey]; victim != nil && victim.transport != nil {
			victim.transport.CloseIdleConnections()
		}
		delete(d.scoped, oldestKey)
	}
}

func (d *DirectHTTPClient) newDirectTransport(parsedProxy *url.URL) *http.Transport {
	var proxyFn func(*http.Request) (*url.URL, error)
	dialAllowPrivate := d.allowPrivate
	blockedErr := errBlockedUpstreamAddr
	if parsedProxy != nil {
		proxyFn = http.ProxyURL(parsedProxy)
		dialAllowPrivate = d.allowPrivateProxy
		blockedErr = errBlockedProxyAddr
	}
	return &http.Transport{
		Proxy:                 proxyFn,
		DialContext:           newGuardedDialContext(d.lookupNetIP, dialAllowPrivate, blockedErr),
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		DisableCompression:    true,
		ExpectContinueTimeout: 0,
	}
}

func (d *DirectHTTPClient) applyRedirectPolicy(cl *http.Client, follow, viaProxy bool) *http.Client {
	cp := *cl
	if !follow {
		cp.CheckRedirect = stopAllRedirects
		return &cp
	}
	if viaProxy {
		cp.CheckRedirect = d.checkRedirectViaProxy
	} else {
		cp.CheckRedirect = d.checkRedirectDirect
	}
	return &cp
}

func stopAllRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func (d *DirectHTTPClient) checkRedirectDirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("bridge: stopped after 10 redirects")
	}
	return validateDirectTargetURL(req.Context(), d.lookupNetIP, req.URL, d.allowPrivate, false)
}

func (d *DirectHTTPClient) checkRedirectViaProxy(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("bridge: stopped after 10 redirects")
	}
	return validateDirectTargetURL(req.Context(), d.lookupNetIP, req.URL, d.allowPrivate, true)
}
