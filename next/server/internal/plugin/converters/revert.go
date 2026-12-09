package converters

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// staleRow is a choice with what the database says of its provider.
type staleRow struct {
	Protocol   string          `gorm:"column:protocol"`
	Side       string          `gorm:"column:side"`
	Provider   string          `gorm:"column:provider_plugin_key"`
	Owner      string          `gorm:"column:owner"`
	Status     *string         `gorm:"column:status"` // nil: no such plugin
	Converters json.RawMessage `gorm:"column:converters"`
}

// reason is why the choice cannot stand, "" when it can. A plugin that is
// installed but not enabled yet, or in the middle of a rollout, keeps its
// choice: it was chosen to provide once it runs.
func (r staleRow) reason() string {
	switch {
	case r.Status == nil:
		return ReasonUninstalled
	case *r.Status == statusDisabled:
		return ReasonDisabled
	case *r.Status == statusEnabled && !declares(r.Converters, r.Protocol, convert.Side(r.Side)):
		return ReasonUndeclared
	}
	return ""
}

// providers reads every choice with its provider's status and the
// converters its active version declares, locking the choices.
func providers(db *gorm.DB) *gorm.DB {
	return db.Table("protocol_converter_choices AS c").
		Select("c.protocol, c.side, c.provider_plugin_key, c.owner, p.status, v.manifest -> 'converters' AS converters").
		Joins("LEFT JOIN plugins p ON p.key = c.provider_plugin_key").
		Joins("LEFT JOIN plugin_versions v ON v.plugin_key = p.key AND v.version = p.active_version").
		Order("c.protocol, c.side").Clauses(store.ForUpdate().Of("c"))
}

// Reconcile takes back every choice whose provider can no longer provide:
// its plugin is uninstalled or disabled, or the version it runs declares
// no such converter (design #25 §D.3 rule 6). The side goes back to the
// protocol's owner; each change is audited as the system's and the plugin
// administrators are told. It reads the database only, so any node may
// run it at any time, and a choice is taken back once.
func (s *Service) Reconcile(ctx context.Context) ([]Change, error) {
	var out []Change
	err := s.d.DB.Tx(ctx, func(tx *gorm.DB) error {
		out = out[:0]
		if err := store.XactLock(ctx, tx, lockKey); err != nil {
			return err
		}
		db := store.G(ctx, tx)
		var rows []staleRow
		if err := providers(db).Find(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			reason := r.reason()
			if reason == "" {
				continue
			}
			ch := Change{Protocol: r.Protocol, Side: convert.Side(r.Side), From: r.Provider, To: r.Owner, Action: ActionRevert, Reason: reason}
			if err := db.Where("protocol = ? AND side = ?", r.Protocol, r.Side).Delete(&model.ProtocolConverterChoice{}).Error; err != nil {
				return err
			}
			if err := audit.Audit(ctx, tx, 0, AuditRevert, AuditTarget, ch.target(), ch); err != nil {
				return err
			}
			out = append(out, ch)
		}
		return nil
	})
	if err != nil || len(out) == 0 {
		return nil, err
	}
	s.changed(ctx)
	s.noteReverted(ctx, out)
	return out, nil
}

// ReconcileTask is the cluster task that runs Reconcile.
const ReconcileTask = "core.converters.reconcile"

// ReconcileTaskSpec runs Reconcile and ApplyPending every minute on one
// node: what catches a change of a plugin no node heard of on the bus.
func (s *Service) ReconcileTaskSpec() core.TaskSpec {
	return core.TaskSpec{
		Name:  ReconcileTask,
		Title: core.LocalizedText{"en": "Reconcile converter choices", "zh": "同步转换器选择"},
		Description: core.LocalizedText{
			"en": "Hands a protocol's inbound side back to its owner when the plugin chosen to convert it was uninstalled, disabled, or no longer declares the converter, and applies the converter choices made while installing a plugin once it runs.",
			"zh": "被选中的转换器插件已卸载、停用或不再提供该转换器时，把协议的入站转换交还给协议的所有者；插件启用成功后，写入安装时选定的转换器。",
		},
		Scope:   core.TaskCluster,
		Every:   time.Minute,
		Timeout: time.Minute,
		Handler: func(ctx context.Context, _ core.TaskRun) (core.TaskResult, error) {
			reverted, err := s.Reconcile(ctx)
			if err != nil {
				return core.TaskResult{}, err
			}
			chosen, err := s.ApplyPending(ctx)
			return core.TaskResult{Count: len(reverted) + len(chosen)}, err
		},
	}
}

// HealthTask is the node task that runs the health check.
const HealthTask = "core.converters.health"

// HealthTaskSpec looks every minute, on every node, at how the plugin
// converters in effect did there (the calls are counted per node) and
// tells the administrators about one that keeps failing.
func (s *Service) HealthTaskSpec() core.TaskSpec {
	return core.TaskSpec{
		Name:  HealthTask,
		Title: core.LocalizedText{"en": "Check plugin converters", "zh": "检查插件转换器"},
		Description: core.LocalizedText{
			"en": "Looks at the failures of the plugin converters this node called in the last hour and notifies the plugin administrators about a converter that keeps failing, or that an enabled plugin chosen for a protocol does not serve on this node, once a day for each.",
			"zh": "查看本节点最近 1 小时调用插件转换器的失败情况；转换器持续失败，或被选中且已启用的插件在本节点没有提供转换器时，通知插件管理员，同一个转换器每天最多一次。",
		},
		Scope:   core.TaskNode,
		Every:   healthEvery,
		Timeout: 30 * time.Second,
		Handler: func(ctx context.Context, _ core.TaskRun) (core.TaskResult, error) {
			return core.TaskResult{Count: s.checkHealth(ctx)}, nil
		},
	}
}

// Start reads the database and follows plugin:events: after a change of a
// plugin this node reconciles and reads again, after a change of the
// choices (MessageType, sent once they are written) it only reads. The
// messages of a burst (a rollout sends several) make one pass. Stop ends
// it.
func (s *Service) Start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.mu.Lock()
	s.cancel, s.done = cancel, done
	if s.d.Bus != nil {
		s.unsub = s.d.Bus.Subscribe(core.ChannelPluginEvents, func(b []byte) { s.poke(!ownMessage(b)) })
	}
	s.mu.Unlock()
	// The node binds under what the database says from the start; the
	// loop's first pass reconciles.
	if err := s.Refresh(ctx); err != nil {
		slog.WarnContext(ctx, "converters: read the choices", "err", err)
	}
	s.rebindCurrent()
	s.poke(true)
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.settle):
			}
			s.sync(ctx, s.reconcile.Swap(false))
		}
	}()
}

// ownMessage reports a plugin:events message of this package: the choices
// changed, and whoever changed them has reconciled.
func ownMessage(b []byte) bool {
	var m struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(b, &m) == nil && m.Type == MessageType
}

// sync is one pass of the loop: it reads the database again, after
// reconciling when reconcile.
func (s *Service) sync(ctx context.Context, reconcile bool) {
	if reconcile {
		s.reconciled.Add(1)
		if _, err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "converters: reconcile the choices", "err", err)
		}
		if _, err := s.ApplyPending(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "converters: apply the choices of installs", "err", err)
		}
	}
	if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "converters: read the choices", "err", err)
	}
}

// poke wakes the loop; reconcile asks its next pass to reconcile.
func (s *Service) poke(reconcile bool) {
	if reconcile {
		s.reconcile.Store(true)
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Stop ends what Start began.
func (s *Service) Stop(ctx context.Context) {
	s.mu.Lock()
	cancel, done, unsub := s.cancel, s.done, s.unsub
	s.cancel, s.done, s.unsub = nil, nil, nil
	s.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
	}
}
