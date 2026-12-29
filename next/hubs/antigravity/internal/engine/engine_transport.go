package engine

import (
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	transportACP  = "acp"
	transportUTLS = "utls"
)

// ResolveTransport determines whether to dispatch via "acp" or "utls" based on settings.UpstreamEngine.
func (e *Engine) ResolveTransport(settings HubSettings) (string, *hubcore.HubError) {
	name, available := e.effectiveTransport(settings)
	if name == transportACP && !available {
		return "", &hubcore.HubError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       hubcore.TypeServer,
			Code:       hubcore.CodeLocalBridgeUnavailable,
			Message:    "Configured upstream_engine=acp, but agy CLI binary is unavailable / 已配置强制使用 acp 引擎，但未找到可执行的 agy 二进制",
		}
	}
	degraded := settings.UpstreamEngine == "auto" && !available && !IsLoopbackMockURL(settings.UpstreamBaseURL)
	if e.autoDegraded.Swap(degraded) != degraded && degraded {
		e.log.Warn("antigravity: upstream_engine=auto falls back to utls because the agy CLI is unavailable", "agy_bin", settings.AgyBin)
	}
	return name, nil
}

// resolveTransportFor is ResolveTransport for one request: agy takes no documents, audio, video or file references,
// so auto sends those through utls.
func (e *Engine) resolveTransportFor(settings HubSettings, rawReq map[string]any) (string, *hubcore.HubError) {
	name, err := e.ResolveTransport(settings)
	if name == transportACP && settings.UpstreamEngine == "auto" && hasNonImageMedia(rawReq) {
		name = transportUTLS
	}
	return name, err
}

// effectiveTransport tells which channel the settings lead to right now, and whether agy can run.
func (e *Engine) effectiveTransport(settings HubSettings) (name string, agyAvailable bool) {
	agyAvailable = e.acpPool != nil && acp.BinaryAvailable(settings.AgyBin)
	switch settings.UpstreamEngine {
	case transportACP, transportUTLS:
		return settings.UpstreamEngine, agyAvailable
	}
	if agyAvailable && !IsLoopbackMockURL(settings.UpstreamBaseURL) {
		return transportACP, true
	}
	return transportUTLS, agyAvailable
}

// EffectiveEngine reports the channel in use ("acp" or "utls") and whether the agy CLI can run, for /healthz.
func (e *Engine) EffectiveEngine() (name string, agyAvailable bool) {
	return e.effectiveTransport(e.Settings())
}

// BridgeHealthy reports true unless upstream_engine is explicitly pinned to "acp" without an executable agy binary.
func (e *Engine) BridgeHealthy() bool {
	name, available := e.EffectiveEngine()
	return name != transportACP || available
}

func hasNonImageMedia(rawReq map[string]any) bool {
	contents, _ := rawReq["contents"].([]any)
	for _, c := range contents {
		cm, _ := c.(map[string]any)
		for _, p := range asPartsSlice(cm["parts"]) {
			pm, _ := p.(map[string]any)
			if isNonImageMedia(pm) {
				return true
			}
		}
	}
	return false
}

func isNonImageMedia(part map[string]any) bool {
	if firstAny(part, "fileData", "file_data") != nil {
		return true
	}
	inline, _ := firstAny(part, "inlineData", "inline_data").(map[string]any)
	mime := strings.ToLower(firstString(inline, "mimeType", "mime_type"))
	return mime == "application/pdf" || strings.HasPrefix(mime, "audio/") || strings.HasPrefix(mime, "video/")
}
