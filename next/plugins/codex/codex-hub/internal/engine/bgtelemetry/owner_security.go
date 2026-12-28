package bgtelemetry

import (
	"context"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func isCodexTUIPersona(p persona.Persona) bool {
	return strings.EqualFold(strings.TrimSpace(p.ClientName), "codex-tui") ||
		strings.EqualFold(strings.TrimSpace(p.ClientName), "codex_tui") ||
		strings.EqualFold(strings.TrimSpace(p.Originator), "codex-tui") ||
		strings.EqualFold(strings.TrimSpace(p.Originator), "codex_tui")
}

// prefetchSecuritySetupBackground mirrors codex-rs/tui/src/security_setup.rs:63-124 &
// app-server/.../account_processor/security_setup.rs:25-114 on non-FedRAMP codex-tui startup:
// 3s timeout, BackendClient headers (no originator), and errors/404s are completely ignored.
func (o *OwnerSupervisor) prefetchSecuritySetupBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot) {
	if auth.FedRAMP || !isCodexTUIPersona(auth.Persona) {
		return
	}
	freshAuth, okAuth := o.auth.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !okAuth || freshAuth.FedRAMP || !isCodexTUIPersona(freshAuth.Persona) {
		return
	}
	targetURL := o.sender.ChatGPTURL("/backend-api/wham/security-setup")
	h := o.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "security_setup", false, true)
	_, _ = o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodGet, Url: targetURL, Headers: h, Background: true,
	}, SecuritySetupTimeout)
}

func (o *OwnerSupervisor) RecordModelsEndpointETag(ctx context.Context, accountID int64, etag string) {
	etag = strings.TrimSpace(etag)
	if accountID <= 0 || etag == "" {
		return
	}
	_, _ = o.auth.MutateClientState(ctx, accountID, BroadcastEventModelsETag, func(st *ClientState, _ bool) bool {
		if st.LastFetchedModelsETag == etag && st.ModelsETag == etag {
			return false
		}
		st.LastFetchedModelsETag, st.ModelsETag = etag, etag
		return true
	})
}
