package engine

import (
	"bufio"
	"bytes"
	"cmp"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

const (
	maxProbeErrorSnippet   = 320
	maxProbeOutputTextCap  = 8192
	maxProbeErrorBodyBytes = 16 * 1024
	maxProbeJSONBodyBytes  = 512 * 1024
	maxProbeImageBodyBytes = 16 << 20
	maxProbeSSEStreamBytes = 4 << 20
	maxProbeSSELineBytes   = 512 * 1024
)

type turnProbeAccumulator struct {
	deltaBuf        strings.Builder
	completedText   string
	responseModel   string
	inputTokens     int64
	outputTokens    int64
	reasoningTokens int64
	done            bool
	ok              bool
	errStatus       int
	errCode         string
	errMsg          string
	errHeaders      http.Header
	errBody         []byte
}

func (a *turnProbeAccumulator) markSucceeded() {
	if !a.done {
		a.done, a.ok = true, true
	}
}

func (a *turnProbeAccumulator) finalText() string {
	if a.deltaBuf.Len() > 0 {
		return a.deltaBuf.String()
	}
	return a.completedText
}

func (a *turnProbeAccumulator) appendDelta(delta string) {
	appendBoundedString(&a.deltaBuf, delta, maxProbeOutputTextCap)
}

func (a *turnProbeAccumulator) captureModelAndUsage(payload []byte) {
	if m := strings.TrimSpace(cmp.Or(gjson.GetBytes(payload, "response.model").Str, gjson.GetBytes(payload, "model").Str)); m != "" {
		a.responseModel = m
	}
	u := gjson.GetBytes(payload, "response.usage")
	if !u.IsObject() {
		u = gjson.GetBytes(payload, "usage")
	}
	if !u.IsObject() {
		return
	}
	inTok, outTok, reasTok := extractUsageTokens(u)
	if u.Get("input_tokens").Exists() {
		a.inputTokens = inTok
	}
	if u.Get("output_tokens").Exists() {
		a.outputTokens = outTok
	}
	if u.Get("output_tokens_details.reasoning_tokens").Exists() {
		a.reasoningTokens = reasTok
	}
}

func (a *turnProbeAccumulator) applyEvent(payload []byte, forceError bool) bool {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		if forceError {
			a.recordFailure(payload, "error")
			return true
		}
		return false
	}
	a.captureModelAndUsage(payload)
	evType := strings.TrimSpace(gjson.GetBytes(payload, "type").Str)
	if forceError && evType == "" {
		evType = "error"
	}
	switch evType {
	case "response.output_text.delta":
		a.appendDelta(gjson.GetBytes(payload, "delta").Str)
		return false
	case "response.output_text.done":
		if a.deltaBuf.Len() == 0 {
			a.completedText = cmp.Or(a.completedText, gjson.GetBytes(payload, "text").Str)
		}
		return false
	case "response.completed", "response.done", "response.incomplete":
		if a.deltaBuf.Len() == 0 {
			a.completedText = cmp.Or(extractCompletedOutputText(payload), a.completedText)
		}
		a.done, a.ok = true, true
		return true
	case "error", "response.failed":
		a.recordFailure(payload, evType)
		return true
	default:
		return false
	}
}

func (a *turnProbeAccumulator) recordFailure(payload []byte, evType string) {
	code, msg := extractUpstreamErrorCodeAndText(payload)
	a.done, a.ok = true, false
	a.errCode = cmp.Or(code, "upstream_stream_error")
	a.errMsg = cmp.Or(msg, "upstream stream failed ("+evType+")")
	a.errStatus = extractEventErrorStatus(payload, code)
	a.errHeaders = extractEventErrorHeaders(payload)
	a.errBody = wrapEventErrorBody(payload)
}

func (a *turnProbeAccumulator) finalizeWSReadError(effModel, upModel, proxyURL string, creds AccountCredentials, err error) *TestAccountResult {
	res := newProbeTransportFailure(proxyURL, creds, "ws", effModel, err)
	res.ResponseModel = cmp.Or(a.responseModel, strings.TrimSpace(upModel))
	res.OutputText = a.finalText()
	res.InputTokens = a.inputTokens
	res.OutputTokens = a.outputTokens
	res.ReasoningTokens = a.reasoningTokens
	return res
}

func (a *turnProbeAccumulator) toResult(
	transport, effModel, upModel string,
	defaultStatus int,
	defaultHeaders http.Header,
	proxyURL string,
	creds AccountCredentials,
) *TestAccountResult {
	out := &TestAccountResult{
		OK:              a.ok,
		StatusCode:      defaultStatus,
		Transport:       transport,
		Model:           effModel,
		ResponseModel:   cmp.Or(a.responseModel, strings.TrimSpace(upModel)),
		OutputText:      a.finalText(),
		InputTokens:     a.inputTokens,
		OutputTokens:    a.outputTokens,
		ReasoningTokens: a.reasoningTokens,
	}
	if a.ok {
		return out
	}
	if a.errStatus > 0 {
		out.StatusCode = a.errStatus
	} else if transport == "ws" && out.StatusCode == http.StatusOK {
		out.StatusCode = http.StatusBadGateway
	}
	out.ErrorCode = cmp.Or(a.errCode, defaultHTTPErrorCode(out.StatusCode))
	out.ErrorMessage = clipRedactedProbeError(a.errMsg, proxyURL, creds)
	out.ResponseHeaders = a.errHeaders
	if len(out.ResponseHeaders) == 0 {
		out.ResponseHeaders = defaultHeaders
	}
	out.ErrorBody = a.errBody
	return out
}

func parseNativeImageProbeResponse(res *UpstreamHTTPResult, effModel, proxyURL string, creds AccountCredentials) *TestAccountResult {
	const transport = "images_http"
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return buildHTTPFailureProbeResult(res, transport, effModel, proxyURL, creds)
	}
	raw := readProbeResultBytes(res, maxProbeImageBodyBytes)
	respModel := cmp.Or(strings.TrimSpace(gjson.GetBytes(raw, "model").Str), strings.TrimSpace(res.UpstreamModel))
	inTok, outTok, reasTok := extractUsageTokens(gjson.GetBytes(raw, "usage"))
	hasB64 := strings.TrimSpace(gjson.GetBytes(raw, "data.0.b64_json").Str) != ""
	errObj := gjson.GetBytes(raw, "error")
	hasErr := errObj.Exists() && errObj.Type != gjson.Null
	if hasB64 || (!hasErr && len(bytes.TrimSpace(raw)) > 0 && gjson.ValidBytes(raw)) {
		return &TestAccountResult{
			OK:              true,
			StatusCode:      res.StatusCode,
			Transport:       transport,
			Model:           effModel,
			ResponseModel:   respModel,
			OutputText:      "[image generated]",
			InputTokens:     inTok,
			OutputTokens:    outTok,
			ReasoningTokens: reasTok,
		}
	}
	code, msg := extractUpstreamErrorCodeAndText(raw)
	return &TestAccountResult{
		OK:              false,
		StatusCode:      res.StatusCode,
		Transport:       transport,
		Model:           effModel,
		ResponseModel:   respModel,
		ErrorCode:       cmp.Or(code, "invalid_image_response"),
		ErrorMessage:    clipRedactedProbeError(cmp.Or(msg, "upstream returned empty image payload"), proxyURL, creds),
		ResponseHeaders: res.Headers,
		ErrorBody:       clipProbeErrorBody(raw),
	}
}

func parseNativeHTTPResponsesProbe(res *UpstreamHTTPResult, effModel, proxyURL string, creds AccountCredentials) *TestAccountResult {
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return buildHTTPFailureProbeResult(res, "http", effModel, proxyURL, creds)
	}
	ct := strings.ToLower(res.Headers.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return parseSSEResponsesProbe(res, res.Body, effModel, proxyURL, creds)
	}
	if len(res.BodyBytes) > 0 && res.Body == nil {
		if looksLikeJSONBodyPrefix(res.BodyBytes) {
			return parseNonStreamResponsesProbe(res, res.BodyBytes, effModel, proxyURL, creds)
		}
		return parseSSEResponsesProbe(res, bytes.NewReader(res.BodyBytes), effModel, proxyURL, creds)
	}
	if res.Body == nil {
		return parseSSEResponsesProbe(res, nil, effModel, proxyURL, creds)
	}
	br := bufio.NewReaderSize(res.Body, 16*1024)
	peek, _ := br.Peek(64)
	if looksLikeJSONBodyPrefix(peek) {
		raw, _ := io.ReadAll(io.LimitReader(br, maxProbeJSONBodyBytes))
		return parseNonStreamResponsesProbe(res, raw, effModel, proxyURL, creds)
	}
	return parseSSEResponsesProbe(res, br, effModel, proxyURL, creds)
}

func looksLikeJSONBodyPrefix(prefix []byte) bool {
	trimmed := bytes.TrimLeft(prefix, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '{'
}

func parseNonStreamResponsesProbe(res *UpstreamHTTPResult, raw []byte, effModel, proxyURL string, creds AccountCredentials) *TestAccountResult {
	errObj := gjson.GetBytes(raw, "error")
	if (errObj.Exists() && errObj.Type != gjson.Null) || strings.EqualFold(gjson.GetBytes(raw, "status").Str, "failed") {
		code, msg := extractUpstreamErrorCodeAndText(raw)
		return &TestAccountResult{
			OK:              false,
			StatusCode:      res.StatusCode,
			Transport:       "http",
			Model:           effModel,
			ResponseModel:   strings.TrimSpace(res.UpstreamModel),
			ErrorCode:       cmp.Or(code, "upstream_error"),
			ErrorMessage:    clipRedactedProbeError(cmp.Or(msg, "upstream response failed"), proxyURL, creds),
			ResponseHeaders: res.Headers,
			ErrorBody:       clipProbeErrorBody(raw),
		}
	}
	var state turnProbeAccumulator
	state.captureModelAndUsage(raw)
	state.completedText = extractCompletedOutputText(raw)
	state.markSucceeded()
	return state.toResult("http", effModel, res.UpstreamModel, res.StatusCode, res.Headers, proxyURL, creds)
}

func parseSSEResponsesProbe(res *UpstreamHTTPResult, body io.Reader, effModel, proxyURL string, creds AccountCredentials) *TestAccountResult {
	if body == nil {
		return &TestAccountResult{
			OK:           false,
			StatusCode:   res.StatusCode,
			Transport:    "http",
			Model:        effModel,
			ErrorCode:    "empty_stream",
			ErrorMessage: "upstream returned nil response stream",
		}
	}
	sc := bufio.NewScanner(io.LimitReader(body, maxProbeSSEStreamBytes))
	sc.Buffer(make([]byte, 0, 16*1024), maxProbeSSELineBytes)
	var (
		state         turnProbeAccumulator
		sawEvent      bool
		lastEventName string
	)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			lastEventName = ""
			continue
		}
		if evName, isEv := strings.CutPrefix(line, "event:"); isEv {
			lastEventName = strings.TrimSpace(evName)
			continue
		}
		data, isData := strings.CutPrefix(line, "data:")
		if !isData {
			continue
		}
		payload := strings.TrimSpace(data)
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			state.markSucceeded()
			return state.toResult("http", effModel, res.UpstreamModel, res.StatusCode, res.Headers, proxyURL, creds)
		}
		sawEvent = true
		if state.applyEvent([]byte(payload), strings.EqualFold(lastEventName, "error")) {
			return state.toResult("http", effModel, res.UpstreamModel, res.StatusCode, res.Headers, proxyURL, creds)
		}
	}
	if err := sc.Err(); err != nil {
		return &TestAccountResult{
			OK:              false,
			StatusCode:      res.StatusCode,
			Transport:       "http",
			Model:           effModel,
			ResponseModel:   cmp.Or(state.responseModel, strings.TrimSpace(res.UpstreamModel)),
			OutputText:      state.finalText(),
			ErrorCode:       "stream_read_error",
			ErrorMessage:    clipRedactedProbeError(err.Error(), proxyURL, creds),
			ResponseHeaders: res.Headers,
		}
	}
	if !sawEvent {
		return &TestAccountResult{
			OK:              false,
			StatusCode:      res.StatusCode,
			Transport:       "http",
			Model:           effModel,
			ErrorCode:       "empty_stream",
			ErrorMessage:    "upstream returned an empty SSE stream",
			ResponseHeaders: res.Headers,
		}
	}
	state.markSucceeded()
	return state.toResult("http", effModel, res.UpstreamModel, res.StatusCode, res.Headers, proxyURL, creds)
}
