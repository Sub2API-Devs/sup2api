package httpapi

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

type sseFailureDetector struct {
	requireTerminal bool
	failed          bool
	reported        bool // the upstream delivered an error event of its own
	oversized       bool // an event was too large to inspect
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
		d.curEvent = string(bytes.TrimSpace(rest))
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
	if isSSEFailureType(evName) {
		d.failed, d.reported = true, true
		return
	}
	if overflow && (d.requireTerminal || hasData || evName != "") {
		d.failed, d.oversized = true, true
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
		d.failed, d.reported = true, true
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

// needsErrorEvent reports, after finish, whether the caller still has to be told that the stream is broken: it got
// neither the end of the answer nor an error event. Behind an event too large to inspect the end cannot be judged.
func (d *sseFailureDetector) needsErrorEvent(cutOff bool) bool {
	return d.requireTerminal && !d.sawTerminal && !d.reported && (cutOff || !d.oversized)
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
		if lower == "" || lower == "content-length" || lower == "set-cookie" || hubcore.IsHopByHopHeader(lower) {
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
	raw, err := io.ReadAll(io.LimitReader(origBody, maxRefusalBodyBytes+1))
	if err == nil && len(raw) <= maxRefusalBodyBytes {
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

// streamResult is what passing an upstream answer on brought to light.
type streamResult struct {
	errSnippet []byte // start of the body of a refused call
	failed     bool   // no complete answer was delivered
	broken     error  // the upstream ended the answer early, through no act of the caller
}

func streamUpstreamHTTPResponse(c *gin.Context, res *engine.UpstreamHTTPResult) streamResult {
	copyUpstreamResponseHeaders(c.Writer.Header(), res.Headers)
	c.Writer.WriteHeader(res.StatusCode)
	body := io.Reader(res.Body)
	if res.Body == nil {
		body = bytes.NewReader(res.BodyBytes)
	}
	if len(res.BodyBytes) == 0 {
		c.Writer.Flush()
	}

	ok := res.StatusCode >= 200 && res.StatusCode < 300
	det := sseFailureDetector{requireTerminal: ok && isEventStreamHeaders(res.Headers)}
	out, readErr, writeErr := copyStreamingResponseBody(c.Writer, body, !ok, &det)
	unfinished := det.finish()
	out.failed = writeErr != nil || readErr != nil || unfinished
	if writeErr != nil || !ok || c.Request.Context().Err() != nil {
		return out
	}
	switch {
	case det.needsErrorEvent(readErr != nil):
		out.broken = cmp.Or(readErr, io.ErrUnexpectedEOF)
		_, _ = c.Writer.Write(hubhttp.BrokenSSEErrorFrame(hubhttp.BrokenStreamError()))
		c.Writer.Flush()
	case readErr != nil && !det.requireTerminal:
		out.broken = readErr
		hubhttp.AbortChunkedStream(c)
	}
	return out
}

// copyStreamingResponseBody passes body on piece by piece. A regular end is no readErr.
func copyStreamingResponseBody(w gin.ResponseWriter, body io.Reader, captureErr bool, det *sseFailureDetector) (out streamResult, readErr, writeErr error) {
	buf := make([]byte, streamChunkSize)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			out.errSnippet = appendBoundedPreview(out.errSnippet, buf[:n], captureErr)
			if !captureErr {
				det.feed(buf[:n])
			}
			if _, writeErr = w.Write(buf[:n]); writeErr != nil {
				return out, nil, writeErr
			}
			w.Flush()
		}
		if errors.Is(err, io.EOF) {
			return out, nil, nil
		}
		if err != nil {
			return out, err, nil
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
