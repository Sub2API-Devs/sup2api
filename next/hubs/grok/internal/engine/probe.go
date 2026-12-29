package engine

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	testTimeout       = 2 * time.Minute
	maxTestOutputText = 1024
)

// TestResult is the outcome of a console test. A failed test is a result, not an error.
type TestResult struct {
	OK            bool   `json:"ok"`
	Status        string `json:"status"` // ok or error
	StatusCode    int    `json:"status_code"`
	Model         string `json:"model"`
	ResponseModel string `json:"response_model"`
	Protocol      string `json:"protocol"`
	LatencyMs     int64  `json:"latency_ms"`
	OutputText    string `json:"output_text"`
	InputTokens   int64  `json:"input_tokens"`
	OutputTokens  int64  `json:"output_tokens"`
	ErrorCode     string `json:"error_code"`
	Message       string `json:"message"`
}

// TestAccount sends one short request whatever the account's status is. It uses its own conversation, never one of a
// caller. protocol is responses (the default) or chat.
func (e *Engine) TestAccount(ctx context.Context, acc *store.AccountRuntime, model, protocol, prompt string) (*TestResult, error) {
	req := ForwardRequest{Account: acc, Header: http.Header{}, Probe: true}
	fields := map[string]any{"stream": true}
	prompt = cmp.Or(strings.TrimSpace(prompt), "ping")
	switch protocol = cmp.Or(protocol, string(grok.KindResponses)); protocol {
	case string(grok.KindResponses):
		req.Kind, req.Path = grok.KindResponses, "/responses"
		fields["input"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": prompt}}}}
	case string(grok.KindChat):
		req.Kind, req.Path = grok.KindChat, "/chat/completions"
		fields["messages"] = []any{map[string]any{"role": "user", "content": prompt}}
	default:
		return nil, flowError(http.StatusBadRequest, "invalid_protocol", "protocol must be responses or chat / protocol 只能是 responses 或 chat")
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	model = cmp.Or(strings.TrimSpace(model), grok.DefaultTestModel)
	fields["model"] = model
	var err error
	if req.Body, err = json.Marshal(fields); err != nil {
		return nil, err
	}
	started := e.cfg.Now()
	res := &TestResult{Protocol: protocol, Model: model, Status: "error"}
	answer, err := e.Forward(ctx, req)
	if err == nil {
		res.StatusCode = answer.Status
		err = res.read(answer)
	}
	res.LatencyMs = e.cfg.Now().Sub(started).Milliseconds()
	var hub *hubcore.HubError
	switch {
	case err == nil:
		res.OK, res.Status = true, "ok"
	case errors.As(err, &hub):
		res.StatusCode, res.ErrorCode, res.Message = cmp.Or(hub.HTTPStatus, res.StatusCode), hub.Code, hub.Message
	case errors.Is(err, context.DeadlineExceeded):
		res.StatusCode, res.ErrorCode, res.Message = http.StatusServiceUnavailable, hubcore.CodeUpstreamUnavailable, "xAI did not answer in time / xAI 响应超时"
	default:
		return nil, err
	}
	return res, nil
}

// read collects the text and usage of the streamed answer.
func (res *TestResult) read(answer *Answer) error {
	defer answer.Body.Close()
	lines := bufio.NewScanner(answer.Body)
	lines.Buffer(nil, maxInspectedLine)
	completed := false
	for lines.Scan() {
		data, ok := strings.CutPrefix(lines.Text(), "data:")
		if !ok {
			continue
		}
		if strings.TrimSpace(data) == "[DONE]" {
			completed = true
			continue
		}
		event := gjson.Parse(data)
		switch event.Get("type").String() {
		case "response.output_text.delta":
			res.OutputText = textutil.Clip(res.OutputText+event.Get("delta").String(), maxTestOutputText)
		case "response.completed", "response.incomplete":
			completed = true
			res.ResponseModel = event.Get("response.model").String()
			usage := event.Get("response.usage")
			res.InputTokens, res.OutputTokens = usage.Get("input_tokens").Int(), usage.Get("output_tokens").Int()
		case "response.failed", "error":
			detail := cmp.Or(event.Get("response.error").Raw, event.Get("error").Raw, event.Raw)
			return streamedError(detail)
		case "":
			if detail := event.Get("error"); detail.IsObject() {
				return streamedError(detail.Raw)
			}
			res.readChatChunk(event)
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if !completed {
		return &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Code: hubcore.CodeUpstreamBadGateway, Message: "The answer is incomplete / 响应不完整"}
	}
	return nil
}

func streamedError(detail string) error {
	return &hubcore.HubError{HTTPStatus: http.StatusBadGateway,
		Code: cmp.Or(gjson.Get(detail, "code").String(), hubcore.CodeUpstreamBadGateway), Message: gjson.Get(detail, "message").String()}
}

func (res *TestResult) readChatChunk(chunk gjson.Result) {
	res.OutputText = textutil.Clip(res.OutputText+chunk.Get("choices.0.delta.content").String(), maxTestOutputText)
	res.ResponseModel = cmp.Or(chunk.Get("model").String(), res.ResponseModel)
	if usage := chunk.Get("usage"); usage.IsObject() {
		res.InputTokens, res.OutputTokens = usage.Get("prompt_tokens").Int(), usage.Get("completion_tokens").Int()
	}
}
