package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// Plugin is the lines account type.
type Plugin struct{}

// BuildUpstream sends the client's request as it is to <base_url>/lines,
// with the account's key.
func (Plugin) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	account := in.GetAccount()
	base := strings.TrimRight(gjson.Get(account.GetSettingsJson(), "base_url").String(), "/")
	if base == "" {
		return nil, pluginsdk.Classified(&pluginv1.ClassifyErrorResponse{Reason: "the account has no base_url"})
	}
	return pluginsdk.NewUpstream(http.MethodPost, base+"/lines").
		Header("authorization", "Bearer "+gjson.Get(account.GetCredentialsJson(), "api_key").String()).
		DefaultHeader("content-type", "application/json").
		Body(in.GetBody()).Model(pluginsdk.RequestModel(in)).Build()
}

// Answer turns the upstream's lines into the Chat Completions answer of
// the request's form.
func (Plugin) Answer(_ context.Context, in *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	if up.Status/100 != 2 {
		// Nothing is committed: the host moves to another account, or
		// gives the client this status and body.
		body, _ := io.ReadAll(io.LimitReader(up.Body, 64<<10))
		return nil, pluginsdk.ClassifiedWithAnswer(classify(up.Status), up.Status, chatError(gjson.GetBytes(body, "message").String()))
	}
	a := &answer{model: in.GetMeta().GetModel()}
	if !in.GetMeta().GetStream() {
		return a.body(up.Body, w)
	}
	return a.stream(in.GetMeta().GetProtocol(), up.Body, w)
}

// answer is one answer being written.
type answer struct {
	model   string
	text    strings.Builder
	in, out int64
}

var errCut = errors.New("the upstream answer ended before its done line")

// read calls text for every piece of text of the upstream's answer and
// returns at its done line; an error line is *upstreamFailure, an answer
// that ends without a done line errCut.
func (a *answer) read(up io.Reader, text func(string) error) error {
	lines := bufio.NewReader(up)
	for {
		line, err := lines.ReadBytes('\n')
		if err == io.EOF {
			return errCut
		}
		var cut *pluginsdk.TransportError
		if errors.As(err, &cut) {
			return fmt.Errorf("%w: %s", errCut, cut.Reason)
		}
		if err != nil {
			return err // the call was cancelled
		}
		frame := gjson.ParseBytes(line)
		switch {
		case frame.Get("error").Exists():
			return &upstreamFailure{message: frame.Get("error").String()}
		case frame.Get("done").Bool():
			a.in, a.out = frame.Get("in").Int(), frame.Get("out").Int()
			return nil
		}
		if piece := frame.Get("text").String(); piece != "" {
			a.text.WriteString(piece)
			if err := text(piece); err != nil {
				return err
			}
		}
	}
}

type upstreamFailure struct{ message string }

func (e *upstreamFailure) Error() string { return e.message }

// failed reports whether err is a failure of the upstream (its error line,
// or an answer cut short) and the message for the client.
func failed(err error) (string, bool) {
	var uf *upstreamFailure
	switch {
	case errors.As(err, &uf):
		return uf.message, true
	case errors.Is(err, errCut):
		return err.Error(), true
	}
	return "", false
}

// body answers a request that is not a stream: the upstream is read to its
// end, then the one body is committed and written. Until then every
// failure is before the commit point.
func (a *answer) body(up io.Reader, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	err := a.read(up, func(string) error { return nil })
	if message, ok := failed(err); ok {
		return nil, pluginsdk.ClassifiedWithAnswer(classify(http.StatusBadGateway), http.StatusBadGateway, chatError(message))
	}
	if err != nil {
		return nil, err
	}
	doc, _ := json.Marshal(map[string]any{
		"id": "chatcmpl-lines", "object": "chat.completion", "created": 1, "model": a.model,
		"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": a.text.String()}}},
		"usage": a.usage(),
	})
	_, err = w.Write(doc)
	return &pluginsdk.AnswerDone{}, err
}

// stream answers a streamed request chunk by chunk. The Hold keeps the
// chunks back until the first one with content, so an upstream that fails
// in its first line is still failed before the commit point; after it a
// failure is the protocol's error event, which is all a client that has
// part of an answer can be told.
func (a *answer) stream(protocol string, up io.Reader, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	hold := pluginsdk.HoldUntilContent(protocol, w)
	err := a.read(up, func(piece string) error {
		return a.chunk(hold, map[string]any{"role": "assistant", "content": piece}, nil, nil)
	})
	message, upstream := failed(err)
	switch {
	case upstream && !w.Committed():
		return nil, pluginsdk.ClassifiedWithAnswer(classify(http.StatusBadGateway), http.StatusBadGateway, chatError(message))
	case upstream:
		_, err := fmt.Fprintf(hold, "data: %s\n\n", chatError(message))
		return &pluginsdk.AnswerDone{}, errors.Join(err, hold.Close())
	case err != nil:
		return nil, err
	}
	err = errors.Join(a.chunk(hold, map[string]any{}, "stop", nil), a.chunk(hold, nil, nil, a.usage()))
	if err == nil {
		_, err = io.WriteString(hold, "data: [DONE]\n\n")
	}
	return &pluginsdk.AnswerDone{}, errors.Join(err, hold.Close())
}

func (a *answer) usage() map[string]any {
	return map[string]any{"prompt_tokens": a.in, "completion_tokens": a.out, "total_tokens": a.in + a.out}
}

// chunk writes one chat.completion.chunk: a delta, or with usage the last
// chunk, which has no choice.
func (a *answer) chunk(w io.Writer, delta map[string]any, finish, usage any) error {
	doc := map[string]any{"id": "chatcmpl-lines", "object": "chat.completion.chunk", "created": 1, "model": a.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
	if usage != nil {
		doc["choices"], doc["usage"] = []any{}, usage
	}
	b, _ := json.Marshal(doc)
	_, err := fmt.Fprintf(w, "data: %s\n\n", b)
	return err
}

// chatError is an error in the shape of the OpenAI API.
func chatError(message string) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": "upstream_error"}})
	return b
}

// classify is what an upstream failure of the status means for the
// account: rejected credentials disable it, anything else moves the
// request to another account.
func classify(status int) *pluginv1.ClassifyErrorResponse {
	c := &pluginv1.ClassifyErrorResponse{Action: pluginv1.ClassifyErrorResponse_ACTION_FAILOVER, Reason: fmt.Sprintf("upstream status %d", status)}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		c.AccountEffect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE
	}
	return c
}

func (Plugin) ClassifyError(_ context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	return classify(int(in.GetStatus())), nil
}

func (Plugin) ValidateCredentials(context.Context, *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	return &pluginv1.ValidateCredentialsResponse{}, nil
}

func (Plugin) BuildTestRequest(context.Context, *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	return &pluginv1.BuildTestRequestResponse{}, nil
}
