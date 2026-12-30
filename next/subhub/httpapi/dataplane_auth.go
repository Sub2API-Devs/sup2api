package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// The error types only authentication and authorization use.
const (
	typeAuthentication = "authentication_error"
	typePermission     = "permission_error"
)

// DataplaneAuth decides who may call the upstream through which account. Callers act on its answers: a refused key
// takes the account out of use, so a failure of the Hub itself is always 503 service_unavailable.
type DataplaneAuth struct {
	Identity hubcore.HubIdentity
	Auth     *authz.Service
	Enforcer authz.DecisionEnforcer
	Token    func(*gin.Context) string // default authz.ExtractToken
}

// Refuse answers a data-plane call with an error and ends its handler chain.
func Refuse(c *gin.Context, status int, errType, code, message string) {
	WriteHubError(c, &hubcore.HubError{HTTPStatus: status, Type: errType, Code: code, Message: message})
	c.Abort()
}

// Middleware authenticates the caller; authz.PrincipalFrom returns it to the handlers.
func (d *DataplaneAuth) Middleware(c *gin.Context) {
	if _, ok := d.Authenticate(c); ok {
		c.Next()
	}
}

// Authenticate checks the caller's key and answers the request when it is not valid.
func (d *DataplaneAuth) Authenticate(c *gin.Context) (*authz.Principal, bool) {
	extract := d.Token
	if extract == nil {
		extract = authz.ExtractToken
	}
	token := extract(c)
	if token == "" {
		Refuse(c, http.StatusUnauthorized, typeAuthentication, "unauthorized", "Missing API key / 缺少 API Key")
		return nil, false
	}
	p, status, code, message := d.Auth.AuthenticateToken(c.Request.Context(), token)
	switch {
	case status >= http.StatusInternalServerError:
		Refuse(c, http.StatusServiceUnavailable, hubcore.TypeServer, hubcore.CodeServiceUnavailable, message)
		return nil, false
	case status != 0:
		Refuse(c, status, typeAuthentication, code, message)
		return nil, false
	}
	authz.SetPrincipal(c, p)
	return p, true
}

// Target returns the account of a call: the one of the account key, or the one a manager names in the account header.
// resource is what an account key must be allowed to invoke. The request is answered when there is none.
func (d *DataplaneAuth) Target(c *gin.Context, p *authz.Principal, resource string) (int64, bool) {
	action := authz.ActionInvoke
	if !p.IsAccountKey() {
		resource, action = authz.ResourceAccounts, authz.ActionWrite
	}
	allowed, err := d.Enforcer.Enforce(p.Subject(), resource, action)
	if err != nil {
		Refuse(c, http.StatusServiceUnavailable, hubcore.TypeServer, hubcore.CodeServiceUnavailable, "Authorization check failed / 权限校验失败")
		return 0, false
	}
	named := strings.TrimSpace(c.GetHeader(d.Identity.HeaderAccountID()))
	if !allowed || (named == "" && !p.IsAccountKey()) {
		Refuse(c, http.StatusForbidden, typePermission, "account_key_required", "An account key is required / 需要使用单号密钥调用")
		return 0, false
	}
	if named == "" {
		return p.AccountID, true
	}
	id, err := strconv.ParseInt(named, 10, 64)
	switch {
	case p.IsAccountKey() && (err != nil || id != p.AccountID):
		Refuse(c, http.StatusForbidden, typePermission, "cross_account_denied", "The key belongs to another account / 禁止跨账号调用")
		return 0, false
	case err != nil || id <= 0:
		Refuse(c, http.StatusBadRequest, hubcore.TypeInvalidRequest, "invalid_account_id", "Invalid account ID header / 目标账号标识无效")
		return 0, false
	}
	return id, true
}

// CheckActiveKey refuses an account key that is no longer activeKeyID, the current one of its account: the key cache
// may be a moment behind a rotation.
func (d *DataplaneAuth) CheckActiveKey(c *gin.Context, p *authz.Principal, activeKeyID int64) bool {
	if !p.IsAccountKey() || (p.APIKeyID > 0 && p.APIKeyID == activeKeyID) {
		return true
	}
	Refuse(c, http.StatusUnauthorized, typeAuthentication, hubcore.CodeInvalidAPIKey, "Invalid or revoked API key / API Key 无效或已吊销")
	return false
}
