package httpapi

import (
	"context"
	"errors"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

// GetAccountWithActiveKey loads decrypted runtime credentials, proxy URL, metadata,
// and the active bound account API key ID for accountID in a single store lookup.
func (b *StoreAccountBackend) GetAccountWithActiveKey(ctx context.Context, accountID int64) (*engine.AccountRuntimeInfo, int64, error) {
	if b == nil || b.st == nil {
		return nil, 0, errors.New("httpapi: store backend not configured")
	}
	rt, err := b.st.GetAccountRuntimeByID(ctx, accountID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, 0, engine.ErrAccountNotFound
		}
		return nil, 0, err
	}
	info := RuntimeToEngineInfo(*rt)
	return &info, rt.ActiveAPIKeyID, nil
}

// TryLock acquires a distributed Valkey lock for ttl.
func (a *ValkeyEngineAdapter) TryLock(ctx context.Context, name string, ttl time.Duration) (func(context.Context), bool, error) {
	if a == nil || a.vk == nil {
		return nil, false, errors.New("httpapi: valkey client not configured")
	}
	return a.vk.TryLock(ctx, name, ttl)
}

// AcquireLock acquires a distributed Valkey lock under an explicit owner token.
func (a *ValkeyEngineAdapter) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if a == nil || a.vk == nil {
		return false, errors.New("httpapi: valkey client not configured")
	}
	return a.vk.AcquireLock(ctx, name, owner, ttl)
}

// RenewLock atomically extends a distributed Valkey lock TTL when still owned by owner.
func (a *ValkeyEngineAdapter) RenewLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if a == nil || a.vk == nil {
		return false, errors.New("httpapi: valkey client not configured")
	}
	return a.vk.RenewLock(ctx, name, owner, ttl)
}

// ReleaseLock deletes a distributed Valkey lock only when still owned by owner.
func (a *ValkeyEngineAdapter) ReleaseLock(ctx context.Context, name, owner string) error {
	if a == nil || a.vk == nil {
		return nil
	}
	return a.vk.ReleaseLock(ctx, name, owner)
}
