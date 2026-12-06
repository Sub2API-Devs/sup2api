package pluginsdk

import (
	"slices"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// RequestModel returns the model to send upstream: the "model" of the body
// when it is a non-empty string, else meta.model. The core has already
// applied the account's model mapping (CONTRACTS §18) to both.
func RequestModel(in *pluginv1.ExecuteRequest) string {
	if m := gjson.GetBytes(in.GetBody(), "model"); m.Type == gjson.String && m.Str != "" {
		return m.Str
	}
	return in.GetMeta().GetModel()
}

// RequestStream reports whether the answer streams: either flag set is
// enough. meta.stream is the core's reading of the request; the body's
// "stream" counts when it is JSON true, since the core may force streaming
// into the body. A body's false does not undo meta.stream.
func RequestStream(in *pluginv1.ExecuteRequest) bool {
	return in.GetMeta().GetStream() || gjson.GetBytes(in.GetBody(), "stream").Type == gjson.True
}

// TestEndpoint is the platform endpoint the core names for protocol in an
// account test, the one to build the request for (path and stream mode):
// endpoints[i] of protocols[i] (CONTRACTS §156); "" when the core does not
// list protocol. The core sends the two lists equally long; lists of
// different lengths are the host's error, and a protocol without its
// endpoint gets "" as well.
func TestEndpoint(in *pluginv1.BuildTestRequestRequest, protocol string) string {
	i := slices.Index(in.GetProtocols(), protocol)
	if i < 0 || i >= len(in.GetEndpoints()) {
		return ""
	}
	return in.GetEndpoints()[i]
}
