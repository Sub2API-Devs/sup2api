package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

func (a *AuthSync) SaveClientAuth(ctx context.Context, accountID int64, auth accountAuthSnapshot, cliState *ClientState, nowMs int64) accountAuthSnapshot {
	if accountID <= 0 || auth.AccessToken == "" {
		return auth
	}
	auth.ensureClaims()
	auth.Persona.ProxyURL = auth.ProxyURL
	auth.SavedAtMs = nowMs
	curHash := tokenShortHash(auth.AccessToken)
	knownRetired := a.collectKnownRetiredHashes(accountID, &auth, cliState, curHash)

	adopted := auth
	var retiredOldHash string
	var prevPersona persona.Persona
	var personaChanged bool

	res, committed, err := kvstore.CASUpdateJSON(ctx, a.store, KeyClientAuth(accountID), TTLClientAuth, kvstore.CASOptions[accountAuthSnapshot]{
		BackendOnly:      true,
		BroadcastEvent:   simstate.BroadcastEventClientStateSync,
		BroadcastAcctID:  accountID,
		BroadcastPayload: func(*accountAuthSnapshot) []byte { return nil },
	}, func(cur *accountAuthSnapshot, exists bool) (bool, error) {
		retiredOldHash, personaChanged = "", false
		if !exists || cur.AccessToken == "" {
			if auth.TokenGeneration == 0 {
				auth.TokenGeneration = 1
			}
			*cur, adopted = auth, auth
			return true, nil
		}
		return a.mergeExistingClientAuthCAS(ctx, accountID, cur, &auth, curHash, knownRetired, nowMs, &adopted, &retiredOldHash, &prevPersona, &personaChanged), nil
	})
	if err == nil && committed && res.AccessToken != "" {
		adopted = res
	}
	if adopted.AccessToken == auth.AccessToken {
		if dig, okDig := authDigestOf(adopted); okDig {
			a.memoMu.Lock()
			a.memo[accountID] = savedAuthDigest{digest: dig, savedAtMs: nowMs}
			a.memoMu.Unlock()
		}
		if personaChanged {
			a.HandlePersonaRotation(ctx, accountID, prevPersona, adopted.Persona, cliState)
		}
		if retiredOldHash != "" && retiredOldHash != curHash {
			a.recordRetiredTokenOnState(ctx, accountID, adopted, curHash, retiredOldHash, cliState)
		}
	}
	return adopted
}

func (a *AuthSync) mergeExistingClientAuthCAS(
	ctx context.Context, accountID int64, cur, auth *accountAuthSnapshot, curHash string, knownRetired []string, nowMs int64,
	adopted *accountAuthSnapshot, retiredOldHash *string, prevPersona *persona.Persona, personaChanged *bool,
) bool {
	cur.ensureClaims()
	cur.Persona.ProxyURL = cmp.Or(cur.Persona.ProxyURL, cur.ProxyURL)
	exHash := tokenShortHash(cur.AccessToken)
	if !auth.PinUserAgentVersion && cur.PinUserAgentVersion && cur.Persona.UserAgent == auth.Persona.UserAgent {
		auth.PinUserAgentVersion = true
	}
	if cur.Persona.UserAgent != "" && !personasTelemetryEqual(cur.Persona, auth.Persona) {
		*prevPersona, *personaChanged = cur.Persona, true
	}
	if exHash != curHash {
		if isTokenSnapshotOlder(*auth, *cur) || a.isHashRetired(ctx, accountID, curHash, knownRetired) {
			*adopted = *cur
			return false
		}
		*retiredOldHash = exHash
		if auth.TokenGeneration <= cur.TokenGeneration {
			auth.TokenGeneration = cur.TokenGeneration + 1
		}
		*cur, *adopted = *auth, *auth
		return true
	}
	auth.TokenGeneration = max(auth.TokenGeneration, cur.TokenGeneration)
	curCmp := *cur
	curCmp.SavedAtMs = auth.SavedAtMs
	if curCmp == *auth {
		cur.SavedAtMs = max(cur.SavedAtMs, nowMs)
		*adopted = *cur
		return true
	}
	*cur, *adopted = *auth, *auth
	return true
}

func (a *AuthSync) collectKnownRetiredHashes(accountID int64, auth *accountAuthSnapshot, cliState *ClientState, curHash string) []string {
	var out []string
	if cliState != nil {
		out = slices.Clone(cliState.RetiredTokenHashes)
		if auth.TokenGeneration == 0 && cliState.LastTokenHash == curHash {
			auth.TokenGeneration = cliState.TokenGeneration
		}
	}
	if rawSt, okSt := a.store.PeekL1(simstate.KeyClientState(accountID)); okSt && len(rawSt) > 0 {
		var l1St ClientState
		if json.Unmarshal(rawSt, &l1St) == nil {
			for _, h := range l1St.RetiredTokenHashes {
				out = appendRetiredTokenHash(out, h)
			}
			if auth.TokenGeneration == 0 && l1St.LastTokenHash == curHash {
				auth.TokenGeneration = l1St.TokenGeneration
			}
		}
	}
	return out
}

func (a *AuthSync) isHashRetired(ctx context.Context, accountID int64, hash string, known []string) bool {
	if slices.Contains(known, hash) {
		return true
	}
	raw, ok := a.store.ReadBackendOnly(ctx, simstate.KeyClientState(accountID))
	if !ok || len(raw) == 0 {
		return false
	}
	var st ClientState
	return json.Unmarshal(raw, &st) == nil && slices.Contains(st.RetiredTokenHashes, hash)
}

func (a *AuthSync) recordRetiredTokenOnState(ctx context.Context, accountID int64, adopted accountAuthSnapshot, curHash, retiredOldHash string, cliState *ClientState) {
	mergedSt, okSt := a.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(st *ClientState, _ bool) bool {
		if (adopted.TokenGeneration > 0 && st.TokenGeneration > adopted.TokenGeneration) ||
			isJWTStrictlyOlder(adopted.IssuedAtSec, adopted.ExpiresAtSec, st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec) ||
			slices.Contains(st.RetiredTokenHashes, curHash) {
			return false
		}
		st.RetiredTokenHashes = appendRetiredTokenHash(st.RetiredTokenHashes, retiredOldHash)
		st.LastTokenHash = curHash
		st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec = adopted.IssuedAtSec, adopted.ExpiresAtSec
		st.TokenGeneration = max(st.TokenGeneration+1, adopted.TokenGeneration)
		return true
	})
	if okSt && cliState != nil {
		*cliState = mergedSt
	}
}

func (a *AuthSync) RefreshOutboundClientAuth(ctx context.Context, accountID int64, fallback accountAuthSnapshot) (accountAuthSnapshot, bool) {
	if fresh, ok := a.LoadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" {
		a.owners.UpdateHeldOwnerAuth(accountID, fresh)
		fallback = fresh
	}
	tok := strings.TrimSpace(fallback.AccessToken)
	if tok == "" {
		return accountAuthSnapshot{}, false
	}
	raw, ok := a.store.GetFresh(ctx, simstate.KeyClientState(accountID), simstate.TTLClientState)
	if !ok || len(raw) == 0 {
		return fallback, true
	}
	var st ClientState
	if json.Unmarshal(raw, &st) != nil || !slices.Contains(st.RetiredTokenHashes, tokenShortHash(tok)) {
		return fallback, true
	}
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
		if fresh, okF := a.LoadFreshClientAuth(ctx, accountID); okF && fresh.AccessToken != "" &&
			!slices.Contains(st.RetiredTokenHashes, tokenShortHash(fresh.AccessToken)) {
			a.owners.UpdateHeldOwnerAuth(accountID, fresh)
			return fresh, true
		}
	}
	return accountAuthSnapshot{}, false
}

func (a *AuthSync) isWireTokenStale(ctx context.Context, accountID int64, usedToken string) bool {
	tok := strings.TrimSpace(usedToken)
	if accountID <= 0 || tok == "" {
		return false
	}
	h := tokenShortHash(tok)
	uIat, uExp := parseJWTClaims(tok)
	check := func(raw []byte) bool {
		var st ClientState
		return len(raw) > 0 && json.Unmarshal(raw, &st) == nil &&
			(slices.Contains(st.RetiredTokenHashes, h) || isJWTStrictlyOlder(uIat, uExp, st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec))
	}
	kState := simstate.KeyClientState(accountID)
	if rawL1, ok := a.store.PeekL1(kState); ok && check(rawL1) {
		return true
	}
	if rawFresh, ok := a.store.ReadBackendOnly(ctx, kState); ok && check(rawFresh) {
		return true
	}
	if fresh, ok := a.LoadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" && fresh.AccessToken != tok {
		return !isJWTStrictlyOlder(fresh.IssuedAtSec, fresh.ExpiresAtSec, uIat, uExp)
	}
	return false
}

func (a *AuthSync) CheckTokenRejected(ctx context.Context, accountID int64, usedToken string) bool {
	usedToken = strings.TrimSpace(usedToken)
	if usedToken != "" && a.isWireTokenStale(ctx, accountID, usedToken) {
		if fresh, ok := a.LoadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" && fresh.AccessToken != usedToken {
			a.owners.UpdateHeldOwnerAuth(accountID, fresh)
		}
		return false
	}
	rejectedHash := tokenShortHash(usedToken)
	if !a.DeleteClientAuthMatchingHash(ctx, accountID, rejectedHash) {
		if fresh, ok := a.LoadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" {
			a.owners.UpdateHeldOwnerAuth(accountID, fresh)
		}
		return false
	}
	if rejectedHash != "" {
		_, _ = a.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(st *ClientState, _ bool) bool {
			if slices.Contains(st.RetiredTokenHashes, rejectedHash) {
				return false
			}
			st.RetiredTokenHashes = appendRetiredTokenHash(st.RetiredTokenHashes, rejectedHash)
			return true
		})
	}
	a.owners.AbortMatchingToken(ctx, accountID, rejectedHash, false)
	payload, _ := json.Marshal(OwnerAbortPayload{RejectedTokenHash: rejectedHash})
	a.store.PublishState(ctx, BroadcastEventOwnerAuthAbort, accountID, KeyOwnerAbort(accountID), payload, 5*time.Second, 0)
	return true
}

func (a *AuthSync) HandlePersonaRotation(ctx context.Context, accountID int64, oldPersona, newPersona persona.Persona, cliState *ClientState) {
	nowMs := max(a.store.NowMs(), 1)
	newHash := personaTelemetryHash(newPersona)
	merged, ok := a.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		if cur.PendingFlushPersona == nil && oldPersona.UserAgent != "" {
			cp := oldPersona
			cur.PendingFlushPersona = &cp
		}
		cur.resetProcessResidency()
		cur.BootedAtMs, cur.PersonaHash = nowMs, newHash
		return true
	})
	if ok && cliState != nil {
		*cliState = merged
	}
	_ = a.store.DeleteNow(ctx, KeyStatsigState(accountID))
	a.owners.NudgeReboot(accountID)
	a.sender.EnqueueControl(func(cctx context.Context) {
		_ = a.shards.FlushLocalShardsAndDirty(cctx)
		a.owners.Nudge(accountID)
	})
}

func (a *AuthSync) OnPluginIdentityConfigured(userAgent, originator string) {
	ua, orig := strings.TrimSpace(userAgent), strings.TrimSpace(originator)
	a.pluginIdentMu.Lock()
	prevUA, prevOrig, hadInit := a.pluginDefaultUA, a.pluginDefaultOrig, a.pluginIdentSet
	a.pluginDefaultUA, a.pluginDefaultOrig, a.pluginIdentSet = ua, orig, true
	a.pluginIdentMu.Unlock()
	if hadInit && prevUA == ua && prevOrig == orig {
		return
	}
	a.ClearAllMemo()
	a.owners.NudgeAll()
}

func (a *AuthSync) SyncRefreshedAccountAuthWithPlan(
	ctx context.Context, accountID int64,
	oldAccessToken, newAccessToken, chatGPTAccountID, installationID, proxyURL, userAgent, originator string,
	fedRAMP bool, planType string,
) {
	newTok := strings.TrimSpace(newAccessToken)
	if accountID <= 0 || newTok == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	prevAuth, hasAuth := a.LoadFreshClientAuth(ctx, accountID)
	rawSt, hasSt := a.store.GetFresh(ctx, simstate.KeyClientState(accountID), simstate.TTLClientState)
	hasOwner := a.owners.HasLocalOwner(accountID)
	if !hasAuth && !hasSt && !hasOwner {
		return
	}
	pinVer := hasAuth && prevAuth.PinUserAgentVersion && strings.TrimSpace(userAgent) == prevAuth.Persona.UserAgent
	p := resolveTelemetryPersona(userAgent, originator, a.officialVersion, pinVer)
	p.ProxyURL = strings.TrimSpace(proxyURL)
	proxyFP := codexprim.ProxyFingerprint(proxyURL)
	instID := cmp.Or(strings.TrimSpace(installationID), codexprim.AccountInstallationID(accountID))
	snap := newAccountAuthSnapshot(newTok, chatGPTAccountID, instID, proxyURL, proxyFP, fedRAMP, p)
	snap.PinUserAgentVersion = pinVer
	newHash, oldHash := tokenShortHash(newTok), tokenShortHash(oldAccessToken)
	newPHash := personaTelemetryHash(p)
	cleanPlan := strings.ToLower(strings.TrimSpace(planType))

	var st ClientState
	if len(rawSt) > 0 {
		_ = json.Unmarshal(rawSt, &st)
	}
	tokenChanged := (hasAuth && prevAuth.AccessToken != "" && prevAuth.AccessToken != newTok) ||
		(oldHash != "" && oldHash != newHash)
	nowMs := max(a.store.NowMs(), 1)
	accepted, personaRotated := false, false
	mergedSt, okSt := a.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		accepted, personaRotated = false, false
		if slices.Contains(cur.RetiredTokenHashes, newHash) ||
			isJWTStrictlyOlder(snap.IssuedAtSec, snap.ExpiresAtSec, cur.LastTokenIssuedAtSec, cur.LastTokenExpiresAtSec) {
			return false
		}
		changed := false
		if newPHash != "" && cur.PersonaHash != "" && cur.PersonaHash != newPHash {
			cur.resetProcessResidency()
			cur.BootedAtMs = nowMs
			cur.PersonaHash, personaRotated, changed = newPHash, true, true
		}
		if cleanPlan != "" && cur.PlanType != cleanPlan {
			cur.PlanType, changed = cleanPlan, true
		}
		for _, rh := range []string{oldHash, cur.LastTokenHash} {
			if rh != "" && rh != newHash && !slices.Contains(cur.RetiredTokenHashes, rh) {
				cur.RetiredTokenHashes = appendRetiredTokenHash(cur.RetiredTokenHashes, rh)
				changed = true
			}
		}
		if cur.LastTokenHash != newHash || cur.TokenGeneration == 0 {
			if cur.LastTokenHash != "" && cur.LastTokenHash != newHash {
				tokenChanged = true
			}
			cur.TokenGeneration++
			cur.LastTokenHash = newHash
			cur.LastTokenIssuedAtSec, cur.LastTokenExpiresAtSec = snap.IssuedAtSec, snap.ExpiresAtSec
			changed = true
		}
		snap.TokenGeneration, accepted = cur.TokenGeneration, true
		return changed
	})
	if okSt || mergedSt.TokenGeneration > 0 {
		st = mergedSt
		snap.TokenGeneration = cmp.Or(snap.TokenGeneration, st.TokenGeneration)
	}
	if okSt && personaRotated {
		_ = a.store.DeleteNow(ctx, KeyStatsigState(accountID))
	}
	if !accepted && slices.Contains(st.RetiredTokenHashes, newHash) {
		return
	}
	if hasAuth || st.LastActiveMs > 0 || hasOwner {
		adopted := a.SaveClientAuth(ctx, accountID, snap, &st, a.store.NowMs())
		a.owners.UpdateHeldOwnerAuth(accountID, adopted)
		if tokenChanged && adopted.AccessToken == newTok {
			a.owners.clearPendingStatsigBackoffAndNudge(ctx, accountID)
		}
	}
}
