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

const maxImageBodyBytes = 64 << 20

// poolKey isolates upstream connections per cookie scope (account) and proxy.
type poolKey struct {
	scope string
	proxy string
}

func (h *Handler) serveHTTPCall(w http.ResponseWriter, r *http.Request, spec requestSpec) {
	resp, err := h.sendUpstream(r.Context(), spec, r.Body)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	h.emitHeaders("http", spec, resp.StatusCode, resp.Header, "")

	if event := spec.header(imageStreamHeader); event != "" && resp.StatusCode/100 == 2 {
		serveImageStream(w, resp, event)
		return
	}
	setResponseMeta(w, resp.StatusCode, resp.Proto, resp.Header)
	w.WriteHeader(http.StatusOK)
	if err := copyFlushing(w, resp.Body); err != nil {
		// Break the local answer the way the bridge does when the upstream stream breaks.
		panic(http.ErrAbortHandler)
	}
}

func (h *Handler) sendUpstream(ctx context.Context, spec requestSpec, body io.Reader) (*http.Response, error) {
	client, err := h.client(spec)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	header := spec.upstreamHeader()
	if strings.EqualFold(header.Get("Content-Encoding"), "zstd") {
		if raw, err = decodeBody(bytes.NewReader(raw), "zstd"); err != nil {
			return nil, err
		}
		header.Del("Content-Encoding")
	}
	req, err := http.NewRequestWithContext(ctx, spec.Method, spec.URL, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header = header
	return client.Do(req)
}

func (h *Handler) client(spec requestSpec) (*http.Client, error) {
	tr, err := h.transport(spec)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: tr}
	if !spec.FollowRedirects {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return client, nil
}

func (h *Handler) transport(spec requestSpec) (*http.Transport, error) {
	proxy, err := parseProxy(spec.Proxy)
	if err != nil {
		return nil, err
	}
	key := poolKey{scope: spec.CookieScope, proxy: spec.Proxy}
	h.mu.Lock()
	defer h.mu.Unlock()
	if tr := h.transports[key]; tr != nil {
		return tr, nil
	}
	tr := &http.Transport{DisableCompression: true, DisableKeepAlives: spec.Ephemeral}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
	}
	if !spec.Ephemeral {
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

func serveImageStream(w http.ResponseWriter, resp *http.Response, event string) {
	decoded, err := decodeBody(resp.Body, resp.Header.Get("Content-Encoding"))
	if err != nil {
		writeError(w, http.StatusBadGateway, "read upstream image response: "+err.Error())
		return
	}
	sse, err := formatImagesSSE(decoded, event)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	header := resp.Header.Clone()
	header.Del("Content-Length")
	header.Del("Content-Encoding")
	header.Set("Content-Type", "text/event-stream")
	setResponseMeta(w, resp.StatusCode, resp.Proto, header)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(sse)
}

func decodeBody(r io.Reader, encoding string) ([]byte, error) {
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
	out, err := io.ReadAll(io.LimitReader(r, maxImageBodyBytes+1))
	if err == nil && len(out) > maxImageBodyBytes {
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
