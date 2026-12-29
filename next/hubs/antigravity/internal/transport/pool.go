package transport

import (
	"bytes"
	"cmp"
	"container/list"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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
	AllowPrivate              bool // allow private targets and private proxies
	AllowPrivateProxy         bool // allow account proxies on private addresses, but not private targets
	ResponseHeaderTimeout     time.Duration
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

// Pool maintains LRU-bounded, idle-reaped RoundTrippers isolated by (accountID, proxyURL).
type Pool struct {
	mu            sync.Mutex
	maxEntries    int
	idleTimeout   time.Duration
	allowPrivate  bool
	headerTimeout time.Duration
	policy        dialPolicy
	lru           *list.List
	entries       map[poolKey]*list.Element
	stopCh        chan struct{}
	closed        bool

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
		maxEntries:    maxEnt,
		idleTimeout:   idleTTL,
		allowPrivate:  opts.AllowPrivate,
		headerTimeout: max(opts.ResponseHeaderTimeout, 0),
		policy:        newDialPolicy(opts),
		lru:           list.New(),
		entries:       make(map[poolKey]*list.Element),
		stopCh:        make(chan struct{}),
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
	outReq, err := buildOutboundRequest(ctx, req, targetURL.String())
	if err != nil {
		return nil, err
	}
	rt := p.acquire(key, time.Now())
	resp, err := p.roundTrip(rt, outReq)
	if err != nil {
		p.release(rt)
		return nil, err
	}
	resp.Body = &releasingBody{ReadCloser: resp.Body, release: func() { p.release(rt) }}
	return resp, nil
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

// acquire returns the RoundTripper of key and marks it in use until release.
func (p *Pool) acquire(key poolKey, now time.Time) *accountRoundTripper {
	p.mu.Lock()
	if el, ok := p.entries[key]; ok {
		rt := el.Value.(*accountRoundTripper)
		rt.lastUsed = now
		rt.active++
		p.lru.MoveToFront(el)
		p.mu.Unlock()
		return rt
	}
	created := p.buildRoundTripper(key, now)
	created.active = 1
	var evicted []*accountRoundTripper
	for len(p.entries) >= p.maxEntries {
		old := p.lru.Back().Value.(*accountRoundTripper)
		p.detachLocked(old)
		evicted = append(evicted, old)
		p.evicted.Add(1)
	}
	p.entries[key] = p.lru.PushFront(created)
	p.mu.Unlock()

	for _, old := range evicted {
		old.closeIdle()
	}
	return created
}

// release ends one request. The last request of an already evicted entry closes the connections that were still busy
// when the entry was evicted.
func (p *Pool) release(rt *accountRoundTripper) {
	p.mu.Lock()
	rt.active--
	rt.lastUsed = time.Now()
	closeNow := rt.detached && rt.active == 0
	p.mu.Unlock()
	if closeNow {
		rt.closeIdle()
	}
}

func (p *Pool) detachLocked(rt *accountRoundTripper) {
	if el, ok := p.entries[rt.key]; ok {
		p.lru.Remove(el)
		delete(p.entries, rt.key)
	}
	rt.detached = true
}

// EvictIdle closes and removes transports idle for at least maxIdle as of now.
func (p *Pool) EvictIdle(maxIdle time.Duration, now time.Time) int {
	if maxIdle <= 0 {
		return 0
	}
	stale := p.detachTransports(func(rt *accountRoundTripper) bool {
		return rt.active == 0 && now.Sub(rt.lastUsed) >= maxIdle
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
			p.detachLocked(rt)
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
