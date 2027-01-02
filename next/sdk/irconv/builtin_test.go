package irconv_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

const recorded = "canon/testdata/recorded"

func samples(t *testing.T, protocol, suffix string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(recorded, protocol, "*"+suffix))
	require.NoError(t, err)
	return files
}

func wireCtx(protocol string) *irconv.Context {
	return &irconv.Context{Context: context.Background(), Protocol: protocol, PathParams: map[string]string{canon.ParamModel: "client-model"}}
}

// sameJSON compares two bodies as JSON values, numbers by value: the wire
// format carries a number as its shortest decimal (0.50 as 0.5).
func sameJSON(t *testing.T, want, got []byte, name string) {
	t.Helper()
	var a, b any
	require.NoError(t, json.Unmarshal(want, &a), name)
	require.NoError(t, json.Unmarshal(got, &b), name)
	require.Equal(t, a, b, name)
}

// A built-in protocol's sides on the wire format build the request the
// core builds in process: the recorded requests of every protocol, built
// for every other.
func TestBuiltinRequestsOverTheWire(t *testing.T) {
	n := 0
	for _, from := range irconv.Protocols() {
		for _, to := range irconv.Protocols() {
			// The recorded samples are conversations.
			if from.Name == to.Name || from.API != "" && from.API == to.API || from.Task != canon.TaskGenerate || to.Task != canon.TaskGenerate || len(from.Needs) > 0 || len(to.Needs) > 0 {
				continue
			}
			for _, file := range samples(t, from.Name, ".request.json") {
				body, err := os.ReadFile(file)
				require.NoError(t, err)
				name := from.Name + "~" + to.Name + " " + filepath.Base(file)

				cin, _ := canon.Builtin(from.Name)
				cout, _ := canon.Builtin(to.Name)
				in, ok := irconv.BuiltinInbound(from.Name)
				require.True(t, ok)
				out, ok := irconv.BuiltinOutbound(to.Name)
				require.True(t, ok)
				var reject *irconv.Reject

				req, _, wantErr := cin.Inbound.Parse(context.Background(), canon.ParseInput{Body: body, PathParams: wireCtx("").PathParams})
				wreq, _, err := in.Parse(wireCtx(from.Name), body)
				if wantErr != nil {
					require.True(t, errors.As(err, &reject), "%s: %v, in process: %v", name, err, wantErr)
					continue
				}
				require.NoError(t, err, name)
				want, wantErr := cout.Outbound.Build(context.Background(), req, canon.BuildOptions{})
				got, err := out.Build(wireCtx(to.Name), wreq, irconv.BuildOptions{})
				if wantErr != nil {
					require.True(t, errors.As(err, &reject), "%s: %v, in process: %v", name, err, wantErr)
					continue
				}
				require.NoError(t, err, name)
				sameJSON(t, want.Body, got.Body, name)
				require.Len(t, got.Losses, len(want.Losses), name)
				n++
			}
		}
	}
	require.NotZero(t, n, "no recorded requests")
}

// createdStamp is the creation time a writer stamps when the upstream gave
// none (time.Now): chat's created, Responses' created_at. The two runs of a
// reply may fall in different seconds.
var createdStamp = regexp.MustCompile(`"created(_at)?":\d+`)

func unstamped(b []byte) string {
	return createdStamp.ReplaceAllString(string(b), `"created$1":0`)
}

// And they read and write the reply the core does: every recorded reply,
// for a client of every other protocol.
func TestBuiltinRepliesOverTheWire(t *testing.T) {
	n := 0
	for _, up := range irconv.Protocols() {
		for _, client := range irconv.Protocols() {
			if up.Name == client.Name || up.API != "" && up.API == client.API || up.Task != client.Task || up.Task == canon.TaskEmbed || len(up.Needs) > 0 || len(client.Needs) > 0 {
				continue
			}
			for _, suffix := range []string{".response.json", ".stream.sse"} {
				stream := suffix == ".stream.sse"
				for _, file := range samples(t, up.Name, suffix) {
					body, err := os.ReadFile(file)
					require.NoError(t, err)
					name := client.Name + "~" + up.Name + " " + filepath.Base(file)
					want, wantErr := inProcessReply(t, client.Name, up.Name, stream, body)
					got, err := wireReply(t, client.Name, up.Name, stream, body)
					require.Equal(t, wantErr == nil, err == nil, "%s: %v, in process: %v", name, err, wantErr)
					require.Equal(t, unstamped(want), unstamped(got), name)
					n++
				}
			}
		}
	}
	require.NotZero(t, n, "no recorded replies")
}

// halves cuts a body in two, so a reader is fed more than once.
func halves(body []byte) [][]byte {
	return [][]byte{body[:len(body)/2], body[len(body)/2:]}
}

func inProcessReply(t *testing.T, client, up string, stream bool, body []byte) ([]byte, error) {
	t.Helper()
	cin, _ := canon.Builtin(client)
	cout, _ := canon.Builtin(up)
	r, err := cout.Outbound.NewReader(canon.ReadOpen{Stream: stream})
	require.NoError(t, err)
	w, err := cin.Inbound.NewWriter(canon.WriteOpen{Stream: stream, Request: &canon.Request{Model: "client-model"}})
	require.NoError(t, err)
	var out bytes.Buffer
	for _, chunk := range halves(body) {
		ds, err := r.Feed(chunk)
		if err != nil {
			return out.Bytes(), err
		}
		b, err := w.Write(ds)
		out.Write(b)
		if err != nil {
			return out.Bytes(), err
		}
	}
	ds, err := r.Close()
	if err != nil {
		return out.Bytes(), err
	}
	b, err := w.Write(ds)
	out.Write(b)
	if err != nil {
		return out.Bytes(), err
	}
	b, err = w.Close()
	out.Write(b)
	return out.Bytes(), err
}

func wireReply(t *testing.T, client, up string, stream bool, body []byte) ([]byte, error) {
	t.Helper()
	in, _ := irconv.BuiltinInbound(client)
	out, _ := irconv.BuiltinOutbound(up)
	r, err := out.NewReader(wireCtx(up), irconv.ReadOpen{Stream: stream})
	require.NoError(t, err)
	parsed, _, err := in.Parse(wireCtx(client), clientRequest(client))
	require.NoError(t, err)
	w, err := in.NewWriter(wireCtx(client), irconv.WriteOpen{Stream: stream, Request: parsed})
	require.NoError(t, err)
	var buf bytes.Buffer
	for _, chunk := range halves(body) {
		evs, err := r.Feed(chunk)
		if err != nil {
			return buf.Bytes(), err
		}
		b, err := w.Write(evs)
		buf.Write(b)
		if err != nil {
			return buf.Bytes(), err
		}
	}
	evs, err := r.Close()
	if err != nil {
		return buf.Bytes(), err
	}
	b, err := w.Write(evs)
	buf.Write(b)
	if err != nil {
		return buf.Bytes(), err
	}
	b, err = w.Close()
	buf.Write(b)
	return buf.Bytes(), err
}

// clientRequest is a minimal request of a protocol naming the client's
// model, for the writer of its reply.
func clientRequest(protocol string) []byte {
	switch canon.PlatformOf(protocol) {
	case canon.PlatformAnthropic:
		return []byte(`{"model":"client-model","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	case canon.PlatformGemini:
		return []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	}
	if protocol == canon.ProtocolResponses {
		return []byte(`{"model":"client-model","input":"hi"}`)
	}
	return []byte(`{"model":"client-model","messages":[{"role":"user","content":"hi"}]}`)
}

// A request that is not valid is a Reject, whoever converts it.
func TestRejectsAnInvalidRequest(t *testing.T) {
	in, _ := irconv.BuiltinInbound(canon.ProtocolChat)
	_, _, err := in.Parse(wireCtx(canon.ProtocolChat), []byte(`{"messages":[]}`))
	var reject *irconv.Reject
	require.ErrorAs(t, err, &reject)

	_, ok := irconv.BuiltinInbound("acme.chat")
	require.False(t, ok)
	_, ok = irconv.BuiltinOutbound("acme.chat")
	require.False(t, ok)
}

func TestAnthropicSpeedOverTheWire(t *testing.T) {
	in, ok := irconv.BuiltinInbound(canon.ProtocolAnthropic)
	require.True(t, ok)
	wreq, lost, err := in.Parse(wireCtx(canon.ProtocolAnthropic),
		[]byte(`{"model":"m","max_tokens":16,"service_tier":"auto","speed":"fast","messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	require.Empty(t, lost)
	require.Equal(t, "priority", wreq.GetService().GetTier())

	for _, to := range []string{canon.ProtocolResponses, canon.ProtocolChat} {
		out, ok := irconv.BuiltinOutbound(to)
		require.True(t, ok)
		built, err := out.Build(wireCtx(to), wreq, irconv.BuildOptions{})
		require.NoError(t, err)
		require.Empty(t, built.Losses)
		var doc map[string]any
		require.NoError(t, json.Unmarshal(built.Body, &doc))
		require.Equal(t, "priority", doc["service_tier"])
		require.NotContains(t, doc, "speed")
	}

	for _, to := range []string{canon.ProtocolGemini, canon.ProtocolAnthropic} {
		out, ok := irconv.BuiltinOutbound(to)
		require.True(t, ok)
		built, err := out.Build(wireCtx(to), wreq, irconv.BuildOptions{})
		require.NoError(t, err)
		require.Len(t, built.Losses, 1)
		var doc map[string]any
		require.NoError(t, json.Unmarshal(built.Body, &doc))
		require.NotContains(t, doc, "service_tier")
		require.NotContains(t, doc, "speed")
	}
}

func TestAnthropicMetadataUserIDPromptCacheKeyOverTheWire(t *testing.T) {
	in, ok := irconv.BuiltinInbound(canon.ProtocolAnthropic)
	require.True(t, ok)

	longUser := "user_" + strings.Repeat("f", 64) + "_account_11111111-2222-3333-4444-555555555555_session_aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	longSum := sha256.Sum256([]byte(longUser))
	longWant := hex.EncodeToString(longSum[:])

	for _, tc := range []struct {
		userID string
		want   string
	}{
		{"user-wire-42", "user-wire-42"},
		{longUser, longWant},
	} {
		wreq, lost, err := in.Parse(wireCtx(canon.ProtocolAnthropic),
			[]byte(`{"model":"m","max_tokens":32,"metadata":{"user_id":"`+tc.userID+`"},"messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		require.Empty(t, lost)

		for _, to := range []string{canon.ProtocolResponses, canon.ProtocolChat} {
			out, ok := irconv.BuiltinOutbound(to)
			require.True(t, ok)
			built, err := out.Build(wireCtx(to), wreq, irconv.BuildOptions{})
			require.NoError(t, err)
			require.Empty(t, built.Losses)
			var doc map[string]any
			require.NoError(t, json.Unmarshal(built.Body, &doc))
			require.Equal(t, tc.want, doc["prompt_cache_key"])
		}

		gemOut, ok := irconv.BuiltinOutbound(canon.ProtocolGemini)
		require.True(t, ok)
		built, err := gemOut.Build(wireCtx(canon.ProtocolGemini), wreq, irconv.BuildOptions{})
		require.NoError(t, err)
		require.Len(t, built.Losses, 1)
		require.Equal(t, "metadata.user_id", built.Losses[0].GetPath())
		var doc map[string]any
		require.NoError(t, json.Unmarshal(built.Body, &doc))
		require.NotContains(t, doc, "prompt_cache_key")
	}
}
