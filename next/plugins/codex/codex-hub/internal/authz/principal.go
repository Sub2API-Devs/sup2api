package authz

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	principalContextKey   = "codex_hub.authz.principal"
	DefaultSessionSlide   = 24 * time.Hour
	DefaultAPIKeyCacheTTL = 5 * time.Minute
)

// PrincipalKind identifies how the current request was authenticated.
type PrincipalKind string

const (
	PrincipalSession    PrincipalKind = "session"
	PrincipalAdminKey   PrincipalKind = "admin_key"
	PrincipalAccountKey PrincipalKind = "account_key"
)

// Principal holds the authenticated caller identity attached to gin.Context.
type Principal struct {
	Kind      PrincipalKind `json:"kind"`
	UserID    int64         `json:"user_id,omitempty"`
	Role      string        `json:"role,omitempty"`
	APIKeyID  int64         `json:"api_key_id,omitempty"`
	AccountID int64         `json:"account_id,omitempty"`
	KeyPrefix string        `json:"key_prefix,omitempty"`
	RawToken  string        `json:"-"`
}

// Subject returns the Casbin RBAC subject string ("role:<role>", "key_type:admin", or "key_type:account").
func (p *Principal) Subject() string {
	if p == nil {
		return ""
	}
	switch p.Kind {
	case PrincipalSession:
		role := strings.TrimSpace(p.Role)
		if role == "" {
			return ""
		}
		if strings.HasPrefix(role, "role:") {
			return role
		}
		return "role:" + role
	case PrincipalAdminKey:
		return SubjectAdminKey
	case PrincipalAccountKey:
		return SubjectAccountKey
	default:
		return ""
	}
}

// IsAccountKey reports whether p is a single-account cxh_ak_... key.
func (p *Principal) IsAccountKey() bool {
	return p != nil && p.Kind == PrincipalAccountKey && p.AccountID > 0
}

// CanAccessAccount checks whether p may access targetAccountID.
// A cxh_ak_... key can ONLY access its own bound AccountID.
func (p *Principal) CanAccessAccount(targetAccountID int64) bool {
	if p == nil || targetAccountID <= 0 {
		return false
	}
	switch p.Kind {
	case PrincipalAccountKey:
		return p.AccountID > 0 && p.AccountID == targetAccountID
	case PrincipalSession, PrincipalAdminKey:
		return true
	default:
		return false
	}
}

// PrincipalFrom extracts the authenticated *Principal from gin.Context.
func PrincipalFrom(c *gin.Context) (*Principal, bool) {
	if c == nil {
		return nil, false
	}
	val, ok := c.Get(principalContextKey)
	if !ok {
		return nil, false
	}
	p, ok := val.(*Principal)
	return p, ok && p != nil
}

// SetPrincipal attaches p to gin.Context.
func SetPrincipal(c *gin.Context, p *Principal) {
	c.Set(principalContextKey, p)
}

// ExtractToken reads a Bearer token from Authorization or falls back to X-API-Key.
func ExtractToken(c *gin.Context) string {
	auth := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return strings.TrimSpace(c.GetHeader("X-API-Key"))
}

func abortJSON(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{
		"error": gin.H{
			"code":    code,
			"message": message,
		},
	})
}
