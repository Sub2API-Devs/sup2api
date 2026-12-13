package account

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
)

// The console's flow (DESIGN-2026-12-05-PROTOCOL-FLOW §3.7): the only
// declared protocol serves every model, one conversion only a model.
func TestCheckProtocolsOnlyExitEntryModels(t *testing.T) {
	g, chatgpt, _ := protocolGen()
	served := typeServing{protocols: typeProtocols(g, chatgpt, bindingConverters{}), nativeOnly: nativeOnlyProtocols(g)}
	in := input{
		Protocols:      httpapi.Nullable[[]string]{Set: true},
		ExtraProtocols: &[]string{"openai.chat"},
		ModelProtocols: &[]core.ModelProtocolRule{{Models: []string{"gpt-image-2"}, Protocols: []string{"openai.responses", "openai.chat", "anthropic.messages"}}},
	}
	require.Empty(t, fieldErrors(in.checkProtocols(context.Background(), served, nil)))
}
