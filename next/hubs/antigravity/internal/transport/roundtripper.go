package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http2"
)

const idleConnTimeout = 180 * time.Second

var errResponseHeaderTimeout = errors.New("transport: timed out waiting for response headers")

type accountRoundTripper struct {
	key      poolKey
	h1       *http.Transport
	h2       *http2.Transport
	lastUsed time.Time // guarded by Pool.mu
	active   int       // requests whose body is not closed yet, guarded by Pool.mu
	detached bool      // evicted from the pool, guarded by Pool.mu
}

func (a *accountRoundTripper) closeIdle() {
	if a.h2 != nil {
		a.h2.CloseIdleConnections()
	}
	a.h1.CloseIdleConnections()
}

// releasingBody returns the pool entry once the response body is closed.
type releasingBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (b *releasingBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}

func (p *Pool) buildRoundTripper(key poolKey, now time.Time) *accountRoundTripper {
	h1 := &http.Transport{
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       idleConnTimeout,
		ResponseHeaderTimeout: p.headerTimeout,
		ExpectContinueTimeout: 2 * time.Second,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialThroughProxy(ctx, key.proxyURL, addr, p.policy)
		},
		DialTLSContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialUtlsConn(ctx, key.proxyURL, addr, key.profile, []string{"http/1.1"}, p.policy)
		},
	}
	rt := &accountRoundTripper{key: key, h1: h1, lastUsed: now}
	if key.preferH2 {
		rt.h2 = p.buildHTTP2Transport(key)
	}
	return rt
}

func (p *Pool) buildHTTP2Transport(key poolKey) *http2.Transport {
	return &http2.Transport{
		IdleConnTimeout:            idleConnTimeout,
		ReadIdleTimeout:            60 * time.Second,
		PingTimeout:                15 * time.Second,
		StrictMaxConcurrentStreams: true,
		DialTLSContext: func(ctx context.Context, _, addr string, _ *tls.Config) (net.Conn, error) {
			uConn, err := dialUtlsConn(ctx, key.proxyURL, addr, key.profile, []string{"h2", "http/1.1"}, p.policy)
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

func (p *Pool) roundTrip(rt *accountRoundTripper, req *http.Request) (*http.Response, error) {
	if rt.h2 != nil && strings.EqualFold(req.URL.Scheme, "https") {
		resp, err := p.roundTripHTTP2(rt.h2, req)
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

// roundTripHTTP2 applies the configured response header timeout, which http2.Transport has no option for.
func (p *Pool) roundTripHTTP2(h2 *http2.Transport, req *http.Request) (*http.Response, error) {
	if p.headerTimeout <= 0 {
		return h2.RoundTrip(req)
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	timer := time.AfterFunc(p.headerTimeout, func() { cancel(errResponseHeaderTimeout) })
	resp, err := h2.RoundTrip(req.WithContext(ctx))
	if !timer.Stop() && err == nil {
		_ = resp.Body.Close()
		err = errResponseHeaderTimeout
	}
	if err != nil {
		if errors.Is(context.Cause(ctx), errResponseHeaderTimeout) {
			err = errResponseHeaderTimeout
		}
		cancel(nil)
		return nil, err
	}
	resp.Body = &releasingBody{ReadCloser: resp.Body, release: func() { cancel(nil) }}
	return resp, nil
}
