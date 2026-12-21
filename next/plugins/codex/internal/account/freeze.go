package account

import (
	"context"
	"maps"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// FrozenUserAgentField records the user_agent value written by FreezeAgent
	// so UnfreezeAgent rolls back only frozen values.
	FrozenUserAgentField = "frozen_user_agent"

	// DefaultAgentPath is the admin route returning the effective default User-Agent.
	DefaultAgentPath = "/agent/default"
)

// DefaultAgent answers GET /agent/default.
type DefaultAgent struct {
	UserAgent string `json:"user_agent"`
}

// HandleDefaultAgent returns the effective User-Agent sent for an account without its own.
func (s *Service) HandleDefaultAgent(context.Context, *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	ua := (Credentials{}).ResolveAgent(s.settings()).UserAgent
	if ua == "" {
		ua = persona.DefaultUserAgent
	}
	return pluginsdk.DataResponse(DefaultAgent{UserAgent: ua}), nil
}

// FreezeAgent pins ua and the account's deterministic installation_id onto creds
// whenever user_agent is unset or a legacy host default and installation_id is empty.
func FreezeAgent(id int64, creds map[string]any, ua string) (out map[string]any, changed []string) {
	m := cloneCredMap(creds)
	if !m.ownUserAgent() && ua != "" {
		m["user_agent"] = ua
		m[FrozenUserAgentField] = ua
		changed = append(changed, "user_agent")
	}
	if m.emptyString("installation_id") && id > 0 {
		m["installation_id"] = codexprim.AccountInstallationID(id)
		changed = append(changed, "installation_id")
	}
	return m, changed
}

// UnfreezeAgent reverts a frozen user_agent if it still matches FrozenUserAgentField.
func UnfreezeAgent(creds map[string]any) (out map[string]any, changed []string) {
	m := cloneCredMap(creds)
	frozen, ok := m[FrozenUserAgentField]
	if !ok {
		return m, nil
	}
	delete(m, FrozenUserAgentField)
	if ua, isStr := m["user_agent"].(string); isStr && ua == frozen {
		delete(m, "user_agent")
		changed = append(changed, "user_agent")
	}
	return m, append(changed, FrozenUserAgentField)
}

func cloneCredMap(creds map[string]any) credMap {
	if creds == nil {
		return credMap{}
	}
	return credMap(maps.Clone(creds))
}

func (m credMap) ownUserAgent() bool {
	v, ok := m.str("user_agent")
	return !ok || persona.ExplicitUserAgent(strings.TrimSpace(v)) != ""
}

func (m credMap) emptyString(k string) bool {
	v, ok := m.str(k)
	return ok && strings.TrimSpace(v) == ""
}
