package valkey

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// FlowSealer encrypts the state of an authorization and binds it to its flow and ID. *crypto.OAuthSessionSealer
// implements it.
type FlowSealer interface {
	Seal(flow, id string, plain []byte) ([]byte, error)
	Unseal(flow, id string, sealed []byte) ([]byte, error)
}

// SealedFlowStore keeps the state of started authorizations as encrypted JSON: it holds code verifiers and proxies.
type SealedFlowStore struct {
	client *Client
	sealer FlowSealer
}

// NewSealedFlowStore returns a store in client that encrypts with sealer.
func NewSealedFlowStore(client *Client, sealer FlowSealer) *SealedFlowStore {
	return &SealedFlowStore{client: client, sealer: sealer}
}

// Save stores state for ttl, replacing an earlier one.
func (s *SealedFlowStore) Save(ctx context.Context, flow, id string, state any, ttl time.Duration) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("valkey: encode flow state: %w", err)
	}
	sealed, err := s.sealer.Seal(flow, id, raw)
	if err != nil {
		return err
	}
	return s.client.SaveOAuthSession(ctx, flow, id, sealed, ttl)
}

// Load decodes the state into dst. It is ErrNotFound when the state expired, was taken or cannot be read.
func (s *SealedFlowStore) Load(ctx context.Context, flow, id string, dst any) error {
	sealed, err := s.client.GetOAuthSession(ctx, flow, id)
	if err != nil {
		return err
	}
	return s.open(flow, id, sealed, dst)
}

// Take is Load that removes the state in the same step: of several callers only one gets it.
func (s *SealedFlowStore) Take(ctx context.Context, flow, id string, dst any) error {
	key, err := s.client.oauthKey(flow, id)
	if err != nil {
		return err
	}
	sealed, err := s.client.rdb.GetDel(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("valkey: take flow state: %w", err)
	}
	return s.open(flow, id, sealed, dst)
}

// Delete removes the state.
func (s *SealedFlowStore) Delete(ctx context.Context, flow, id string) error {
	return s.client.DeleteOAuthSession(ctx, flow, id)
}

func (s *SealedFlowStore) open(flow, id string, sealed []byte, dst any) error {
	raw, err := s.sealer.Unseal(flow, id, sealed)
	if err == nil {
		err = json.Unmarshal(raw, dst)
	}
	if err != nil {
		return fmt.Errorf("%w: unreadable flow state: %v", ErrNotFound, err)
	}
	return nil
}
