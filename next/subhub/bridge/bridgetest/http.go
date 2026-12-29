package bridgetest

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const maxDecodedBodyBytes = 64 << 20

// poolKey isolates upstream connections per cookie scope (account) and proxy.
type poolKey struct {
	scope string
	proxy string
}

func (h *Handler) serveHTTPCall(w http.ResponseWriter, r *http.Request, call Call) {
	if h.opts.HTTP != nil && h.opts.HTTP(w, r, call) {
		return
	}
	resp, err := h.sendUpstream(r.Context(), call, r.Body)
	if err != nil {
		WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	h.emit(Event{Kind: EventHeaders, Transport: "http", Call: call, Status: resp.StatusCode, Header: resp.Header})

	if h.opts.HTTPAnswer != nil && h.opts.HTTPAnswer(w, call, resp) {
		return
	}
	SetResponseMeta(w, resp.StatusCode, resp.Proto, resp.Header)
	w.WriteHeader(http.StatusOK)
	if err := copyFlushing(w, resp.Body); err != nil {
		// Break the local answer the way the bridge does when the upstream stream breaks.
		panic(http.ErrAbortHandler)
	}
}

func (h *Handler) sendUpstream(ctx context.Context, call Call, body io.Reader) (*http.Response, error) {
	client, err := h.client(call)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	header := h.upstreamHeader(call)
	if strings.EqualFold(header.Get("Content-Encoding"), "zstd") {
		if raw, err = DecodeBody(bytes.NewReader(raw), "zstd"); err != nil {
			return nil, err
		}
		header.Del("Content-Encoding")
	}
	req, err := http.NewRequestWithContext(ctx, call.Method, call.URL, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header = header
	return client.Do(req)
}

func (h *Handler) client(call Call) (*http.Client, error) {
	tr, err := h.transport(call)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: tr}
	if !call.FollowRedirects {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return client, nil
}

func (h *Handler) transport(call Call) (*http.Transport, error) {
	proxy, err := parseProxy(call.Proxy)
	if err != nil {
		return nil, err
	}
	key := poolKey{scope: call.CookieScope, proxy: call.Proxy}
	h.mu.Lock()
	defer h.mu.Unlock()
	if tr := h.transports[key]; tr != nil {
		return tr, nil
	}
	tr := &http.Transport{DisableCompression: true, DisableKeepAlives: call.Ephemeral}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
	}
	if !call.Ephemeral {
		h.transports[key] = tr
	}
	return tr, nil
}

// parseProxy never quotes the proxy URL in its errors, which may carry credentials.
func parseProxy(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errors.New("invalid proxy URL")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	default:
		return nil, errors.New("unsupported proxy scheme")
	}
}

// DecodeBody reads a gzip, zstd or plain body, up to 64 MiB decoded.
func DecodeBody(r io.Reader, encoding string) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "gzip":
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	case "zstd":
		zr, err := zstd.NewReader(r)
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		r = zr
	}
	out, err := io.ReadAll(io.LimitReader(r, maxDecodedBodyBytes+1))
	if err == nil && len(out) > maxDecodedBodyBytes {
		err = errors.New("decoded body exceeds the size limit")
	}
	return out, err
}

// copyFlushing streams src and flushes every chunk, so SSE events arrive as the test upstream sends them.
func copyFlushing(w http.ResponseWriter, src io.Reader) error {
	flusher := http.NewResponseController(w)
	_ = flusher.Flush()
	buf := make([]byte, 32<<10)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
			_ = flusher.Flush()
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}
