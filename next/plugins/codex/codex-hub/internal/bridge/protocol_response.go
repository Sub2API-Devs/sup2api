package bridge

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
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
	default:
		return baseBody, false, nil
	}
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

// FormatImagesSSEBody converts a 2xx Codex /backend-api/codex/images/{generations,edits}
// JSON body into OpenAI image_generation.completed / image_edit.completed SSE events
// (matching next/codex-cli/src/server/images_sse.rs).
func FormatImagesSSEBody(decodedJSON []byte, eventName string) ([]byte, error) {
	evType, ok := parseImageStreamEventName(eventName)
	if !ok {
		return nil, fmt.Errorf("unsupported image stream event %q", eventName)
	}
	if !gjson.ValidBytes(decodedJSON) {
		return nil, errors.New("invalid JSON response from Codex images upstream")
	}
	root := gjson.ParseBytes(decodedJSON)
	if !root.IsObject() {
		return nil, errors.New("Codex images response is not a JSON object")
	}
	dataNode := root.Get("data")
	if !dataNode.IsArray() {
		return nil, errors.New("Codex images response missing data array")
	}
	items := dataNode.Array()
	usage := root.Get("usage")
	if len(items) == 0 {
		return formatEmptyImagesErrorSSE(usage), nil
	}
	return formatImagesItemsSSE(root, items, usage, evType), nil
}

func parseImageStreamEventName(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "image_generation.completed":
		return "image_generation.completed", true
	case "image_edit.completed":
		return "image_edit.completed", true
	default:
		return "", false
	}
}

func formatEmptyImagesErrorSSE(usage gjson.Result) []byte {
	payload := map[string]any{
		"type": "error",
		"error": map[string]any{
			"message": "the model finished without an image",
			"type":    "invalid_request_error",
		},
	}
	if usage.IsObject() {
		payload["usage"] = json.RawMessage(usage.Raw)
	}
	b, _ := json.Marshal(payload)
	return []byte("event: error\ndata: " + string(b) + "\n\n")
}

func formatImagesItemsSSE(root gjson.Result, items []gjson.Result, usage gjson.Result, evType string) []byte {
	createdAt := root.Get("created").Int()
	outFormat := strings.TrimSpace(root.Get("output_format").Str)
	if outFormat == "" {
		outFormat = "png"
	}
	bg := strings.TrimSpace(root.Get("background").Str)
	quality := strings.TrimSpace(root.Get("quality").Str)
	size := strings.TrimSpace(root.Get("size").Str)

	var out bytes.Buffer
	lastIdx := len(items) - 1
	for idx, item := range items {
		ev := buildImageSSEEventMap(item, evType, outFormat, bg, quality, size, createdAt, idx == lastIdx, usage)
		line, _ := json.Marshal(ev)
		out.WriteString("event: ")
		out.WriteString(evType)
		out.WriteString("\ndata: ")
		out.Write(line)
		out.WriteString("\n\n")
	}
	return out.Bytes()
}

func buildImageSSEEventMap(
	item gjson.Result,
	evType, outFormat, bg, quality, size string,
	createdAt int64,
	isLast bool,
	usage gjson.Result,
) map[string]any {
	ev := map[string]any{
		"type":          evType,
		"b64_json":      item.Get("b64_json").Str,
		"created_at":    createdAt,
		"output_format": outFormat,
	}
	if bg != "" {
		ev["background"] = bg
	}
	if quality != "" {
		ev["quality"] = quality
	}
	if size != "" {
		ev["size"] = size
	}
	if rp := strings.TrimSpace(item.Get("revised_prompt").Str); rp != "" {
		ev["revised_prompt"] = rp
	}
	if isLast && usage.IsObject() {
		ev["usage"] = json.RawMessage(usage.Raw)
	}
	return ev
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
