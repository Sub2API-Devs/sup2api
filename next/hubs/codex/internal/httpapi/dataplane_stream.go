package httpapi

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
)

type sseFailureDetector struct {
	requireTerminal bool
	failed          bool
	sawTerminal     bool
	discardingLine  bool
	curOverflow     bool
	hasData         bool
	curEvent        string
	curData         []byte
	tail            []byte
}

func (d *sseFailureDetector) feed(chunk []byte) {
	for !d.failed && len(chunk) > 0 {
		chunk = d.consumeChunkStep(chunk)
	}
	if d.failed {
		d.tail = nil
		d.curData = nil
	}
}

func (d *sseFailureDetector) consumeChunkStep(chunk []byte) []byte {
	if d.discardingLine {
		nl := bytes.IndexByte(chunk, '\n')
		if nl < 0 {
			return nil
		}
		d.discardingLine = false
		return chunk[nl+1:]
	}
	nl := bytes.IndexByte(chunk, '\n')
	if nl < 0 {
		if len(d.tail)+len(chunk) > maxSSEEventBytes {
			d.discardingLine, d.curOverflow, d.tail = true, true, nil
			return nil
		}
		d.tail = append(d.tail, chunk...)
		return nil
	}
	prefix, rest := chunk[:nl], chunk[nl+1:]
	if len(d.tail)+len(prefix) > maxSSEEventBytes {
		d.curOverflow, d.tail = true, nil
		return rest
	}
	rawLine := prefix
	if len(d.tail) > 0 {
		d.tail = append(d.tail, prefix...)
		rawLine = d.tail
	}
	d.processLine(bytes.TrimSuffix(rawLine, []byte{'\r'}))
	d.tail = resetSSEBuf(d.tail)
	return rest
}

func resetSSEBuf(buf []byte) []byte {
	if cap(buf) > 64*1024 {
		return nil
	}
	return buf[:0]
}

func (d *sseFailureDetector) processLine(line []byte) {
	if len(line) == 0 {
		d.dispatchEvent()
		return
	}
	if line[0] == ':' {
		return
	}
	if rest, ok := bytes.CutPrefix(line, []byte("event:")); ok {
		ev := string(bytes.TrimSpace(rest))
		d.curEvent = ev
		if isSSEFailureType(ev) {
			d.failed = true
		}
		return
	}
	if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
		d.appendEventData(bytes.TrimPrefix(rest, []byte{' '}))
	}
}

func (d *sseFailureDetector) appendEventData(part []byte) {
	if d.curOverflow {
		return
	}
	if len(d.curData)+len(part)+1 > maxSSEEventBytes {
		d.curOverflow = true
		d.curData = nil
		return
	}
	if d.hasData {
		d.curData = append(d.curData, '\n')
	}
	d.curData = append(d.curData, part...)
	d.hasData = true
}

func (d *sseFailureDetector) dispatchEvent() {
	evName, hasData, overflow, data := d.curEvent, d.hasData, d.curOverflow, d.curData
	d.curEvent, d.hasData, d.curOverflow = "", false, false
	d.curData = resetSSEBuf(d.curData)
	if isSSEFailureType(evName) || (overflow && (d.requireTerminal || hasData || evName != "")) {
		d.failed = true
		return
	}
	if !hasData {
		return
	}
	payload := bytes.TrimSpace(data)
	if !isCompleteJSONObject(payload) {
		if isSSETerminalSuccessType(evName) {
			d.failed = true
		}
		return
	}
	evType := strings.TrimSpace(gjson.GetBytes(payload, "type").Str)
	if evType == "" {
		evType = evName
	}
	if isSSEFailureType(evType) {
		d.failed = true
	} else if isSSETerminalSuccessType(evType) {
		d.sawTerminal = true
	}
}

func (d *sseFailureDetector) finish() bool {
	if !d.failed {
		d.inspectPendingFailure()
	}
	d.tail = nil
	d.curData = nil
	if d.failed {
		return true
	}
	return d.requireTerminal && !d.sawTerminal
}

func (d *sseFailureDetector) inspectPendingFailure() {
	if (d.curOverflow && (d.requireTerminal || d.hasData || d.curEvent != "")) ||
		isSSEFailureType(d.curEvent) ||
		(d.hasData && hasSSEFailurePayloadType(d.curData)) {
		d.failed = true
		return
	}
	if len(d.tail) == 0 {
		return
	}
	line := bytes.TrimSpace(bytes.TrimSuffix(d.tail, []byte{'\r'}))
	if rest, ok := bytes.CutPrefix(line, []byte("event:")); ok {
		d.failed = isSSEFailureType(string(bytes.TrimSpace(rest)))
		return
	}
	if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok && hasSSEFailurePayloadType(rest) {
		d.failed = true
	}
}

func isCompleteJSONObject(payload []byte) bool {
	return len(payload) >= 2 && payload[0] == '{' && payload[len(payload)-1] == '}' && gjson.ValidBytes(payload)
}

func hasSSEFailurePayloadType(raw []byte) bool {
	payload := bytes.TrimSpace(raw)
	return len(payload) > 0 && isSSEFailureType(gjson.GetBytes(payload, "type").Str)
}

func isSSEFailureType(typ string) bool {
	t := strings.TrimSpace(typ)
	return strings.EqualFold(t, "error") || strings.EqualFold(t, "response.failed")
}

func isSSETerminalSuccessType(typ string) bool {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "response.completed", "response.incomplete", "response.done",
		"image_generation.completed", "image_edit.completed":
		return true
	default:
		return false
	}
}

func isEventStreamHeaders(h http.Header) bool {
	for k, vals := range h {
		if strings.EqualFold(strings.TrimSpace(k), "content-type") &&
			strings.Contains(strings.ToLower(strings.Join(vals, ",")), "text/event-stream") {
			return true
		}
	}
	return false
}

func copyUpstreamResponseHeaders(dst, src http.Header) {
	for k, vals := range src {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "" || hopByHopResponseHeaders[lower] {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func clipErrorSnippet(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > maxErrorTeeBytes {
		return append([]byte(nil), raw[:maxErrorTeeBytes]...)
	}
	return append([]byte(nil), raw...)
}

func statusFromDataplaneError(err error) int {
	if engine.IsAuthRejected(err) {
		return http.StatusUnauthorized
	}
	return 0
}

// bufferRefusalBody returns the start of a 403 or 429 body, which decides how the answer is passed on. The body itself
// stays complete.
func bufferRefusalBody(res *engine.UpstreamHTTPResult) []byte {
	if res == nil || (res.StatusCode != http.StatusTooManyRequests && res.StatusCode != http.StatusForbidden) {
		return nil
	}
	if len(res.BodyBytes) > 0 {
		return clipErrorSnippet(res.BodyBytes)
	}
	if res.Body == nil {
		return nil
	}
	origBody := res.Body
	raw, err := io.ReadAll(io.LimitReader(origBody, maxControlBodyBytes+1))
	if err == nil && len(raw) <= maxControlBodyBytes {
		_ = origBody.Close()
		res.Body = nil
		res.BodyBytes = raw
		return clipErrorSnippet(raw)
	}
	res.Body = struct {
		io.Reader
		io.Closer
	}{
		Reader: io.MultiReader(bytes.NewReader(raw), origBody),
		Closer: origBody,
	}
	return clipErrorSnippet(raw)
}

func (s *Server) maybeApplyRateLimitShieldWithBody(
	c *gin.Context,
	acc engine.AccountRuntimeInfo,
	statusCode int,
	headers http.Header,
	bodyPrefix []byte,
) bool {
	if statusCode != http.StatusTooManyRequests || acc.ID <= 0 || s.eng == nil {
		return false
	}
	if !s.eng.ShouldShieldRateLimit429WithPayload(c.Request.Context(), acc, headers, clipErrorSnippet(bodyPrefix)) {
		return false
	}
	c.Header(engine.HeaderRateLimitShield, engine.RateLimitShieldAutoReset)
	return true
}

func streamUpstreamHTTPResponse(c *gin.Context, res *engine.UpstreamHTTPResult) ([]byte, bool) {
	copyUpstreamResponseHeaders(c.Writer.Header(), res.Headers)
	c.Writer.WriteHeader(res.StatusCode)

	captureErr := res.StatusCode < 200 || res.StatusCode >= 300
	isSSE := !captureErr && isEventStreamHeaders(res.Headers)
	flusher, canFlush := c.Writer.(http.Flusher)
	if len(res.BodyBytes) > 0 && res.Body == nil {
		_, _ = c.Writer.Write(res.BodyBytes)
		if canFlush {
			flusher.Flush()
		}
		det := sseFailureDetector{requireTerminal: isSSE}
		if !captureErr {
			det.feed(res.BodyBytes)
		}
		if captureErr {
			return clipErrorSnippet(res.BodyBytes), det.finish()
		}
		return nil, det.finish()
	}
	if res.Body == nil {
		if canFlush {
			flusher.Flush()
		}
		return nil, isSSE
	}
	return copyStreamingResponseBody(c.Writer, res.Body, flusher, canFlush, captureErr, isSSE)
}

func copyStreamingResponseBody(w io.Writer, body io.Reader, flusher http.Flusher, canFlush, captureErr, isSSE bool) ([]byte, bool) {
	var errPreview []byte
	if captureErr {
		errPreview = make([]byte, 0, 1024)
	}
	det := sseFailureDetector{requireTerminal: isSSE}
	buf := make([]byte, streamChunkSize)
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			errPreview = appendBoundedPreview(errPreview, chunk, captureErr)
			if !captureErr {
				det.feed(chunk)
			}
			if _, writeErr := w.Write(chunk); writeErr != nil {
				return errPreview, true
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			brokenRead := !errors.Is(readErr, io.EOF)
			return errPreview, brokenRead || det.finish()
		}
	}
}

func appendBoundedPreview(dst, chunk []byte, capture bool) []byte {
	if !capture || len(dst) >= maxErrorTeeBytes {
		return dst
	}
	rem := maxErrorTeeBytes - len(dst)
	if len(chunk) > rem {
		chunk = chunk[:rem]
	}
	return append(dst, chunk...)
}
