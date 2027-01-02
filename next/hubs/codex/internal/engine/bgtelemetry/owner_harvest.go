package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

type harvestedShardRef struct {
	key   string
	shard *OtelMinuteShard
}

func (o *OwnerSupervisor) harvestAndExportShards(ctx context.Context, accountID int64, p persona.Persona, st *ClientState, now time.Time, includeCurrentMinute bool) {
	if ctx.Err() != nil || o.shuttingDown.Load() || !o.sender.IsTelemetryEnabled() {
		return
	}
	if accountID > 0 {
		hmu := o.shards.AccountHarvestLock(accountID)
		hmu.Lock()
		defer hmu.Unlock()
	}
	if ctx.Err() != nil || o.shuttingDown.Load() {
		return
	}
	curMin := now.Unix() / 60
	maxMin := curMin - 1
	if includeCurrentMinute {
		maxMin = curMin
	}
	if o.store.Host() == nil || o.store.Host().KV() == nil {
		_ = o.shards.DrainOfflineShards(accountID, maxMin)
		return
	}

	nodeIDs := o.shards.DiscoverActiveOtelNodes(ctx, accountID)
	var candidateKeys []string
	for _, nid := range nodeIDs {
		for m := curMin - 16; m <= maxMin; m++ {
			candidateKeys = append(candidateKeys, KeyOtelShard(accountID, m, nid))
		}
	}
	if len(candidateKeys) == 0 {
		return
	}
	reportingOn := o.sender.IsAccountReportingEnabled(accountID)
	cutoffNano := o.sender.AccountTelemetryCutoffNano(accountID)
	merged := NewOtelMinuteShard(maxMin, o.store.NodeID(), now.UnixNano())
	var harvested, stalePreCutoff []harvestedShardRef
	for chunk := range slices.Chunk(candidateKeys, protocol.KVBatchMaxKeys) {
		if ctx.Err() != nil || o.shuttingDown.Load() {
			break
		}
		vals, err := pluginsdk.KVGetMany(ctx, o.store.Host().KV(), simstate.Namespace, chunk)
		if err != nil || len(vals) != len(chunk) {
			continue
		}
		for i, kvVal := range vals {
			if !kvVal.Found || len(kvVal.Value) == 0 {
				continue
			}
			var sh OtelMinuteShard
			if json.Unmarshal(kvVal.Value, &sh) != nil {
				continue
			}
			ref := harvestedShardRef{key: chunk[i], shard: &sh}
			if !reportingOn || (cutoffNano > 0 && sh.EndNano > 0 && sh.EndNano <= cutoffNano) {
				stalePreCutoff = append(stalePreCutoff, ref)
				continue
			}
			merged.Merge(&sh)
			harvested = append(harvested, ref)
		}
	}
	for _, item := range stalePreCutoff {
		if ctx.Err() != nil || o.shuttingDown.Load() {
			return
		}
		o.shards.ClaimOrUpdateExportedShard(ctx, item.key, item.shard)
	}
	if len(harvested) == 0 || !merged.HasMetrics() || o.shuttingDown.Load() {
		return
	}

	startNano, endNano := o.computeContiguousExportWindow(ctx, accountID, st, merged, now.UnixNano())
	payloads, err := BuildOTLPMetricPayloadsWithWindow(p, merged, startNano, endNano)
	if err != nil || len(payloads) == 0 {
		return
	}
	for _, body := range payloads {
		if o.shuttingDown.Load() || ctx.Err() != nil {
			return
		}
		resp, perr := o.sender.PostOTLPMetrics(ctx, accountID, p, body)
		if perr != nil || resp == nil || resp.GetStatus() < 200 || resp.GetStatus() >= 300 {
			return
		}
	}
	for _, item := range harvested {
		o.shards.ClaimOrUpdateExportedShard(ctx, item.key, item.shard)
	}
	updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		if endNano <= cur.LastOTLPExportNano {
			return false
		}
		cur.LastOTLPExportNano = endNano
		return true
	})
	if ok && st != nil {
		st.LastOTLPExportNano = updated.LastOTLPExportNano
	}
}

func (o *OwnerSupervisor) computeContiguousExportWindow(ctx context.Context, accountID int64, st *ClientState, merged *OtelMinuteShard, nowNano int64) (int64, int64) {
	endNano := max(nowNano, merged.EndNano)
	var bootedNano, lastNano int64
	if st != nil {
		if st.BootedAtMs > 0 {
			bootedNano = st.BootedAtMs * 1_000_000
		}
		lastNano = st.LastOTLPExportNano
	}
	if rawFresh, okF := o.store.ReadBackendOnly(ctx, simstate.KeyClientState(accountID)); okF && len(rawFresh) > 0 {
		var freshSt ClientState
		if json.Unmarshal(rawFresh, &freshSt) == nil && freshSt.LastOTLPExportNano > lastNano {
			lastNano = freshSt.LastOTLPExportNano
		}
	}
	startNano := cmp.Or(lastNano, bootedNano, merged.StartNano)
	if lastNano > 0 && endNano <= lastNano {
		return lastNano, lastNano + 1_000_000
	}
	if startNano <= 0 || startNano >= endNano {
		startNano = max(endNano-1_000_000, 1)
	}
	return startNano, endNano
}
