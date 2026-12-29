package transport

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/proxy"
)

const (
	dialTimeout      = 20 * time.Second
	keepAliveTimeout = 30 * time.Second
)

var errFallbackH1 = errors.New("transport: negotiated non-h2 ALPN, falling back to HTTP/1.1")

// NormalizeProfile returns the canonical uTLS fingerprint profile name ("golang", "chrome", "randomized").
func NormalizeProfile(name string) string {
	_, norm := resolveClientHello(name)
	return norm
}

func resolveClientHello(name string) (utls.ClientHelloID, string) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "chrome", "chrome_auto":
		return utls.HelloChrome_Auto, "chrome"
	case "randomized", "random":
		return utls.HelloRandomizedALPN, "randomized"
	default:
		return utls.HelloGolang, "golang"
	}
}

func proxyRewriterIfAllowed(opts PoolOptions) func(string) string {
	if opts.AllowPrivate {
		return opts.ProxyDialAddrForTest
	}
	return nil
}

func dialThroughProxy(ctx context.Context, proxyRaw, targetAddr string, proxyInsecureTLS bool, rewriteProxyAddr func(string) string) (net.Conn, error) {
	baseDialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: keepAliveTimeout}
	if proxyRaw == "" {
		return baseDialer.DialContext(ctx, "tcp", targetAddr)
	}
	pu, err := url.Parse(proxyRaw)
	if err != nil || pu.Host == "" {
		return nil, newProxyError("PROXY_UNREACHABLE", "invalid proxy URL", proxyRaw, err)
	}
	dialHost := pu.Host
	if rewriteProxyAddr != nil {
		dialHost = cmp.Or(rewriteProxyAddr(dialHost), dialHost)
	}
	switch strings.ToLower(pu.Scheme) {
	case "socks5", "socks5h":
		return dialSOCKS5Proxy(ctx, baseDialer, pu, dialHost, proxyRaw, targetAddr)
	case "http", "https":
		return dialHTTPConnectProxy(ctx, baseDialer, pu, dialHost, proxyRaw, targetAddr, proxyInsecureTLS)
	default:
		return nil, newProxyError("PROXY_UNREACHABLE", "unsupported proxy scheme "+pu.Scheme, proxyRaw, nil)
	}
}

// dialSOCKS5Proxy dials via RFC 1928 SOCKS5. golang.org/x/net/proxy sends ATYP=0x03 (domain name)
// directly to the SOCKS5 server whenever targetAddr's host is not an IP literal, avoiding local DNS.
func dialSOCKS5Proxy(ctx context.Context, baseDialer *net.Dialer, pu *url.URL, dialHost, proxyRaw, targetAddr string) (net.Conn, error) {
	var auth *proxy.Auth
	if pu.User != nil {
		pw, _ := pu.User.Password()
		auth = &proxy.Auth{User: pu.User.Username(), Password: pw}
	}
	dialer, err := proxy.SOCKS5("tcp", dialHost, auth, baseDialer)
	if err != nil {
		return nil, newProxyError("PROXY_UNREACHABLE", "socks5 proxy init failed", proxyRaw, err)
	}
	var conn net.Conn
	if ctxDialer, ok := dialer.(proxy.ContextDialer); ok {
		conn, err = ctxDialer.DialContext(ctx, "tcp", targetAddr)
	} else {
		conn, err = dialer.Dial("tcp", targetAddr)
	}
	if err != nil {
		return nil, newProxyError("PROXY_UNREACHABLE", "socks5 proxy dial failed", proxyRaw, err)
	}
	return conn, nil
}

func dialHTTPConnectProxy(
	ctx context.Context,
	baseDialer *net.Dialer,
	pu *url.URL,
	dialHost, proxyRaw, targetAddr string,
	proxyInsecureTLS bool,
) (net.Conn, error) {
	conn, err := baseDialer.DialContext(ctx, "tcp", dialHost)
	if err != nil {
		return nil, newProxyError("PROXY_UNREACHABLE", "http proxy dial failed", proxyRaw, err)
	}
	if strings.EqualFold(pu.Scheme, "https") {
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName:         pu.Hostname(),
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: proxyInsecureTLS,
		})
		if hErr := tlsConn.HandshakeContext(ctx); hErr != nil {
			_ = conn.Close()
			return nil, newProxyError("PROXY_UNREACHABLE", "https proxy TLS handshake failed", proxyRaw, hErr)
		}
		conn = tlsConn
	}
	if cErr := performHTTPConnect(ctx, conn, pu, targetAddr); cErr != nil {
		_ = conn.Close()
		return nil, newProxyError("PROXY_UNREACHABLE", "http proxy CONNECT failed", proxyRaw, cErr)
	}
	return conn, nil
}

func performHTTPConnect(ctx context.Context, conn net.Conn, pu *url.URL, targetAddr string) error {
	deadline := time.Now().Add(dialTimeout)
	if dl, ok := ctx.Deadline(); ok {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	var sb strings.Builder
	sb.WriteString("CONNECT ")
	sb.WriteString(targetAddr)
	sb.WriteString(" HTTP/1.1\r\nHost: ")
	sb.WriteString(targetAddr)
	sb.WriteString("\r\nProxy-Connection: Keep-Alive\r\n")
	if pu.User != nil {
		pw, _ := pu.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(pu.User.Username() + ":" + pw))
		sb.WriteString("Proxy-Authorization: Basic ")
		sb.WriteString(cred)
		sb.WriteString("\r\n")
	}
	sb.WriteString("\r\n")

	if _, err := io.WriteString(conn, sb.String()); err != nil {
		return fmt.Errorf("connect write: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		return fmt.Errorf("connect read: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("proxy rejected CONNECT with HTTP %d", resp.StatusCode)
	}
	return nil
}

func dialUtlsConn(
	ctx context.Context,
	proxyRaw, addr, profileName string,
	alpnOverride []string,
	insecureSkipVerify bool,
	rewriteProxyAddr func(string) string,
) (*utls.UConn, error) {
	rawConn, err := dialThroughProxy(ctx, proxyRaw, addr, insecureSkipVerify, rewriteProxyAddr)
	if err != nil {
		return nil, err
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		host = addr
	}
	uConn, err := wrapUtlsClient(rawConn, host, profileName, alpnOverride, insecureSkipVerify)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	if err := uConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("utls handshake failed: %w", err)
	}
	return uConn, nil
}

func wrapUtlsClient(
	rawConn net.Conn,
	host, profileName string,
	alpnOverride []string,
	insecureSkipVerify bool,
) (*utls.UConn, error) {
	helloID, resolved := resolveClientHello(profileName)
	baseCfg := &utls.Config{
		ServerName:         host,
		MinVersion:         utls.VersionTLS12,
		InsecureSkipVerify: insecureSkipVerify,
	}
	if resolved == "golang" {
		baseCfg.NextProtos = alpnOverride
		return utls.UClient(rawConn, baseCfg, utls.HelloGolang), nil
	}
	spec, err := utls.UTLSIdToSpec(helloID)
	if err != nil {
		return nil, fmt.Errorf("utls spec init: %w", err)
	}
	sanitizeClientHelloSpec(&spec, alpnOverride)
	uConn := utls.UClient(rawConn, baseCfg, utls.HelloCustom)
	if err := uConn.ApplyPreset(&spec); err != nil {
		return nil, fmt.Errorf("utls preset apply: %w", err)
	}
	return uConn, nil
}

func sanitizeClientHelloSpec(spec *utls.ClientHelloSpec, alpnOverride []string) {
	foundALPN := false
	for _, ext := range spec.Extensions {
		switch e := ext.(type) {
		case *utls.ALPNExtension:
			if len(alpnOverride) > 0 {
				e.AlpnProtocols = alpnOverride
				foundALPN = true
			}
		case *utls.SupportedCurvesExtension:
			e.Curves = filterSupportedCurves(e.Curves)
		case *utls.KeyShareExtension:
			e.KeyShares = filterSupportedKeyShares(e.KeyShares)
		}
	}
	if len(alpnOverride) > 0 && !foundALPN {
		spec.Extensions = append(spec.Extensions, &utls.ALPNExtension{AlpnProtocols: alpnOverride})
	}
}

func filterSupportedCurves(in []utls.CurveID) []utls.CurveID {
	out := make([]utls.CurveID, 0, len(in))
	hasReal := false
	for _, c := range in {
		if isSupportedCurve(c) {
			out = append(out, c)
			hasReal = true
		} else if isGREASEValue(uint16(c)) {
			out = append(out, c)
		}
	}
	if !hasReal {
		return []utls.CurveID{utls.X25519, utls.CurveP256, utls.CurveP384}
	}
	return out
}

func filterSupportedKeyShares(in []utls.KeyShare) []utls.KeyShare {
	out := make([]utls.KeyShare, 0, len(in))
	hasReal := false
	for _, ks := range in {
		if isSupportedCurve(ks.Group) {
			out = append(out, ks)
			hasReal = true
		} else if isGREASEValue(uint16(ks.Group)) {
			out = append(out, ks)
		}
	}
	if !hasReal {
		return []utls.KeyShare{{Group: utls.X25519}}
	}
	return out
}

func isSupportedCurve(c utls.CurveID) bool {
	return c == utls.X25519 || c == utls.CurveP256 || c == utls.CurveP384 || c == utls.CurveP521
}

func isGREASEValue(v uint16) bool {
	return v == utls.GREASE_PLACEHOLDER || ((v&0x0f0f) == 0x0a0a && (v>>8) == (v&0xff))
}
