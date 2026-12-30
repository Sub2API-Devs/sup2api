package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// ReauthStore is what ResolveReauthTarget needs of a store.BaseStore.
type ReauthStore interface {
	ResolveAPIKey(ctx context.Context, rawKey string) (*store.ResolvedAPIKey, error)
	GetBaseAccount(ctx context.Context, id int64) (*store.BaseAccount, error)
}

// ResolveReauthTarget finds the existing account an authorization request names by accountIDs (zero means not given),
// by its key, or by several of them. It returns 0 when the request names none. All must name the same account. A key
// proves whose account it is, so an unknown or revoked one is refused even next to a valid ID. When ok is false the
// request has been answered.
func ResolveReauthTarget(c *gin.Context, st ReauthStore, accountKey string, accountIDs ...int64) (id int64, ok bool) {
	ctx := c.Request.Context()
	if key := strings.TrimSpace(accountKey); key != "" {
		resolved, err := st.ResolveAPIKey(ctx, key)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			respondStoreFailure(c)
			return 0, false
		}
		if err != nil || resolved.Kind != crypto.KeyKindAccount {
			RespondError(c, http.StatusNotFound, hubcore.CodeAccountNotFound, "No account has this key / 未找到对应的单号密钥")
			return 0, false
		}
		id = resolved.AccountID
	}
	for _, given := range accountIDs {
		if given < 0 {
			RespondError(c, http.StatusBadRequest, "invalid_account_id", "The account ID is invalid / 账号 ID 无效")
			return 0, false
		}
		if given > 0 && id > 0 && given != id {
			RespondError(c, http.StatusBadRequest, "account_mismatch",
				"account_id, remote_account_id and account_api_key name different accounts / 指定的账号 ID 与单号密钥不一致")
			return 0, false
		}
		id = max(id, given)
	}
	if id == 0 {
		return 0, true
	}
	switch _, err := st.GetBaseAccount(ctx, id); {
	case errors.Is(err, store.ErrNotFound):
		RespondError(c, http.StatusNotFound, hubcore.CodeAccountNotFound, "Account not found / 账号不存在")
		return 0, false
	case err != nil:
		respondStoreFailure(c)
		return 0, false
	}
	return id, true
}

func respondStoreFailure(c *gin.Context) {
	RespondError(c, http.StatusServiceUnavailable, hubcore.CodeServiceUnavailable, "The database is temporarily unavailable / 数据库暂时不可用，请稍后重试")
}
