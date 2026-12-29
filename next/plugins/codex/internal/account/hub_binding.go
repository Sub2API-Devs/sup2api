package account

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// connection is the hub's address and management key of the plugin settings,
// for the shared hub client.
func (s *Service) connection() (hubBase, hubKey string) {
	st := s.settings()
	return st.HubBaseURL, st.HubAPIKey
}

func validHubAdminConfig(st *persona.Settings) (hubBase, hubKey string, ok bool) {
	if st == nil {
		return "", "", false
	}
	normURL, err := persona.NormalizeBaseURL(st.HubBaseURL)
	key := subhubclient.CleanSecret(st.HubAPIKey)
	if err != nil || normURL == "" || key == "" {
		return "", "", false
	}
	return normURL, key, true
}

// StoreHubBinding updates which codex-hub account accountID is bound to. A failure is logged:
// every later answer of the hub about the account writes the binding again.
func (s *Service) StoreHubBinding(ctx context.Context, accountID, remoteID int64, rawAccountKey string) {
	if _, err := s.bindings.Store(ctx, accountID, remoteID, rawAccountKey); err != nil {
		s.log().Warn("codex: store hub_binding", "account_id", accountID, "error", err.Error())
	}
}

// LoadHubBinding returns the binding of accountID, false when it has none or it cannot be read.
func (s *Service) LoadHubBinding(ctx context.Context, accountID int64) (subhubclient.HubBinding, bool) {
	b, ok := s.LoadHubBindingsMany(ctx, []int64{accountID})[accountID]
	return b, ok
}

// LoadHubBindingsMany returns the bindings of ids in one batch.
func (s *Service) LoadHubBindingsMany(ctx context.Context, ids []int64) map[int64]subhubclient.HubBinding {
	out, err := s.bindings.LoadMany(ctx, ids)
	if err != nil {
		s.log().Warn("codex: read hub_binding", "accounts", len(ids), "error", err.Error())
	}
	return out
}
