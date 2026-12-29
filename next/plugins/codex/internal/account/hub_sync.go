package account

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const settingsPushTimeout = 5 * time.Second

// PushSettingsToHub sends st.HubSettingsPayload() to PUT <hubBase>/api/v1/settings.
func (s *Service) PushSettingsToHub(ctx context.Context, hubBase, hubKey string, st *persona.Settings) error {
	if s.host() == nil || hubBase == "" || hubKey == "" {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, settingsPushTimeout)
	defer cancel()
	r, err := s.fetchHubJSON(pctx, http.MethodPut, hubBase+subhubclient.HubSettingsPath, hubKey, st.HubSettingsPayload())
	if err != nil {
		return err
	}
	if !hubSucceeded(r, nil) {
		return errors.New(describeHubFailure(r, nil, hubKey))
	}
	return nil
}

// OnSettingsConfigured resets cached remote state and pulls authoritative global settings
// synchronously from codex-hub without overwriting remote state or spawning retry goroutines.
// If ValidateSettings just deferred an explicit remote settings push for a newly saved hub_base_url,
// that one-shot push is flushed first now that the host allowlists hub_base_url.
func (s *Service) OnSettingsConfigured(ctx context.Context, st *persona.Settings) {
	s.remote.Reset()
	s.invalidatePolicySync()
	hubBase, hubKey, ok := validHubAdminConfig(st)
	pending := s.pendingRemotePush.Swap(nil)
	if !ok || s.host() == nil {
		return
	}
	if pending != nil && pending.hubBase == hubBase && pending.hubKey == hubKey {
		if full, err := s.pushSubmittedSettings(ctx, hubBase, hubKey, pending.raw, pending.settings); err == nil {
			s.StoreRemoteSettings(full)
			return
		}
	}
	s.refreshRemoteSettingsIfStale(ctx)
}
