package engine

import (
	"cmp"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// CodeProxyRequired is the error code of a call refused because the hub settings forbid direct connections.
const CodeProxyRequired = "proxy_required"

const proxyRequiredMessage = "proxy is required by hub settings (require_proxy=true) / 当前 Hub 已开启强制代理（require_proxy），禁止无代理直连"

// directForbidden reports whether a call with proxyURL would connect directly although the settings forbid it.
func (e *Engine) directForbidden(proxyURL string) bool {
	return strings.TrimSpace(proxyURL) == "" && e.Settings().EffectiveRequireProxy()
}

// checkProxyRequired returns a *hubcore.HubError when directForbidden.
func (e *Engine) checkProxyRequired(proxyURL string) error {
	if !e.directForbidden(proxyURL) {
		return nil
	}
	return &hubcore.HubError{
		HTTPStatus: http.StatusBadRequest,
		Type:       hubcore.TypeInvalidRequest,
		Code:       CodeProxyRequired,
		Message:    proxyRequiredMessage,
	}
}

// accountProxyFP is the fingerprint under which the client simulation keeps the state of an account behind proxyURL.
func accountProxyFP(proxyURL string) string {
	return codexprim.ProxyFingerprint(clientsim.FormatAccountProxyURL(&pluginv1.Account{Proxy: parseProxyURLToProto(proxyURL)}))
}

// rebindToLiveProxy fits headers that were built before the account's proxy may have changed to the proxy they are
// sent through: cookies given to another exit address are dropped, and the observation context names liveFP, so new
// cookies go to its jar. It returns the new context, or "" when nothing had changed.
func rebindToLiveProxy(headers map[string]string, liveFP string) string {
	obs, ok := simstate.ParseObsContext(lookupHeaderCI(headers, simstate.ObsHeaderName))
	if !ok || cmp.Or(obs.ProxyFP, codexprim.ProxyFingerprint("")) == liveFP {
		return ""
	}
	obs.ProxyFP = liveFP
	encoded := obs.Encode()
	for name := range headers {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "cookie":
			delete(headers, name)
		case simstate.ObsHeaderName:
			headers[name] = encoded
		}
	}
	return encoded
}
