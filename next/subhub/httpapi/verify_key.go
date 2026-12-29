package httpapi

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// CheckVerifyKeyHash protects a management call against addressing the wrong account: when the caller sent the hash
// of the account key it holds, it must belong to accountKey, the active key of the target account. Otherwise the
// answer is 409 account_key_mismatch and the result false. Calls without the header pass.
func CheckVerifyKeyHash(c *gin.Context, id hubcore.HubIdentity, accountKey string) bool {
	expected := strings.ToLower(strings.TrimSpace(c.GetHeader(id.HeaderVerifyKeyHash())))
	if expected == "" {
		return true
	}
	accountKey = strings.TrimSpace(accountKey)
	if accountKey != "" && subtle.ConstantTimeCompare([]byte(crypto.HashToken(accountKey)), []byte(expected)) == 1 {
		return true
	}
	RespondError(c, http.StatusConflict, "account_key_mismatch", "account_api_key does not belong to target remote_account_id")
	return false
}
