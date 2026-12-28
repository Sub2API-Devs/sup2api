package engine

import (
	"strings"

	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

const defaultWSPrewarmProbeJSON = `{"type":"response.create","model":"gpt-6-sol","generate":false,"input":[]}`

// synthesizeWSHandshakeSeed is the prewarm frame a handshake is shaped from when
// the caller sent none. The inbound x-codex-routing-hint only names its model.
func synthesizeWSHandshakeSeed(inboundHeaders map[string]string) []byte {
	model := routingHintModel(codexprim.LookupHeaderCI(inboundHeaders, "x-codex-routing-hint"))
	if model == "" {
		return []byte(defaultWSPrewarmProbeJSON)
	}
	patched, err := sjson.SetBytes([]byte(defaultWSPrewarmProbeJSON), "model", model)
	if err != nil {
		return []byte(defaultWSPrewarmProbeJSON)
	}
	return patched
}

// routingHintModel reads the model of a "model=<model>[;tier=<tier>]" hint. Every
// other segment is ignored: a request header never selects the service tier.
func routingHintModel(hint string) string {
	for segment := range strings.SplitSeq(hint, ";") {
		key, value, _ := strings.Cut(segment, "=")
		if strings.TrimSpace(key) != "model" {
			continue
		}
		if model := strings.TrimSpace(value); model != "" {
			return model
		}
	}
	return ""
}
