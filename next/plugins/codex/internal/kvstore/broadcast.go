package kvstore

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const maxInlineBroadcastBytes = 32 * 1024

// BroadcastMsg is the generic wire envelope sent over Host.Publish to keep
// peer nodes' in-memory L1 caches synchronized without extra KV round-trips.
type BroadcastMsg struct {
	Event      string          `json:"event"`
	AccountID  int64           `json:"account_id,omitempty"`
	Key        string          `json:"key"`
	TTLSeconds int64           `json:"ttl_seconds,omitempty"`
	Revision   uint64          `json:"revision,omitempty"`
	Value      json.RawMessage `json:"value,omitempty"`
}

// PublishState publishes a best-effort L1 synchronization or invalidation broadcast.
// Values exceeding 32 KiB or non-JSON bytes omit Value so peers invalidate stale L1.
func (s *Store) PublishState(
	ctx context.Context,
	event string,
	accountID int64,
	key string,
	value []byte,
	ttl time.Duration,
	revision uint64,
) {
	if s.host == nil || s.broadcastTopic == "" || event == "" || key == "" {
		return
	}
	var rawVal json.RawMessage
	if len(value) > 0 && len(value) <= maxInlineBroadcastBytes && json.Valid(value) {
		rawVal = append(json.RawMessage(nil), value...)
	}
	var ttlSec int64
	if ttl > 0 {
		ttlSec = int64(ttl / time.Second)
		if ttl%time.Second != 0 {
			ttlSec++
		}
	}
	_ = s.PublishBroadcast(ctx, BroadcastMsg{
		Event:      event,
		AccountID:  accountID,
		Key:        key,
		TTLSeconds: ttlSec,
		Revision:   revision,
		Value:      rawVal,
	})
}

// PublishBroadcast marshals msg and sends it on BroadcastTopic if within MaxBroadcastPayload.
func (s *Store) PublishBroadcast(ctx context.Context, msg BroadcastMsg) error {
	if s.host == nil || s.broadcastTopic == "" || msg.Key == "" {
		return nil
	}
	if len(msg.Value) > maxInlineBroadcastBytes || (len(msg.Value) > 0 && !json.Valid(msg.Value)) {
		msg.Value = nil
	}
	payload, err := json.Marshal(msg)
	if err != nil || len(payload) > pluginsdk.MaxBroadcastPayload {
		return err
	}
	return s.host.Publish(ctx, s.broadcastTopic, payload)
}

// HandleBroadcast processes an incoming cluster broadcast message strictly in memory
// (zero Host.KV or Host.Publish calls). Stale out-of-order messages are rejected
// via monotonic Revision comparison and the optional AcceptBroadcastFunc ([P1] F-03).
// Accepted updates atomically bump keySeq, update/evict L1, and clear dirty[key].
func (s *Store) HandleBroadcast(topic string, payload []byte) (msg BroadcastMsg, accepted bool, err error) {
	if s.broadcastTopic == "" || topic != s.broadcastTopic || len(payload) == 0 {
		return BroadcastMsg{}, false, nil
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return BroadcastMsg{}, false, err
	}
	if msg.Key == "" {
		return msg, false, nil
	}

	incoming := bytes.TrimSpace(msg.Value)
	if string(incoming) == "null" {
		incoming = nil
	}

	ttl := time.Duration(msg.TTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}

	for {
		nowMs := s.NowMs()
		s.mu.RLock()
		snapSeq := s.keySeq[msg.Key]
		fn := s.acceptBroadcast
		existing, hasExisting := s.l1[msg.Key]
		if hasExisting && existing.expiresMs > 0 && nowMs >= existing.expiresMs {
			hasExisting = false
		}
		var existingCopy []byte
		var existingRev uint64
		if hasExisting {
			existingCopy = append([]byte(nil), existing.value...)
			existingRev = existing.revision
		}
		s.mu.RUnlock()

		if hasExisting && existingRev > 0 && msg.Revision > 0 && msg.Revision < existingRev {
			return msg, false, nil
		}
		if hasExisting && len(incoming) > 0 && fn != nil && !fn(msg.Key, existingCopy, incoming) {
			return msg, false, nil
		}

		s.mu.Lock()
		if s.keySeq[msg.Key] != snapSeq {
			s.mu.Unlock()
			continue
		}
		s.bumpSeqLocked(msg.Key)
		delete(s.dirty, msg.Key)
		if len(incoming) == 0 {
			delete(s.l1, msg.Key)
		} else {
			s.putL1Locked(msg.Key, incoming, ttl, msg.Revision, s.NowMs())
		}
		s.mu.Unlock()
		return msg, true, nil
	}
}
