package subhubclient

import (
	"net/http"
	"slices"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// UsageRequest is the core's usage query of an account at its hub.
func UsageRequest(hubBase, accountKey string) *pluginv1.BuildQuotaRequestResponse {
	return &pluginv1.BuildQuotaRequestResponse{
		Method: http.MethodGet, Url: hubBase + HubAccountUsagePath,
		Headers: map[string]string{"authorization": "Bearer " + accountKey, "accept": "application/json"},
	}
}

// ProbeHeaders are the headers of a test request the core sends with an
// account: no client, user or API key is behind it.
func ProbeHeaders(id Identity, hubAPIKey, accountKey, protocol, model, accept string) map[string]string {
	out := map[string]string{
		"authorization": "Bearer " + accountKey, "accept": accept, "content-type": "application/json",
		strings.ToLower(id.HeaderIsProbe()):        "1",
		strings.ToLower(id.HeaderClientProtocol()): protocol,
		strings.ToLower(id.HeaderUpstreamModel()):  model,
	}
	for name, sig := range GatewaySigHeaders(id, hubAPIKey, accountKey, true, 0, 0) {
		out[strings.ToLower(name)] = sig
	}
	return out
}

// MergeWindows leaves one window of each key, the most used one, and adds an
// unknown one for each of declared that is missing. The core merges the answer
// into its snapshot by key: a window that is gone must not keep its last value.
func MergeWindows(windows []*pluginv1.QuotaWindow, declared ...string) []*pluginv1.QuotaWindow {
	var out []*pluginv1.QuotaWindow
	index := func(key string) int {
		return slices.IndexFunc(out, func(w *pluginv1.QuotaWindow) bool { return w.GetKey() == key })
	}
	for _, w := range windows {
		switch i := index(w.GetKey()); {
		case i < 0:
			out = append(out, w)
		case moreUsed(w, out[i]):
			out[i] = w
		}
	}
	for _, key := range declared {
		if index(key) < 0 {
			out = append(out, &pluginv1.QuotaWindow{Key: key, UtilizationUnknown: true})
		}
	}
	return out
}

func moreUsed(a, b *pluginv1.QuotaWindow) bool {
	switch {
	case a.GetUtilizationUnknown() != b.GetUtilizationUnknown():
		return !a.GetUtilizationUnknown()
	case a.GetUtilization() != b.GetUtilization():
		return a.GetUtilization() > b.GetUtilization()
	}
	return a.GetResetsAtUnix() > b.GetResetsAtUnix()
}
