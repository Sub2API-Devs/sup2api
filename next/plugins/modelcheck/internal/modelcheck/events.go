package modelcheck

import (
	"context"
	"encoding/json"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
)

// EventAccountDeleted is the core event of a deleted account (CONTRACTS §6).
const EventAccountDeleted = "account.deleted"

var _ pluginsdk.EventHandler = (*Plugin)(nil)

// OnEvents implements pluginsdk.EventHandler: a deleted account's results
// and history go with it. A batch is acked once its deletes are done; a
// failed delete acks nothing and the core redelivers the batch (deleting
// again is harmless).
func (p *Plugin) OnEvents(ctx context.Context, in *pluginv1.OnEventsRequest) (*pluginv1.OnEventsResponse, error) {
	events := in.GetEvents()
	if len(events) == 0 {
		return &pluginv1.OnEventsResponse{}, nil
	}
	last := events[len(events)-1].GetId()
	if ids := deletedAccounts(events); len(ids) > 0 {
		s, err := p.store(ctx)
		if err == nil {
			err = s.deleteAccounts(ctx, ids)
		}
		if err != nil {
			p.log.Warn("modelcheck: drop the results of deleted accounts failed", "accounts", len(ids), "through_event_id", last, "error", err.Error())
			return nil, status.Errorf(codes.Unavailable, "events through %d: %v", last, err)
		}
		p.publish(ctx)
	}
	return &pluginv1.OnEventsResponse{AckedThroughId: last}, nil
}

// deletedAccounts lists the accounts the events report deleted.
func deletedAccounts(events []*pluginv1.Event) []int64 {
	var ids []int64
	for _, ev := range events {
		var payload struct {
			AccountID int64 `json:"account_id"`
		}
		if ev.GetType() == EventAccountDeleted && json.Unmarshal([]byte(ev.GetPayloadJson()), &payload) == nil && payload.AccountID > 0 {
			ids = append(ids, payload.AccountID)
		}
	}
	return ids
}

// deleteAccounts drops the results, the history and any interactive probes of
// the accounts.
func (s store) deleteAccounts(ctx context.Context, ids []int64) error {
	return s.with(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("account_id IN ?", ids).Delete(&model.Result{}).Error; err != nil {
			return err
		}
		if err := tx.Where("account_id IN ?", ids).Delete(&model.Run{}).Error; err != nil {
			return err
		}
		return tx.Where("account_id IN ?", ids).Delete(&model.Probe{}).Error
	})
}
