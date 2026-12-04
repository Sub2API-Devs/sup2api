package gateway

import (
	"context"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// The reply of an attempt converted by a plugin's converter (transcode.go
// replyContext), where the answer is the plugin's (answer_stream.go) and
// where the upstream exchange is cut by a time limit.

// servedConverter is a ConverterService the SDK serves, as the runtime
// hands it to the core.
type servedConverter struct {
	c pluginv1.ConverterServiceClient
}

func (s servedConverter) ParseRequest(ctx context.Context, in *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error) {
	return s.c.ParseRequest(ctx, in)
}

func (s servedConverter) BuildRequest(ctx context.Context, in *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	return s.c.BuildRequest(ctx, in)
}

func (s servedConverter) ReadResponse(ctx context.Context) (core.ConverterReadStream, error) {
	return s.c.ReadResponse(ctx)
}

func (s servedConverter) WriteResponse(ctx context.Context) (core.ConverterWriteStream, error) {
	return s.c.WriteResponse(ctx)
}

// pluginConverts is openAIClients with the upstream side of protocol built
// and read by a plugin's converter: the built-in sides, served by the SDK
// across the ConverterService, so that a reply differs from the built-in
// conversion's by nothing but who converts it.
func pluginConverts(t *testing.T, protocol string) envOpt {
	return func(e *env) {
		openAIClients(e)
		in, _ := irconv.BuiltinInbound(protocol)
		out, _ := irconv.BuiltinOutbound(protocol)
		h := pluginsdktest.Start(t, converter.Plugin{}, pluginsdktest.Options{
			Manifest: []byte(`{"apiVersion": 1, "key": "convplug", "version": "1.0.0",
				"capabilities": [{"id": "` + manifest.CapPlatformConverter + `"}],
				"converters": [{"protocol": "` + protocol + `", "inbound": true, "outbound": true}]}`),
			SDK: []pluginsdk.Option{pluginsdk.WithConverter(protocol, in, out)},
		})
		units := []convert.Unit{convert.Remote(convert.RemoteConfig{
			Client: servedConverter{h.Converter}, Plugin: "convplug", Version: "1.0.0", IRVersion: "1.0", Health: &convert.Health{},
			Converter: manifest.Converter{Protocol: protocol, Outbound: true}})}
		for _, u := range convert.Builtin() {
			if u.Protocol == protocol {
				u.Outbound = nil
			}
			units = append(units, u)
		}
		reg, _, err := convert.Bind(convert.Selection{Units: units, Owner: func(p string) (string, bool) {
			if p == protocol {
				return "convplug", true
			}
			return convert.ProviderCore, true
		}})
		require.NoError(t, err)
		e.conv = reg
	}
}

// converters are the environments of one conversion done by the core's
// converter and by a plugin's.
func converters(t *testing.T, opts ...envOpt) map[string]*env {
	return map[string]*env{
		"built-in": newEnv(t, append([]envOpt{openAIClients}, opts...)...),
		"plugin":   newEnv(t, append([]envOpt{pluginConverts(t, "anthropic.messages")}, opts...)...),
	}
}

// stamps are what two runs of one reply differ by.
var stamps = regexp.MustCompile(`"created":\d+`)

func unstamped(b []byte) string { return stamps.ReplaceAllString(string(b), `"created":0`) }

// An answer the account's plugin writes is converted by a plugin's
// converter like one the upstream wrote: the client reads the same bytes
// as with the core's converter, and the record names who converted.
func TestPluginAnswerThroughAPluginConverter(t *testing.T) {
	for _, stream := range []bool{false, true} {
		got := map[string]string{}
		for name, e := range converters(t, answeredByPlugin) {
			path, input := openAIConversionInput("openai.chat", stream)
			r := e.do(path, input, map[string]string{"authorization": "Bearer " + testKey})
			require.Equal(t, 200, r.status, "%s stream=%v: %s", name, stream, r.body)
			got[name] = unstamped(r.body)
			rec := e.record()
			assert.True(t, rec.Success, "%s stream=%v: %s", name, stream, rec.ErrorMessage)
			_, ends := e.answering.calls()
			require.Len(t, ends, 1, name)
			assert.NoError(t, ends[0], "%s: the plugin's call ran to its end", name)
			if name == "plugin" {
				require.NotNil(t, rec.Conversion, name)
				require.NotNil(t, rec.Conversion.Outbound, name)
				assert.Equal(t, core.ConverterProvider{Provider: "convplug", Version: "1.0.0"}, *rec.Conversion.Outbound)
			}
		}
		assert.NotEmpty(t, got["plugin"], "stream=%v", stream)
		assert.Equal(t, got["built-in"], got["plugin"], "stream=%v", stream)
	}
}

// A time limit that cuts the upstream exchange does not cut the conversion
// of its reply: the client's stream ends as the client's protocol ends a
// reply that broke, the same with a plugin's converter as with the core's,
// whether the upstream or the account's plugin wrote the answer.
func TestConvertedStreamCutEndsAlikeWithAPluginConverter(t *testing.T) {
	idle := withEnvironment(core.EnvironmentValues{core.EnvVarStreamingIdleTimeoutSeconds: 1}, nil)
	for answer, opts := range map[string][]envOpt{"upstream": {idle}, "plugin": {idle, answeredByPlugin}} {
		got := map[string]string{}
		for name, e := range converters(t, opts...) {
			hold := make(chan struct{})
			defer close(hold)
			e.up.set("acc-1", &upstreamRule{holdInContent: hold})
			path, input := openAIConversionInput("openai.chat", true)
			r := e.do(path, input, map[string]string{"authorization": "Bearer " + testKey})
			require.Contains(t, string(r.body), `"content":"first"`, "%s answer, %s converter", answer, name)
			got[name] = unstamped(r.body)
			rec := e.record()
			assert.False(t, rec.Success, "%s answer, %s converter", answer, name)
			assert.Equal(t, 1, rec.Attempts, "%s answer, %s converter", answer, name)
			assert.NotEqual(t, errTypeInternal, rec.ErrorType, "%s answer, %s converter: the conversion did not fail: %s", answer, name, rec.ErrorMessage)
		}
		assert.Contains(t, got["built-in"], `"error":`, "%s answer: the stream ends with the protocol's error event", answer)
		assert.Equal(t, got["built-in"], got["plugin"], "%s answer", answer)
	}
}
