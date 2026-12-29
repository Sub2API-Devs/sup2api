package engine

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// maxAnswerBytes protects the Hub's memory: no answer and no stream event may be larger. It is an error, never a cut.
const maxAnswerBytes = 256 << 20

var errAnswerTooLarge = fmt.Errorf("upstream answer exceeds %d MiB / 上游响应超出大小上限", maxAnswerBytes>>20)

// streamRelay passes a v1internal SSE answer on and keeps track of what decides about its success.
type streamRelay struct {
	model       string
	accountsDir string
	write       func([]byte) error

	sanitizers map[int]*partSanitizer // candidate index
	wrote      bool                   // a frame reached the client, so the HTTP status is out
	verdict    answerVerdict
	terminal   bool             // finishReason or a blocked prompt
	withheld   []map[string]any // frames that show nothing and came before any answer: the call may still fail
}

// relayStream forwards a 2xx stream. An upstream failure is recorded and returned as hErr; before the first frame the
// caller can still answer with its HTTP status. err means that the client is gone.
func (e *Engine) relayStream(ctx context.Context, in GenerateInput, resp *http.Response, write func([]byte) error) (hErr *hubcore.HubError, err error) {
	relay := &streamRelay{model: in.Model, accountsDir: e.accountsDir(), write: write, sanitizers: map[int]*partSanitizer{}}
	err = relay.run(resp)
	var upstream *streamError
	if err == nil {
		return nil, nil
	}
	if gone := abandonedCall(ctx, err); gone != nil {
		return nil, gone
	}
	if errors.As(err, &upstream) {
		return e.persistClassifiedFailure(ctx, in.Account, classifyEmbeddedError(upstream.object, cmp.Or(in.UpstreamModel, in.Model)), !in.IsProbe), nil
	}
	return e.recordFailure(ctx, in, badUpstreamAnswer(err.Error())), nil
}

// streamError is an error object the upstream sent inside a 200 answer.
type streamError struct{ object map[string]any }

func (e *streamError) Error() string { return "upstream error inside the stream" }

func (r *streamRelay) run(resp *http.Response) error {
	body, err := decodedBody(resp)
	if err == nil {
		err = readSSE(body, maxAnswerBytes, r.event)
	}
	if err == nil && !r.verdict.complete() {
		err = errors.New("upstream stream ended without any answer / 上游流式响应为空")
	}
	if err == nil {
		err = r.sendWithheld()
	}
	if err == nil {
		return r.finish()
	}
	var we *clientWriteError
	if r.wrote && !errors.As(err, &we) {
		if wErr := r.writeHeld(""); wErr != nil {
			return wErr
		}
	}
	return err
}

// finish writes what is still held back. A stream that brought an answer but no finishReason gets one: it ended
// properly, and clients wait for it.
func (r *streamRelay) finish() error {
	if !r.terminal {
		return r.writeHeld("STOP")
	}
	return r.writeHeld("")
}

func (r *streamRelay) event(data []byte) error {
	var root map[string]any
	if json.Unmarshal(data, &root) != nil || root == nil {
		return errors.New("upstream stream was cut off inside an event / 上游流式响应中断，收到残缺的数据帧")
	}
	if object := embeddedError(root); object != nil {
		return &streamError{object: object}
	}
	resp := unwrapResponseMap(root)
	if strField(resp, "modelVersion") == "" && r.model != "" {
		resp["modelVersion"] = r.model
	}
	r.verdict.add(resp)
	final, filled := false, false
	cands, _ := resp["candidates"].([]any)
	for _, c := range cands {
		if cm, _ := c.(map[string]any); cm != nil {
			ends, shows := r.candidate(cm)
			final, filled = final || ends, filled || shows
		}
	}
	r.terminal = r.terminal || final || r.verdict.blocked
	if resp["usageMetadata"] != nil || final {
		ensureUsageMetadata(resp, "")
	}
	if !r.verdict.answered && !r.verdict.blocked && (final || !filled) {
		r.withheld = append(r.withheld, resp)
		return nil
	}
	if err := r.sendWithheld(); err != nil {
		return err
	}
	return r.send(resp)
}

func (r *streamRelay) sendWithheld() error {
	frames := r.withheld
	r.withheld = nil
	for _, frame := range frames {
		if err := r.send(frame); err != nil {
			return err
		}
	}
	return nil
}

// candidate sanitizes one candidate in place. It reports whether the candidate is finished and has parts to show.
func (r *streamRelay) candidate(cm map[string]any) (final, filled bool) {
	index := intField(cm, "index")
	san := r.sanitizers[index]
	if san == nil {
		san = newPartSanitizer(r.accountsDir)
		r.sanitizers[index] = san
	}
	content, _ := cm["content"].(map[string]any)
	parts, _ := content["parts"].([]any)
	parts = sanitizeParts(san, parts)
	final = strField(cm, "finishReason") != ""
	if final {
		parts = san.flush(parts)
	}
	if len(parts) == 0 {
		return final, false
	}
	if content == nil {
		content = map[string]any{"role": "model"}
		cm["content"] = content
	}
	content["parts"] = parts
	return final, true
}

// writeHeld sends the text the sanitizers still hold back, with finishReason unless that is empty.
func (r *streamRelay) writeHeld(finishReason string) error {
	cands := []any{}
	for _, index := range slices.Sorted(maps.Keys(r.sanitizers)) {
		parts := r.sanitizers[index].flush(nil)
		if len(parts) == 0 && finishReason == "" {
			continue
		}
		if parts == nil {
			parts = []any{textPart("", false)}
		}
		cand := map[string]any{"index": index, "content": map[string]any{"role": "model", "parts": parts}}
		if finishReason != "" {
			cand["finishReason"] = finishReason
		}
		cands = append(cands, cand)
	}
	if len(cands) == 0 {
		return nil
	}
	return r.send(map[string]any{"modelVersion": r.model, "candidates": cands})
}

func (r *streamRelay) send(resp map[string]any) error {
	frame, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	r.wrote = true
	if err := r.write(frame); err != nil {
		return &clientWriteError{err: err}
	}
	return nil
}

// readSSE calls event with the data of every event of an SSE stream, the last one included when the stream ends
// without the blank line after it.
func readSSE(body io.Reader, limit int, event func([]byte) error) error {
	reader := bufio.NewReaderSize(body, 64<<10)
	var data []byte
	flush := func() error {
		payload := bytes.TrimSpace(data)
		data = data[:0]
		if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
			return nil
		}
		return event(payload)
	}
	for {
		line, readErr := readLine(reader, limit-len(data))
		if after, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(append(data, bytes.TrimPrefix(after, []byte(" "))...), '\n')
		}
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		if len(line) == 0 || readErr == io.EOF {
			if err := flush(); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			return nil
		}
	}
}

// readLine returns the next line without its end.
func readLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		piece, err := reader.ReadSlice('\n')
		if len(line)+len(piece) > limit {
			return nil, errAnswerTooLarge
		}
		line = append(line, piece...)
		if err != bufio.ErrBufferFull {
			return bytes.TrimRight(line, "\r\n"), err
		}
	}
}

func decodedBody(resp *http.Response) (io.Reader, error) {
	if !strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		return resp.Body, nil
	}
	gr, err := gzip.NewReader(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("upstream gzip answer: %w", err)
	}
	return gr, nil
}

func readResponseBodyMaybeGzip(resp *http.Response, maxBytes int64) ([]byte, error) {
	body, err := decodedBody(resp)
	if errors.Is(err, io.EOF) {
		return nil, nil // an empty body, whatever its headers say
	}
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, errAnswerTooLarge
	}
	return raw, nil
}

// embeddedError returns the error object of a 200 answer, at the top or inside its response.
func embeddedError(root map[string]any) map[string]any {
	if object, _ := root["error"].(map[string]any); object != nil {
		return object
	}
	inner, _ := root["response"].(map[string]any)
	object, _ := inner["error"].(map[string]any)
	return object
}

var grpcHTTPStatus = map[string]int{
	"INVALID_ARGUMENT":    http.StatusBadRequest,
	"FAILED_PRECONDITION": http.StatusBadRequest,
	"OUT_OF_RANGE":        http.StatusBadRequest,
	"UNAUTHENTICATED":     http.StatusUnauthorized,
	"PERMISSION_DENIED":   http.StatusForbidden,
	"NOT_FOUND":           http.StatusNotFound,
	"RESOURCE_EXHAUSTED":  http.StatusTooManyRequests,
	"UNAVAILABLE":         http.StatusServiceUnavailable,
	"DEADLINE_EXCEEDED":   http.StatusGatewayTimeout,
}

func classifyEmbeddedError(object map[string]any, upstreamModel string) *ClassifiedFailure {
	status := intField(object, "code")
	if status < 400 || status > 599 {
		status = cmp.Or(grpcHTTPStatus[strings.ToUpper(strField(object, "status"))], http.StatusBadGateway)
	}
	body, _ := json.Marshal(map[string]any{"error": object})
	return ClassifyFailure(FailureInput{Status: status, ContentType: "application/json", Body: body, UpstreamModel: upstreamModel})
}
