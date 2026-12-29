package engine

import (
	"context"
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

// DiscardHandshakeTurn drops the turn the handshake reserved when its first frame
// was refused; the connection stays usable for new turns.
func (s *UpstreamWSSession) DiscardHandshakeTurn(ctx context.Context) {
	if s == nil || s.engine == nil || s.engine.sim == nil || s.HandshakeLineage == nil || s.HandshakeLineage.TurnID == "" {
		return
	}
	l := s.HandshakeLineage
	s.engine.sim.DiscardRefusedTurn(ctx, s.accountID, l.LogicalThreadID, l.ThreadID, l.TurnID)
}
