package canon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func embedSides(t *testing.T, from, to string) (Inbound, Outbound) {
	t.Helper()
	in, ok := Builtin(from)
	require.True(t, ok)
	out, ok := Builtin(to)
	require.True(t, ok)
	require.NotNil(t, out.Outbound, to)
	return in.Inbound, out.Outbound
}

// convertEmbed takes a request through two embedding sides and the upstream
// reply back.
func convertEmbed(t *testing.T, from, to, body, upstream string) (*Built, []byte, error) {
	t.Helper()
	in, out := embedSides(t, from, to)
	req, _, err := in.Parse(context.Background(), ParseInput{Body: []byte(body), PathParams: map[string]string{ParamModel: "gemini-embedding-001"}})
	require.NoError(t, err)
	built, err := out.Build(context.Background(), req, BuildOptions{UpstreamModel: "gemini-embedding-001"})
	require.NoError(t, err)
	r, err := out.NewReader(ReadOpen{Built: built})
	require.NoError(t, err)
	w, err := in.NewWriter(WriteOpen{Request: req})
	require.NoError(t, err)
	_, err = r.Feed([]byte(upstream))
	require.NoError(t, err)
	ds, err := r.Close()
	if err != nil {
		return built, nil, err
	}
	if _, err := w.Write(ds); err != nil {
		return built, nil, err
	}
	got, err := w.Close()
	return built, got, err
}

// A vector is written in the shortest form that reads back as the same
// float32, byte for byte; base64 is little-endian float32s, also when an
// upstream answers in it.
func TestEmbedVectorsAreWrittenAsFloat32(t *testing.T) {
	_, got, err := convertEmbed(t, ProtocolEmbeddings, ProtocolGeminiBatchEmbed, `{"model":"m","input":"x"}`,
		`{"embeddings":[{"values":[0.1,0.0123456789123,-0.00001,1e-7,-3.4028234663852886e38,16777217,0.333333333333,-0.0]}]}`)
	require.NoError(t, err)
	require.Equal(t, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.012345679,-1e-05,1e-07,-3.4028235e+38,1.6777216e+07,0.33333334,-0]}],`+
		`"model":"m","usage":{"prompt_tokens":0,"total_tokens":0}}`, string(got))

	_, got, err = convertEmbed(t, ProtocolEmbeddings, ProtocolGeminiBatchEmbed, `{"model":"m","input":"x","encoding_format":"base64"}`,
		`{"embeddings":[{"values":[1,0.5,-2]}],"usageMetadata":{"promptTokenCount":3}}`)
	require.NoError(t, err)
	require.Contains(t, string(got), `"embedding":"AACAPwAAAD8AAADA"`)
	require.Contains(t, string(got), `"usage":{"prompt_tokens":3,"total_tokens":3}`)

	_, got, err = convertEmbed(t, ProtocolGeminiEmbed, ProtocolEmbeddings, `{"content":{"parts":[{"text":"x"}]}}`,
		`{"data":[{"index":0,"embedding":"AACAPwAAAD8AAADA"}],"model":"text-embedding-3-small"}`)
	require.NoError(t, err)
	require.Equal(t, `{"embedding":{"values":[1,0.5,-2]}}`, string(got))
}

func TestEmbedRepliesThatCannotBeWritten(t *testing.T) {
	// One content answered with two vectors, or none.
	_, _, err := convertEmbed(t, ProtocolGeminiEmbed, ProtocolEmbeddings, `{"content":{"parts":[{"text":"x"}]}}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[2]}]}`)
	var ue *UpstreamError
	require.True(t, errors.As(err, &ue) && ue.Retryable, "%v", err)
	_, _, err = convertEmbed(t, ProtocolEmbeddings, ProtocolGeminiBatchEmbed, `{"model":"m","input":"x"}`, `{"embeddings":[]}`)
	require.True(t, errors.As(err, &ue) && ue.Retryable, "%v", err)
	// A vector that is not one, base64 or a list: retryable, as the
	// upstream answered no embedding for the input.
	for _, bad := range []string{`"not base64!"`, `null`, `{"a":1}`} {
		_, _, err = convertEmbed(t, ProtocolGeminiEmbed, ProtocolEmbeddings, `{"content":{"parts":[{"text":"x"}]}}`,
			`{"data":[{"index":0,"embedding":`+bad+`}]}`)
		require.True(t, errors.As(err, &ue) && ue.Retryable, "%s: %v", bad, err)
		require.ErrorContains(t, err, "data[0]")
	}
	_, _, err = convertEmbed(t, ProtocolEmbeddings, ProtocolGeminiBatchEmbed, `{"model":"m","input":"x"}`, `{"embeddings":[{"values":null}]}`)
	require.True(t, errors.As(err, &ue) && ue.Retryable, "%v", err)

	// As many vectors as inputs, or the reply cannot be matched to them.
	for _, c := range []struct{ from, to, body, upstream string }{
		{ProtocolEmbeddings, ProtocolGeminiBatchEmbed, `{"model":"m","input":["a","b"]}`, `{"embeddings":[{"values":[1]}]}`},
		{ProtocolEmbeddings, ProtocolGeminiBatchEmbed, `{"model":"m","input":"a"}`, `{"embeddings":[{"values":[1]},{"values":[2]}]}`},
		{ProtocolGeminiBatchEmbed, ProtocolEmbeddings, `{"requests":[{"content":{"parts":[{"text":"a"}]}},{"content":{"parts":[{"text":"b"}]}}]}`,
			`{"data":[{"index":0,"embedding":[1]}]}`},
	} {
		_, _, err = convertEmbed(t, c.from, c.to, c.body, c.upstream)
		require.True(t, errors.As(err, &ue) && ue.Retryable, "%s: %v", c.body, err)
		require.ErrorContains(t, err, "embeddings for")
	}
	_, got, err := convertEmbed(t, ProtocolGeminiBatchEmbed, ProtocolEmbeddings, `{"requests":[{"content":{"parts":[{"text":"a"}]}},{"content":{"parts":[{"text":"b"}]}}]}`,
		`{"data":[{"index":1,"embedding":[2]},{"index":0,"embedding":[1]}]}`)
	require.NoError(t, err)
	require.Equal(t, `{"embeddings":[{"values":[1]},{"values":[2]}]}`, string(got))
}

func TestEmbedRequestsThatCannotBeConverted(t *testing.T) {
	for protocol, cases := range map[string]map[string]string{
		ProtocolEmbeddings: {
			`{"input":"x"}`:                                   "model",
			`{"model":"m"}`:                                   "input: at least one input",
			`{"model":"m","input":[]}`:                        "input: at least one input",
			`{"model":"m","input":[1,2]}`:                     "input[0]: token arrays",
			`{"model":"m","input":{"a":1}}`:                   "input: expected string or string array",
			`{"model":"m","input":"x","dimensions":0}`:        "dimensions",
			`{"model":"m","input":"x","encoding_format":"x"}`: "encoding_format: expected float or base64",
		},
		ProtocolGeminiEmbed: {
			`{}`:                         "content: expected object",
			`{"content":{"parts":[]}}`:   "content.parts: at least one part",
			`{"content":{"parts":[{}]}}`: "content.parts[0]: only text parts",
			`{"content":{"parts":[{"text":"a"}]},"outputDimensionality":"8"}`: "outputDimensionality",
		},
		ProtocolGeminiBatchEmbed: {
			`{"requests":[]}`:              "requests: at least one request",
			`{"requests":[{"content":1}]}`: "requests[0].content: expected object",
			// One dimensions for all the inputs, or none for all.
			`{"requests":[{"content":{"parts":[{"text":"a"}]},"outputDimensionality":8},{"content":{"parts":[{"text":"b"}]},"outputDimensionality":16}]}`: "requests[1].outputDimensionality: every request",
			`{"requests":[{"content":{"parts":[{"text":"a"}]},"outputDimensionality":8},{"content":{"parts":[{"text":"b"}]}}]}`:                           "requests[1].outputDimensionality: every request",
			`{"requests":[{"content":{"parts":[{"text":"a"}]}},{"content":{"parts":[{"text":"b"}]},"outputDimensionality":8}]}`:                           "requests[1].outputDimensionality: every request",
		},
	} {
		in, _ := Builtin(protocol)
		for body, want := range cases {
			_, _, err := in.Inbound.Parse(context.Background(), ParseInput{Body: []byte(body), PathParams: map[string]string{ParamModel: "g"}})
			var re *RequestError
			require.True(t, errors.As(err, &re), "%s %s: %v", protocol, body, err)
			require.True(t, strings.Contains(err.Error(), want), "%s %s: %v, want %q", protocol, body, err, want)
		}
	}
}

// gemini.embed has no outbound side, and embeddings do not stream.
func TestEmbedSides(t *testing.T) {
	p, _ := Builtin(ProtocolGeminiEmbed)
	require.Nil(t, p.Outbound)
	require.Equal(t, TaskEmbed, p.Task)
	b, _ := Builtin(ProtocolGeminiBatchEmbed)
	require.Equal(t, p.API, b.API)
	_, err := embedReader{readOpenAIEmbed}.Event(Event{})
	require.ErrorIs(t, err, errEmbedStream)
	_, err = (&embedWriter{}).Write(nil)
	require.ErrorIs(t, err, errEmbedStream)
}
