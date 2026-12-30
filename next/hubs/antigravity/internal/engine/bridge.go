package engine

import (
	"net/http"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// transportACP names the only way out of the Hub: the official agy CLI.
const transportACP = "acp"

// EffectiveEngine names the channel in use and reports whether the agy CLI can run, for /healthz.
func (e *Engine) EffectiveEngine() (name string, agyAvailable bool) {
	return transportACP, e.BridgeHealthy()
}

// BridgeHealthy reports whether the agy CLI can run. Without it the Hub cannot reach Google at all.
func (e *Engine) BridgeHealthy() bool { return acp.BinaryAvailable(e.Settings().AgyBin) }

func (e *Engine) checkBridge() *hubcore.HubError {
	if e.BridgeHealthy() {
		return nil
	}
	return &hubcore.HubError{
		HTTPStatus: http.StatusServiceUnavailable,
		Type:       hubcore.TypeServer,
		Code:       hubcore.CodeLocalBridgeUnavailable,
		Message:    "The agy CLI binary is unavailable / 未找到可执行的 agy 程序",
	}
}
