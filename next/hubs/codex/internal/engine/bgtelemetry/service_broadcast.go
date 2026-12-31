package bgtelemetry

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// BroadcastHandler returns a pluginsdk.BroadcastFunc for BroadcastMux.OnTopic(simstate.BroadcastTopic, ...).
func (s *Service) BroadcastHandler() pluginsdk.BroadcastFunc {
	return func(ctx context.Context, b pluginsdk.Broadcast) error {
		return s.HandleBroadcast(ctx, b.Topic, b.Payload)
	}
}

// HandleBroadcast updates local L1 state in memory and schedules asynchronous peer actions ([P1] F-07 & [P2] F-13).
func (s *Service) HandleBroadcast(_ context.Context, topic string, payload []byte) error {
	msg, _, err := s.store.HandleBroadcast(topic, payload)
	if err != nil || msg.Event == "" || s.shuttingDown.Load() {
		return err
	}
	switch msg.Event {
	case BroadcastEventModelsETag:
		s.handleModelsETagBroadcast(msg.Key, msg.Value)
	case simstate.BroadcastEventClientStateSync:
		s.handleClientStateBroadcast(msg.Key, msg.Value)
	case BroadcastEventTelemetryCutoff:
		s.handleTelemetryCutoffBroadcast(msg.Value)
	case BroadcastEventAnalyticsCutoff:
		s.handleAnalyticsCutoffBroadcast(msg.Key, msg.Value)
	case simstate.BroadcastEventAccountEncSync:
		if len(msg.Value) == 0 {
			if acctID, ok := simstate.ParseAccountKeyWithPrefix(msg.Key, simstate.PrefixAccountEncRing); ok {
				s.stateMgr.ClearAccountHotEnc(acctID)
			}
		}
	case simstate.BroadcastEventWSLeaseSync:
		if len(msg.Value) == 0 {
			if acctID, ok := simstate.ParseAccountKeyWithPrefix(msg.Key, simstate.PrefixWSLeases); ok {
				s.stateMgr.ClearAccountLocalWSState(acctID)
			}
		}
	case BroadcastEventOwnerAuthAbort:
		s.handleOwnerAuthAbortBroadcast(msg.Key, msg.Value)
	}
	return nil
}

func (s *Service) handleTelemetryCutoffBroadcast(rawVal []byte) {
	parsed, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(string(rawVal)), `"`), 10, 64)
	if err != nil || parsed <= 0 {
		return
	}
	if _, advanced := s.advanceDisabledCutoffNano(parsed); advanced {
		s.shards.ClearAll()
		s.turns.DisableTelemetry()
		s.sender.DrainAllAndZero()
	}
}

func (s *Service) handleAnalyticsCutoffBroadcast(key string, rawVal []byte) {
	if s == nil || s.reporting == nil {
		return
	}
	parsed, ok := parsePersistedCutoffNano(rawVal)
	if !ok {
		return
	}
	if key == KeyAnalyticsInheritCutoff {
		if s.reporting.AdvanceInheritCutoff(parsed) {
			s.purgeDisabledOptionalTelemetry(func(acctID int64) bool {
				return !s.IsAccountReportingEnabled(acctID)
			})
		}
		return
	}
	if acctID, okAcct := simstate.ParseAccountKeyWithPrefix(key, PrefixAccountTelemetryCutoff); okAcct {
		if s.reporting.AdvanceAccountCutoff(acctID, parsed) && !s.IsAccountReportingEnabled(acctID) {
			s.purgeDisabledOptionalTelemetry(func(id int64) bool { return id == acctID })
		}
	}
}

func (s *Service) handleOwnerAuthAbortBroadcast(key string, rawVal []byte) {
	acctID, ok := simstate.ParseAccountKeyWithPrefix(key, PrefixOwnerAbort)
	if !ok {
		return
	}
	var abort OwnerAbortPayload
	if len(rawVal) > 0 {
		_ = json.Unmarshal(rawVal, &abort)
	}
	s.sender.InvalidateAccountEnabledCache(acctID)
	s.shards.DeleteHarvestLock(acctID)
	if abort.ForceStop {
		s.turns.PurgeAccount(acctID)
		s.sender.DrainAccountAndZero(acctID)
		s.ingest.ResetAccountFallback(acctID)
	}
	s.owners.AbortFromBroadcast(acctID, rawVal)
}

func (s *Service) handleModelsETagBroadcast(key string, rawVal []byte) {
	acctID, ok := simstate.ParseAccountKeyWithPrefix(key, simstate.PrefixClientState)
	if !ok || !s.owners.IsHoldingOwner(acctID) {
		return
	}
	var st ClientState
	if len(rawVal) > 0 && json.Unmarshal(rawVal, &st) == nil {
		if (st.ModelsETag != "" && st.ModelsETag == st.LastFetchedModelsETag) ||
			(st.LastFetchedModelsETag != "" && st.LastModelsAttemptMs > 0 && s.store.NowMs()-st.LastModelsAttemptMs < ModelsETagRetryBackoffMs) {
			return
		}
	}
	s.sender.EnqueueControl(func(cctx context.Context) {
		auth, okAuth := s.owners.RefreshHeldOwnerAuthByID(cctx, acctID)
		if !okAuth || auth.AccessToken == "" {
			return
		}
		s.sender.EnqueueHTTP(acctID, func() { auth.zero() }, func(sctx context.Context) {
			defer auth.zero()
			s.owners.FetchModelsBackgroundWithPurpose(sctx, acctID, auth, "maintenance")
		})
	})
}

func (s *Service) handleClientStateBroadcast(key string, rawVal []byte) {
	if acctID, ok := simstate.ParseAccountKeyWithPrefix(key, PrefixClientAuth); ok {
		s.auth.ClearMemo(acctID)
		if s.owners.IsHoldingOwner(acctID) {
			s.sender.EnqueueControl(func(cctx context.Context) {
				_, _ = s.owners.RefreshHeldOwnerAuthByID(cctx, acctID)
			})
		}
		return
	}
	acctID, ok := simstate.ParseAccountKeyWithPrefix(key, simstate.PrefixClientState)
	if !ok {
		return
	}
	var st ClientState
	if len(rawVal) > 0 && json.Unmarshal(rawVal, &st) == nil && st.PendingFlushPersona != nil {
		s.sender.EnqueueControl(func(cctx context.Context) {
			_ = s.shards.FlushLocalShardsAndDirty(cctx)
		})
	}
	if s.owners.IsHoldingOwner(acctID) {
		s.sender.EnqueueControl(func(cctx context.Context) {
			auth, _ := s.owners.RefreshHeldOwnerAuthByID(cctx, acctID)
			if auth.AccessToken == "" {
				s.owners.YieldTokenlessOwner(acctID)
			}
		})
	} else {
		s.owners.YieldTokenlessOwner(acctID)
	}
}
