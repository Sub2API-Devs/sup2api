package transport

import (
	"bytes"
	"cmp"
	"container/list"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http2"
)

const (
	DefaultMaxEntries   = 4096
	DefaultIdleTimeout  = 15 * time.Minute
	defaultReapInterval = 2 * time.Minute
)

var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
	"Host":                true,
}

// PoolOptions configures the per-(accountID, proxyURL) isolated uTLS transport pool.
type PoolOptions struct {
	MaxEntries                int
	IdleTimeout               time.Duration
	ReapInterval              time.Duration
	AllowPrivate              bool
	InsecureSkipVerifyForTest bool
	ProxyDialAddrForTest      func(proxyAddr string) string
}

// Request describes one outbound HTTP request dispatched through an account's isolated transport.
type Request struct {
	AccountID    int64
	ProxyURL     string
	RequireProxy bool
	Profile      string
	PreferHTTP2  bool
	Method       string
	URL          string
	Headers      map[string]string
	Body         []byte
}

// Stats reports pool counters for diagnostics and unit tests.
type Stats struct {
	Entries    int
	H1Hits     uint64
	H2Hits     uint64
	Evicted    uint64
	IdleReaped uint64
}

type poolKey struct {
	accountID int64
	proxyURL  string
	profile   string
	preferH2  bool
}

type accountRoundTripper struct {
	key      poolKey
	h1       *http.Transport
	h2       *http2.Transport
	preferH2 bool
	lastUsed time.Time
}

func (a *accountRoundTripper) closeIdle() {
	if a.h2 != nil {
		a.h2.CloseIdleConnections()
	}
	if a.h1 != nil {
		a.h1.CloseIdleConnections()
	}
}

// Pool maintains LRU-bounded, idle-reaped RoundTrippers isolated by (accountID, proxyURL).
type Pool struct {
	mu                   sync.Mutex
	maxEntries           int
	idleTimeout          time.Duration
	allowPrivate         bool
	insecureSkipVerify   bool
	proxyDialAddrForTest func(string) string
	lru                  *list.List
	entries              map[poolKey]*list.Element
	stopCh               chan struct{}
	closed               bool

	h1Hits     atomic.Uint64
	h2Hits     atomic.Uint64
	evicted    atomic.Uint64
	idleReaped atomic.Uint64
}

// NewPool starts an isolated uTLS connection pool with background idle reaping.
func NewPool(opts PoolOptions) *Pool {
	maxEnt := opts.MaxEntries
	if maxEnt <= 0 {
		maxEnt = DefaultMaxEntries
	}
	idleTTL := cmp.Or(opts.IdleTimeout, DefaultIdleTimeout)
	reapInt := cmp.Or(opts.ReapInterval, defaultReapInterval)
	p := &Pool{
		maxEntries:           maxEnt,
		idleTimeout:          idleTTL,
		allowPrivate:         opts.AllowPrivate,
		insecureSkipVerify:   opts.AllowPrivate && opts.InsecureSkipVerifyForTest,
		proxyDialAddrForTest: proxyRewriterIfAllowed(opts),
		lru:                  list.New(),
		entries:              make(map[poolKey]*list.Element),
		stopCh:               make(chan struct{}),
	}
	go p.reapLoop(reapInt)
	return p
}

func (p *Pool) reapLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			p.EvictIdle(p.idleTimeout, now)
		case <-p.stopCh:
			return
		}
	}
}

// Stats returns current pool size and protocol hit counters.
func (p *Pool) Stats() Stats {
	p.mu.Lock()
	n := len(p.entries)
	p.mu.Unlock()
	return Stats{
		Entries:    n,
		H1Hits:     p.h1Hits.Load(),
		H2Hits:     p.h2Hits.Load(),
		Evicted:    p.evicted.Load(),
		IdleReaped: p.idleReaped.Load(),
	}
}

// Do executes req through the isolated RoundTripper for (req.AccountID, req.ProxyURL).
func (p *Pool) Do(ctx context.Context, req Request) (*http.Response, error) {
	proxyURL := UpgradeSOCKS5Scheme(req.ProxyURL)
	if req.RequireProxy && proxyURL == "" {
		return nil, newProxyError("PROXY_UNREACHABLE", "account proxy is required by hub policy / 防封策略要求账号配置独立代理", "", nil)
	}
	targetURL, err := IsAllowedTargetURL(req.URL, p.allowPrivate)
	if err != nil {
		return nil, err
	}
	key := poolKey{
		accountID: req.AccountID,
		proxyURL:  proxyURL,
		profile:   NormalizeProfile(req.Profile),
		preferH2:  req.PreferHTTP2,
	}
	rt, err := p.getOrCreate(key, time.Now())
	if err != nil {
		return nil, err
	}
	outReq, err := buildOutboundRequest(ctx, req, targetURL.String())
	if err != nil {
		return nil, err
	}
	return p.roundTrip(rt, outReq)
}

func (p *Pool) roundTrip(rt *accountRoundTripper, req *http.Request) (*http.Response, error) {
	if rt.preferH2 && rt.h2 != nil && strings.EqualFold(req.URL.Scheme, "https") {
		resp, err := rt.h2.RoundTrip(req)
		if err == nil {
			p.h2Hits.Add(1)
			return resp, nil
		}
		if !errors.Is(err, errFallbackH1) {
			return nil, err
		}
		if req.GetBody != nil {
			freshBody, bErr := req.GetBody()
			if bErr != nil {
				return nil, bErr
			}
			req = req.Clone(req.Context())
			req.Body = freshBody
		}
	}
	resp, err := rt.h1.RoundTrip(req)
	if err == nil {
		p.h1Hits.Add(1)
	}
	return resp, err
}

func buildOutboundRequest(ctx context.Context, req Request, urlStr string) (*http.Request, error) {
	method := cmp.Or(strings.TrimSpace(req.Method), http.MethodGet)
	var bodyReader io.Reader
	if len(req.Body) > 0 {
		bodyReader = bytes.NewReader(req.Body)
	}
	outReq, err := http.NewRequestWithContext(ctx, method, urlStr, bodyReader)
	if err != nil {
		return nil, err
	}
	for k, v := range req.Headers {
		ck := http.CanonicalHeaderKey(k)
		if hopByHopHeaders[ck] {
			continue
		}
		if ck == "X-Goog-Api-Client" && strings.Contains(strings.ToLower(v), "gl-node") {
			continue
		}
		outReq.Header.Set(ck, v)
	}
	return outReq, nil
}

func (p *Pool) getOrCreate(key poolKey, now time.Time) (*accountRoundTripper, error) {
	p.mu.Lock()
	if el, ok := p.entries[key]; ok {
		rt := el.Value.(*accountRoundTripper)
		rt.lastUsed = now
		p.lru.MoveToFront(el)
		p.mu.Unlock()
		return rt, nil
	}
	p.mu.Unlock()

	created := p.buildRoundTripper(key, now)
	var evicted []*accountRoundTripper

	p.mu.Lock()
	if el, ok := p.entries[key]; ok {
		rt := el.Value.(*accountRoundTripper)
		rt.lastUsed = now
		p.lru.MoveToFront(el)
		p.mu.Unlock()
		created.closeIdle()
		return rt, nil
	}
	for len(p.entries) >= p.maxEntries {
		back := p.lru.Back()
		if back == nil {
			break
		}
		old := back.Value.(*accountRoundTripper)
		p.lru.Remove(back)
		delete(p.entries, old.key)
		evicted = append(evicted, old)
		p.evicted.Add(1)
	}
	el := p.lru.PushFront(created)
	p.entries[key] = el
	p.mu.Unlock()

	for _, old := range evicted {
		old.closeIdle()
	}
	return created, nil
}

func (p *Pool) buildRoundTripper(key poolKey, now time.Time) *accountRoundTripper {
	skipVerify := p.insecureSkipVerify
	rewrite := p.proxyDialAddrForTest
	h1 := &http.Transport{
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   2,
		MaxConnsPerHost:       4,
		IdleConnTimeout:       180 * time.Second,
		ResponseHeaderTimeout: 300 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialThroughProxy(ctx, key.proxyURL, addr, skipVerify, rewrite)
		},
		DialTLSContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialUtlsConn(ctx, key.proxyURL, addr, key.profile, []string{"http/1.1"}, skipVerify, rewrite)
		},
	}
	var h2 *http2.Transport
	if key.preferH2 {
		h2 = &http2.Transport{
			AllowHTTP:                  false,
			ReadIdleTimeout:            60 * time.Second,
			PingTimeout:                15 * time.Second,
			StrictMaxConcurrentStreams: true,
			DialTLSContext: func(ctx context.Context, _, addr string, _ *tls.Config) (net.Conn, error) {
				uConn, err := dialUtlsConn(ctx, key.proxyURL, addr, key.profile, []string{"h2", "http/1.1"}, skipVerify, rewrite)
				if err != nil {
					return nil, err
				}
				if uConn.ConnectionState().NegotiatedProtocol != "h2" {
					_ = uConn.Close()
					return nil, errFallbackH1
				}
				return uConn, nil
			},
		}
	}
	return &accountRoundTripper{key: key, h1: h1, h2: h2, preferH2: key.preferH2, lastUsed: now}
}

// EvictIdle closes and removes transports idle for at least maxIdle as of now.
func (p *Pool) EvictIdle(maxIdle time.Duration, now time.Time) int {
	if maxIdle <= 0 {
		return 0
	}
	stale := p.detachTransports(func(rt *accountRoundTripper) bool {
		return now.Sub(rt.lastUsed) >= maxIdle
	})
	if len(stale) > 0 {
		p.idleReaped.Add(uint64(len(stale)))
	}
	return len(stale)
}

// InvalidateAccount closes and removes all cached transports belonging to accountID.
func (p *Pool) InvalidateAccount(accountID int64) {
	p.detachTransports(func(rt *accountRoundTripper) bool { return rt.key.accountID == accountID })
}

func (p *Pool) detachTransports(match func(*accountRoundTripper) bool) []*accountRoundTripper {
	var removed []*accountRoundTripper
	p.mu.Lock()
	for el := p.lru.Back(); el != nil; {
		prev := el.Prev()
		rt := el.Value.(*accountRoundTripper)
		if match(rt) {
			p.lru.Remove(el)
			delete(p.entries, rt.key)
			removed = append(removed, rt)
		}
		el = prev
	}
	p.mu.Unlock()
	for _, rt := range removed {
		rt.closeIdle()
	}
	return removed
}

// Close stops background reaping and closes all idle connections.
func (p *Pool) Close(_ context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.stopCh)
	p.mu.Unlock()
	p.detachTransports(func(*accountRoundTripper) bool { return true })
	return nil
}
