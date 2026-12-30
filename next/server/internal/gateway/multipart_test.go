package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// ---------------------------------------------------------------- multipart bodies (request.multipart)

const formType = `multipart/form-data; boundary=AbC123`

// audioForm is a form whose file is no UTF-8 and holds what gjson would take
// for JSON fields.
const audioForm = "{\"model\":\"bad\xff\",\"user\":\"u\xff\",\"max_tokens\":9}\r\n--AbC123\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.mp3\"\r\n\r\n" +
	"\xff\xfb\x90\x64{\"model\":\"bad\xff\"}\r\n--AbC123--\r\n"

// multipartEnv is resolveEnv on an endpoint that takes forms, whose plugin
// fails every call holding a string gRPC could not marshal.
func multipartEnv(t *testing.T, takes bool) (*env, *fakePlatform) {
	req := pluginModelRequest()
	req.Multipart = takes
	e, rp := resolveEnv(t, req, true)
	rp.resolve = func(_ context.Context, in *pluginv1.ResolveModelRequest) (*pluginv1.ResolveModelResponse, error) {
		_, err := proto.Marshal(in)
		return &pluginv1.ResolveModelResponse{Model: testModel}, err
	}
	rp.buildHook = func(_ context.Context, in *pluginv1.ExecuteRequest) error {
		_, err := proto.Marshal(in)
		return err
	}
	return e, rp
}

func (e *env) sendRaw(contentType, body string) result {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/rm/v1/tasks", strings.NewReader(body))
	req.Header.Set("x-api-key", testKey)
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return result{status: resp.StatusCode, header: resp.Header, body: data}
}

// A form goes through the whole pipeline as bytes: everything that reads the
// request's JSON - price inputs, sticky rules, hooks, rate estimates - finds
// nothing in it.
func TestMultipartRequestServed(t *testing.T) {
	e, rp := multipartEnv(t, true)
	e.pricer.params = []string{"model", "user"}
	e.accounts.accounts[9].TPMLimit = 1 << 20
	e.enableSticky("failover")
	hook := &fakeHook{}
	e.addHook(manifest.Hook{ID: "h", Point: "gateway.request"}, []string{"model", "user", fieldPromptText}, hook)

	r := e.sendRaw(formType, audioForm)
	require.Equal(t, 200, r.status, string(r.body))
	require.Equal(t, formType, rp.resolves[0].GetInboundHeaders()["content-type"])
	require.Len(t, rp.builds, 1)
	require.Equal(t, audioForm, string(rp.builds[0].GetBody()))
	require.Equal(t, formType, rp.builds[0].GetInboundHeaders()["content-type"])
	require.Equal(t, audioForm, string(e.up.last().body))
	require.Equal(t, formType, e.up.last().header.Get("Content-Type"))
	require.Equal(t, 1, hook.count())
	for name, v := range hook.calls[0].GetFields() {
		require.Empty(t, v, name)
	}
	rec := e.record()
	require.True(t, rec.Success)
	require.True(t, rec.Billable)
	require.Equal(t, testModel, rec.Model)
	require.Empty(t, rec.PriceParams)
}

// The mapped model reaches the plugin in the call; the body is not rewritten.
func TestMultipartModelMappingLeavesTheBody(t *testing.T) {
	e, rp := multipartEnv(t, true)
	e.accounts.accounts[9].ModelMapping = map[string]string{testModel: "voice-2"}
	require.Equal(t, 200, e.sendRaw(formType, audioForm).status)
	require.Equal(t, "voice-2", rp.builds[0].GetMeta().GetModel())
	require.Equal(t, audioForm, string(e.up.last().body))
	e.record()
}

// A hook cannot patch a form: the patch is refused like any the body does not
// take, and never written into the file.
func TestMultipartBodyIsNotPatched(t *testing.T) {
	e, rp := multipartEnv(t, true)
	hook := &fakeHook{fn: func(context.Context, *pluginv1.GatewayRequestHookRequest) (*pluginv1.GatewayRequestHookResponse, error) {
		return &pluginv1.GatewayRequestHookResponse{Decision: pluginv1.GatewayRequestHookResponse_DECISION_ALLOW,
			Patches: []*pluginv1.BodyPatch{{Op: pluginv1.BodyPatch_OP_SET, Path: "user", ValueJson: `"x"`}}}, nil
	}}
	e.addHook(manifest.Hook{ID: "h", Point: "gateway.request"}, []string{"user"}, hook)
	require.Equal(t, 200, e.sendRaw(formType, audioForm).status)
	require.Equal(t, audioForm, string(rp.builds[0].GetBody()))
	require.Contains(t, e.record().HookDecisions[0].Note, "multipart")
}

// The endpoint still takes JSON, and everything that is no form is checked as
// JSON - as is a form on an endpoint that does not take them.
func TestMultipartOtherBodiesAreJSON(t *testing.T) {
	e, rp := multipartEnv(t, true)
	require.Equal(t, 200, e.sendRaw("application/json", `{"url":"https://a.test/x.mp3"}`).status)
	require.Equal(t, "https://a.test/x.mp3", gjson.GetBytes(rp.builds[0].GetBody(), "url").String())
	require.NotContains(t, rp.builds[0].GetInboundHeaders(), "content-type")
	e.record()
	for _, contentType := range []string{"application/json", "audio/mpeg", "multipart/form-data", `multipart/form-data; boundary=""`,
		"multipart/mixed; boundary=AbC123", "multipart/form-data; boundary=\xff"} {
		requireNotJSON(t, e, contentType)
	}
	require.Len(t, rp.builds, 1)

	refusing, _ := multipartEnv(t, false)
	requireNotJSON(t, refusing, formType)
}

func requireNotJSON(t *testing.T, e *env, contentType string) {
	t.Helper()
	r := e.sendRaw(contentType, audioForm)
	require.Equal(t, 400, r.status, contentType)
	require.Contains(t, string(r.body), errBodyNotJSON.Message, contentType)
	require.Equal(t, errTypeInvalidRequest, e.record().ErrorType)
}

// A plugin relaying the form as it came may leave its JSON default in place:
// the form keeps the client's type. One that wrote its own body names it.
func TestMultipartContentTypeUpstream(t *testing.T) {
	c := &call{multipartBody: true, body: []byte(audioForm)}
	c.c, _ = newTestContext(map[string]string{"Content-Type": formType})
	target, _ := http.NewRequest(http.MethodPost, "https://hub.test/v1/stt", nil)
	for name, tc := range map[string]struct {
		req  *pluginv1.UpstreamRequest
		want string
	}{
		"default":       {&pluginv1.UpstreamRequest{Body: []byte(audioForm), DefaultHeaders: map[string]string{"content-type": "application/json"}}, formType},
		"authoritative": {&pluginv1.UpstreamRequest{Body: []byte(audioForm), Headers: map[string]string{"content-type": "audio/x"}}, "audio/x"},
		"own body":      {&pluginv1.UpstreamRequest{Body: []byte(`{}`), DefaultHeaders: map[string]string{"content-type": "application/json"}}, "application/json"},
	} {
		r, err := c.upstreamRequest(t.Context(), tc.req, target.URL, &core.Account{}, &typeRoute{})
		require.NoError(t, err)
		require.Equal(t, tc.want, r.Header.Get("Content-Type"), name)
	}
}
