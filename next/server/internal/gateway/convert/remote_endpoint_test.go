package convert

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// A plugin's reader is told the upstream endpoint the request was built
// for, as its builder was.
func TestRemoteReaderKnowsEndpoint(t *testing.T) {
	reg, _ := linesRegistry(t)
	conv, ok := reg.Resolve(canon.ProtocolChat, linesProtocol)
	require.True(t, ok)
	opt := Options{Ctx: t.Context(), Model: "gpt-x", UpstreamEndpoint: "lines_stream"}
	bound, _, err := conv.Prepare([]byte(`{"model":"gpt-x","stream":true,"messages":[{"role":"user","content":"hi"}]}`), opt)
	require.NoError(t, err)
	r, _, err := bound.(Replier).Reply(t.Context(), true, 0)
	require.NoError(t, err)
	ds, err := r.Feed([]byte("say hi\n"))
	require.NoError(t, err)
	require.Equal(t, "lines_stream", ds[0].Start.Model, "the endpoint the reader was told")
}
