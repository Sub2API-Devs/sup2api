package bgtelemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// EnsureThreadInitializedOnUpstreamStartWithMode emits codex_thread_initialized (with initialization_mode and forked_from_thread_id)
// and dispatches per-thread wham/settings/user fetch once per token generation.
func (o *OwnerSupervisor) EnsureThreadInitializedOnUpstreamStartWithMode(
	ctx context.Context, accountID int64,
	threadID, sessionID, model, threadSource, parentThreadID, subagent, initMode, forkedFromThreadID string,
	isSubagent bool, subagentDepth int, auth accountAuthSnapshot, now time.Time,
) {
	threadID = strings.TrimSpace(threadID)
	if accountID <= 0 || threadID == "" || o.shuttingDown.Load() {
		return
	}
	var cliState ClientState
	if rawSt, okSt := o.store.PeekL1(simstate.KeyClientState(accountID)); okSt && len(rawSt) > 0 {
		_ = json.Unmarshal(rawSt, &cliState)
	}
	curGen := max(auth.TokenGeneration, cliState.TokenGeneration, uint64(1))
	kInit := KeyThreadInit(accountID, threadID)
	if rawL1, okL1 := o.store.PeekL1(kInit); okL1 && len(rawL1) > 0 {
		stInit := decodeThreadInitState(rawL1)
		if stInit.Initialized && stInit.SettingsFetched && stInit.SettingsTokenGen == curGen {
			return
		}
	}
	lh, ok := o.store.TryAcquireLock(ctx, LockNameThreadInit(accountID, threadID), LockTTLThreadInit)
	if !ok {
		return
	}
	defer func() { _ = lh.Release(ctx) }()

	if rawFreshSt, okF := o.store.GetFresh(ctx, simstate.KeyClientState(accountID), simstate.TTLClientState); okF && len(rawFreshSt) > 0 {
		_ = json.Unmarshal(rawFreshSt, &cliState)
		curGen = max(auth.TokenGeneration, cliState.TokenGeneration, uint64(1))
	}
	var stInit ThreadInitState
	if rawInit, found := o.store.GetFresh(ctx, kInit, TTLThreadInit); found && len(rawInit) > 0 {
		stInit = decodeThreadInitState(rawInit)
	}
	needInit := !stInit.Initialized
	needSettings := (!stInit.SettingsFetched || stInit.SettingsTokenGen != curGen) && auth.AccessToken != ""
	if !needInit && !needSettings {
		return
	}
	dispatchSettings := needSettings
	if needSettings {
		stInit.SettingsFetched, stInit.SettingsTokenGen = true, curGen
	}
	if needInit {
		stInit.Initialized, stInit.InitializedAtSec = true, resolveThreadInitCreatedAtSec(threadID, now)
	}
	encodedInit, err := json.Marshal(stInit)
	if err != nil {
		return
	}
	_ = o.store.WriteNow(ctx, pluginsdk.KVItem{Key: kInit, Value: encodedInit, TTL: TTLThreadInit})
	o.store.PublishState(ctx, simstate.BroadcastEventThreadStateSync, accountID, kInit, encodedInit, TTLThreadInit, 0)

	if needInit {
		o.emitThreadInitializedTelemetry(accountID, kInit, threadID, sessionID, model, threadSource, parentThreadID, subagent, initMode, forkedFromThreadID, isSubagent, subagentDepth, stInit.InitializedAtSec, auth, now)
	}
	if dispatchSettings && auth.AccessToken != "" {
		o.enqueueThreadSettingsFetch(accountID, auth)
	}
}

func resolveThreadInitCreatedAtSec(threadID string, now time.Time) uint64 {
	if tsMs, ok := codexprim.ExtractUUIDv7UnixMs(threadID); ok && tsMs > 0 && tsMs <= now.UnixMilli() {
		return uint64(tsMs / 1000)
	}
	return uint64(max(now.Unix(), 0))
}

func (o *OwnerSupervisor) emitThreadInitializedTelemetry(
	accountID int64,
	kInit, threadID, sessionID, model, threadSource, parentThreadID, subagent, initMode, forkedFromThreadID string,
	isSubagent bool,
	subagentDepth int,
	initializedAtSec uint64,
	auth accountAuthSnapshot,
	now time.Time,
) {
	sessSrc := persona.ResolveOTLPSessionSourceWithDepth(auth.Persona, threadSource, subagent, parentThreadID, isSubagent, subagentDepth)
	o.shards.Record(accountID, now, func(sh *OtelMinuteShard) {
		sh.RecordThreadStarted(auth.Persona, model, sessSrc, now.UnixNano())
	})
	if auth.AccessToken == "" {
		return
	}
	payload, err := BuildThreadInitializedPayloadWithMode(auth.Persona, threadID, sessionID, model, threadSource, parentThreadID, subagent, initMode, forkedFromThreadID, isSubagent, initializedAtSec)
	if err != nil {
		return
	}
	authCopy := auth
	o.sender.EnqueueHTTP(accountID, func() { authCopy.zero() }, func(sctx context.Context) {
		defer authCopy.zero()
		resp, _ := o.auth.PostAnalyticsEvents(sctx, accountID, authCopy, payload)
		if resp != nil && resp.GetStatus() == http.StatusUnauthorized {
			_ = o.store.DeleteNow(sctx, kInit)
			o.store.PublishState(sctx, simstate.BroadcastEventThreadStateSync, accountID, kInit, nil, TTLThreadInit, 0)
		}
	})
}

func (o *OwnerSupervisor) enqueueThreadSettingsFetch(accountID int64, auth accountAuthSnapshot) {
	authCopy := auth
	o.sender.EnqueueHTTP(accountID, func() { authCopy.zero() }, func(sctx context.Context) {
		defer authCopy.zero()
		enabled, checkOK := o.sender.CheckAccountEnabled(sctx, accountID)
		if !checkOK {
			return
		}
		if !enabled {
			if o.sender.onAccountDisabled != nil {
				o.sender.onAccountDisabled(sctx, accountID)
			}
			return
		}
		var st ClientState
		_, _ = o.fetchUserSettingsBackground(sctx, accountID, authCopy, &st)
	})
}

func (o *OwnerSupervisor) StopAll(ctx context.Context) {
	o.auth.ClearAllMemo()
	owners := o.ShutdownDetachAll()
	var wg sync.WaitGroup
	for _, w := range owners {
		wg.Add(1)
		go func(worker *accountWorker) {
			defer wg.Done()
			o.auth.DeleteClientAuth(ctx, worker.accountID)
			worker.mu.Lock()
			rel := o.detachOwnerReleaseLocked(worker)
			worker.mu.Unlock()
			if rel != nil {
				rel(ctx)
			}
		}(w)
	}
	wg.Wait()
}

func (o *OwnerSupervisor) ShutdownDetachAll() []*accountWorker {
	o.mu.Lock()
	owners := make([]*accountWorker, 0, len(o.owners))
	for _, w := range o.owners {
		owners = append(owners, w)
	}
	clear(o.owners)
	o.mu.Unlock()
	for _, w := range owners {
		w.mu.Lock()
		if !w.stopped {
			w.stopped = true
			close(w.stopCh)
		}
		if w.stopKeep != nil {
			w.stopKeep()
			w.stopKeep = nil
		}
		w.auth.zero()
		w.pendingAuth.zero()
		w.mu.Unlock()
	}
	return owners
}
