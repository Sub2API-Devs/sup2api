package bridge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const maxDirectImageBodyBytes int64 = 64 << 20

func (d *DirectHTTPClient) doHTTP(ctx context.Context, spec CallSpec) (*http.Response, error) {
	scope, ephemeral := ResolveCookieScope(spec.AccountID, spec.CookieScope, spec.Ephemeral)
	cl, viaProxy, release, err := d.acquireClient(scope, spec.ProxyURL, ephemeral, spec.FollowRedirects)
	if err != nil {
		return nil, err
	}

	rawPairs := collectSpecHeaders(spec.Headers, spec.HeaderPairs, httpOwned)
	imageStreamEvent := strings.TrimSpace(lookupPairCI(rawPairs, imageStreamHeader))
	hadAcceptEncoding := strings.TrimSpace(lookupPairCI(rawPairs, "accept-encoding")) != ""
	ct := lookupPairCI(rawPairs, "content-type")
	ce := lookupPairCI(rawPairs, "content-encoding")

	bodyToSend := spec.Body
	compressed := false
	if ShouldCompressZstd(spec.Method, spec.URL, ct, ce, bodyToSend) {
		bodyToSend = CompressZstd(bodyToSend)
		compressed = true
	}

	method := strings.TrimSpace(spec.Method)
	if method == "" {
		method = http.MethodGet
	}
	var bodyReader io.Reader
	if len(bodyToSend) > 0 {
		bodyReader = bytes.NewReader(bodyToSend)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, spec.URL, bodyReader)
	if err != nil {
		release()
		return nil, err
	}
	if err := validateDirectTargetURL(ctx, d.lookupNetIP, hreq.URL, d.allowPrivate, viaProxy); err != nil {
		release()
		return nil, err
	}
	applyDirectHeaders(hreq.Header, rawPairs, false)
	if compressed {
		hreq.Header.Set("Content-Encoding", "zstd")
	}

	resp, err := cl.Do(hreq)
	if err != nil {
		release()
		return nil, err
	}

	decode := !hadAcceptEncoding
	if spec.DecodeBody != nil {
		decode = *spec.DecodeBody
	}
	return wrapDirectHTTPResponse(hreq, resp, release, decode, imageStreamEvent)
}

func wrapDirectHTTPResponse(
	req *http.Request,
	resp *http.Response,
	release func(),
	decode bool,
	imageStreamEvent string,
) (*http.Response, error) {
	base := &bridgeBody{ReadCloser: resp.Body, cancel: release}
	upHeader := resp.Header.Clone()
	bodyReader, uncompressed, err := wrapDecodedBody(base, upHeader, decode || imageStreamEvent != "")
	if err != nil {
		return nil, err
	}
	if imageStreamEvent != "" && resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return buildDirectImageSSEResponse(req, resp, upHeader, bodyReader, imageStreamEvent)
	}

	cl := resolveDirectContentLength(resp.ContentLength, uncompressed, upHeader.Get("Content-Length"))
	out := *resp
	out.Header = upHeader
	out.Body = bodyReader
	out.ContentLength = cl
	out.Uncompressed = uncompressed
	out.Request = req
	return &out, nil
}

func buildDirectImageSSEResponse(
	req *http.Request,
	resp *http.Response,
	upHeader http.Header,
	bodyReader io.ReadCloser,
	imageStreamEvent string,
) (*http.Response, error) {
	defer bodyReader.Close()
	decodedBytes, readErr := io.ReadAll(io.LimitReader(bodyReader, maxDirectImageBodyBytes+1))
	if readErr != nil {
		return nil, fmt.Errorf("read upstream image response: %w", readErr)
	}
	if int64(len(decodedBytes)) > maxDirectImageBodyBytes {
		return nil, fmt.Errorf("upstream image response exceeds %d bytes limit", maxDirectImageBodyBytes)
	}
	sseBytes, sseErr := FormatImagesSSEBody(decodedBytes, imageStreamEvent)
	if sseErr != nil {
		return nil, sseErr
	}
	upHeader.Set("Content-Type", "text/event-stream")
	if upHeader.Get("Cache-Control") == "" {
		upHeader.Set("Cache-Control", "no-cache")
	}
	upHeader.Del("Content-Length")
	upHeader.Del("Content-Encoding")
	out := *resp
	out.Header = upHeader
	out.Body = io.NopCloser(bytes.NewReader(sseBytes))
	out.ContentLength = int64(len(sseBytes))
	out.Request = req
	return &out, nil
}

func resolveDirectContentLength(fallback int64, uncompressed bool, rawCL string) int64 {
	if uncompressed {
		return -1
	}
	if rawCL != "" {
		if n, err := strconv.ParseInt(rawCL, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return fallback
}

func (d *DirectHTTPClient) roundTripWS(req *http.Request, accountID int64, proxyURL, cookieScope string, ephemeral bool) (*http.Response, error) {
	scope, eph := ResolveCookieScope(accountID, cookieScope, ephemeral)
	releaseWS, err := d.acquireWSConn(scope, req.Header.Get(wsMaxConnsHeader))
	if err != nil {
		return nil, err
	}
	cl, viaProxy, releaseClient, err := d.acquireClient(scope, proxyURL, eph, false)
	if err != nil {
		releaseWS()
		return nil, err
	}
	releaseAll := func() {
		releaseWS()
		releaseClient()
	}
	httpURL, err := wsURLToHTTP(req.URL.String())
	if err != nil {
		releaseAll()
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(req.Context(), http.MethodGet, httpURL, nil)
	if err != nil {
		releaseAll()
		return nil, err
	}
	if err := validateDirectTargetURL(req.Context(), d.lookupNetIP, hreq.URL, d.allowPrivate, viaProxy); err != nil {
		releaseAll()
		return nil, err
	}
	copyDirectWSHeaders(hreq.Header, req.Header)
	resp, err := cl.Do(hreq)
	if err != nil {
		releaseAll()
		return nil, err
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		rwc, ok := resp.Body.(io.ReadWriteCloser)
		if !ok {
			_ = resp.Body.Close()
			releaseAll()
			return nil, fmt.Errorf("direct websocket connection is not writable (%T)", resp.Body)
		}
		resp.Body = &upgradedConn{ReadWriteCloser: rwc, cancel: releaseAll}
		return resp, nil
	}
	releaseWS()
	return wrapDirectHTTPResponse(req, resp, releaseClient, true, "")
}

func copyDirectWSHeaders(dst, src http.Header) {
	for k, vals := range src {
		if isInternalSub2APIHeader(k) {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func applyDirectHeaders(dst http.Header, pairs [][2]string, keepWS bool) {
	for _, kv := range pairs {
		lower := strings.ToLower(strings.TrimSpace(kv[0]))
		if lower == "" || isInternalSub2APIHeader(lower) {
			continue
		}
		if !keepWS && httpOwned(lower) {
			continue
		}
		dst.Add(kv[0], kv[1])
	}
}

func wsURLToHTTP(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "wss", "https":
		u.Scheme = "https"
	case "ws", "http":
		u.Scheme = "http"
	default:
		return "", fmt.Errorf("unsupported websocket url scheme %q", u.Scheme)
	}
	return u.String(), nil
}
