package gateway

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// finishWriter writes a reply of one body as a plugin's writer may: the
// whole body with the finish, nothing at the close.
type finishWriter struct{ closed bool }

func (*finishWriter) Head() convert.WriteHead {
	return convert.WriteHead{Status: 200, ContentType: "application/json"}
}

func (*finishWriter) Write(ds []convert.Delta) ([]byte, error) {
	for _, d := range ds {
		if d.Op == convert.DeltaFinish {
			return []byte(`{"say":"hi"}`), nil
		}
	}
	return nil, nil
}

func (w *finishWriter) Close() ([]byte, error) { w.closed = true; return nil, nil }

var finished = []convert.Delta{{Op: convert.DeltaFinish, Finish: &canon.Finish{Reason: canon.FinishStop}}}

// A JSON answer converted whole keeps what the writer gave with the
// finish: the body of a plugin's writer is not dropped for the empty
// bytes of its close (t255: a talk.say client got a 200 without a body).
func TestOneBodyWrittenWithTheFinish(t *testing.T) {
	w := &finishWriter{}
	out, err := (&irReply{w: w}).finish(finished)
	require.NoError(t, err)
	require.Equal(t, `{"say":"hi"}`, string(out))
	require.True(t, w.closed)

	// The reply a stream-only upstream's events are collected into.
	k := &replyCollector{w: &finishWriter{}}
	require.NoError(t, k.add(finished, nil))
	body, err := k.body()
	require.NoError(t, err)
	require.Equal(t, `{"say":"hi"}`, string(body))
}
