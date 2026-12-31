package bgtelemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func hasOutboundIdentityMismatch(expected, candidate accountAuthSnapshot) bool {
	expID := strings.TrimSpace(expected.ChatGPTAccountID)
	candID := strings.TrimSpace(candidate.ChatGPTAccountID)
	return expID != "" && candID != "" && expID != candID
}

// IsOutboundIdentityStale reports whether the account slot has been re-bound (RebindGeneration
// advanced) or cli:auth:<acct> now belongs to a different ChatGPTAccountID than auth.
func (a *AuthSync) IsOutboundIdentityStale(ctx context.Context, accountID int64, auth accountAuthSnapshot) bool {
	if accountID <= 0 {
		return false
	}
	if raw, ok := a.store.GetFresh(ctx, simstate.KeyClientState(accountID), simstate.TTLClientState); ok && len(raw) > 0 {
		var st ClientState
		if json.Unmarshal(raw, &st) == nil && st.RebindGeneration > auth.RebindGeneration {
			return true
		}
	}
	if strings.TrimSpace(auth.ChatGPTAccountID) == "" {
		return false
	}
	fresh, ok := a.LoadFreshClientAuth(ctx, accountID)
	if !ok || fresh.AccessToken == "" {
		return false
	}
	return fresh.RebindGeneration > auth.RebindGeneration || hasOutboundIdentityMismatch(auth, fresh)
}

func (a *AuthSync) RefreshOutboundClientAuth(ctx context.Context, accountID int64, fallback accountAuthSnapshot) (accountAuthSnapshot, bool) {
	origRebindGen := fallback.RebindGeneration
	var st ClientState
	hasSt := false
	if raw, ok := a.store.GetFresh(ctx, simstate.KeyClientState(accountID), simstate.TTLClientState); ok && len(raw) > 0 {
		hasSt = json.Unmarshal(raw, &st) == nil
		if hasSt && st.RebindGeneration > origRebindGen {
			return accountAuthSnapshot{}, false
		}
	}
	if fresh, ok := a.LoadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" {
		if fresh.RebindGeneration > origRebindGen || hasOutboundIdentityMismatch(fallback, fresh) {
			return accountAuthSnapshot{}, false
		}
		if !hasSt || fresh.RebindGeneration == st.RebindGeneration {
			a.owners.UpdateHeldOwnerAuth(accountID, fresh)
			fallback = fresh
		}
	}
	tok := strings.TrimSpace(fallback.AccessToken)
	if tok == "" {
		return accountAuthSnapshot{}, false
	}
	if !hasSt || !slices.Contains(st.RetiredTokenHashes, tokenShortHash(tok)) {
		return fallback, true
	}
	return a.retryFreshOutboundClientAuth(ctx, accountID, fallback, st)
}

func (a *AuthSync) retryFreshOutboundClientAuth(
	ctx context.Context, accountID int64, expected accountAuthSnapshot, st ClientState,
) (accountAuthSnapshot, bool) {
	retries := 1
	if st.LastTokenHash != "" && !slices.Contains(st.RetiredTokenHashes, st.LastTokenHash) {
		retries = 6
	}
	for attempt := range retries {
		if attempt > 0 {
			t := time.NewTimer(4 * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return accountAuthSnapshot{}, false
			case <-t.C:
			}
		}
		fresh, okF := a.LoadFreshClientAuth(ctx, accountID)
		if !okF || fresh.AccessToken == "" {
			continue
		}
		if fresh.RebindGeneration > expected.RebindGeneration || hasOutboundIdentityMismatch(expected, fresh) {
			return accountAuthSnapshot{}, false
		}
		if !slices.Contains(st.RetiredTokenHashes, tokenShortHash(fresh.AccessToken)) {
			a.owners.UpdateHeldOwnerAuth(accountID, fresh)
			return fresh, true
		}
	}
	return accountAuthSnapshot{}, false
}

// PostAnalyticsEvents posts a TrackEventsRequest payload to /backend-api/codex/analytics-events/events.
func (a *AuthSync) PostAnalyticsEvents(ctx context.Context, accountID int64, auth accountAuthSnapshot, payload []byte) (*pluginv1.ExecutionHTTPResponse, error) {
	if !a.sender.IsAccountReportingEnabled(accountID) {
		return nil, context.Canceled
	}
	enabled, checkOK := a.sender.CheckAccountEnabled(ctx, accountID)
	if !checkOK {
		return nil, context.Canceled
	}
	if !enabled {
		if a.sender.onAccountDisabled != nil {
			a.sender.onAccountDisabled(ctx, accountID)
		}
		return nil, context.Canceled
	}
	freshAuth, ok := a.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !ok {
		return nil, context.Canceled
	}
	targetURL := a.sender.ChatGPTURL("/backend-api/codex/analytics-events/events")
	h := a.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "analytics_events", true, false)
	h["content-type"] = "application/json"
	resp, err := a.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodPost, Url: targetURL,
		Headers: h, Body: payload, Background: true,
	}, 15*time.Second)
	if err == nil {
		a.CheckAuthRejected(ctx, accountID, freshAuth.AccessToken, resp)
	}
	return resp, err
}
