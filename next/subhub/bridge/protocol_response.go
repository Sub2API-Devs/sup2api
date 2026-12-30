package bridge

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

func buildUpstreamResponse(
	req *http.Request,
	meta httpResponseMeta,
	body io.ReadCloser,
	cancel context.CancelFunc,
	decode bool,
) (*http.Response, error) {
	upHeader := restoreHeaders(meta.Headers)
	baseBody := &bridgeBody{ReadCloser: body, cancel: cancel}
	bodyReader, uncompressed, err := wrapDecodedBody(baseBody, upHeader, decode)
	if err != nil {
		return nil, err
	}
	cl := int64(-1)
	if !uncompressed {
		if n, parseErr := strconv.ParseInt(upHeader.Get("Content-Length"), 10, 64); parseErr == nil && n >= 0 {
			cl = n
		}
	}
	proto, major, minor := parseHTTPVersion(meta.Version)
	return &http.Response{
		Status:        statusLine(meta.Status),
		StatusCode:    meta.Status,
		Proto:         proto,
		ProtoMajor:    major,
		ProtoMinor:    minor,
		Header:        upHeader,
		Body:          bodyReader,
		ContentLength: cl,
		Uncompressed:  uncompressed,
		Request:       req,
	}, nil
}

func wrapDecodedBody(baseBody *bridgeBody, upHeader http.Header, decode bool) (io.ReadCloser, bool, error) {
	if !decode {
		return baseBody, false, nil
	}
	switch strings.ToLower(strings.TrimSpace(upHeader.Get("Content-Encoding"))) {
	case "gzip":
		gz, err := gzip.NewReader(baseBody)
		if err != nil {
			_ = baseBody.Close()
			return nil, false, fmt.Errorf("gzip response reader: %w", err)
		}
		upHeader.Del("Content-Encoding")
		upHeader.Del("Content-Length")
		return &decodedBodyReader{Reader: gz, closeFn: func() error {
			_ = gz.Close()
			return baseBody.Close()
		}}, true, nil
	case "zstd":
		zr, err := zstd.NewReader(baseBody)
		if err != nil {
			_ = baseBody.Close()
			return nil, false, fmt.Errorf("zstd response reader: %w", err)
		}
		upHeader.Del("Content-Encoding")
		upHeader.Del("Content-Length")
		return &decodedBodyReader{Reader: zr, closeFn: func() error {
			zr.Close()
			return baseBody.Close()
		}}, true, nil
	case "br":
		return lazilyDecoded(baseBody, upHeader, openBrotli), true, nil
	case "deflate":
		return lazilyDecoded(baseBody, upHeader, openDeflate), true, nil
	default:
		return baseBody, false, nil
	}
}

func lazilyDecoded(baseBody *bridgeBody, upHeader http.Header, open func(io.Reader) (io.Reader, error)) io.ReadCloser {
	upHeader.Del("Content-Encoding")
	upHeader.Del("Content-Length")
	return &decodedBodyReader{Reader: &lazyDecoder{src: baseBody, open: open}, closeFn: baseBody.Close}
}

func parseHTTPVersion(ver string) (proto string, major, minor int) {
	switch strings.ToUpper(strings.TrimSpace(ver)) {
	case "HTTP/2", "HTTP/2.0":
		return "HTTP/2.0", 2, 0
	case "HTTP/1.0":
		return "HTTP/1.0", 1, 0
	default:
		return "HTTP/1.1", 1, 1
	}
}

func statusLine(status int) string {
	line := strconv.Itoa(status)
	if text := http.StatusText(status); text != "" {
		line += " " + text
	}
	return line
}

func normalizeWebSocketURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("parse websocket url: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("unsupported websocket url scheme %q", u.Scheme)
	}
	return u.String(), nil
}

type bridgeBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (b *bridgeBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() {
		if b.cancel != nil {
			b.cancel()
		}
	})
	return err
}

type decodedBodyReader struct {
	io.Reader
	closeFn func() error
	once    sync.Once
	err     error
}

func (d *decodedBodyReader) Close() error {
	d.once.Do(func() {
		d.err = d.closeFn()
	})
	return d.err
}

type upgradedConn struct {
	io.ReadWriteCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (c *upgradedConn) Close() error {
	err := c.ReadWriteCloser.Close()
	c.once.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
	})
	return err
}
