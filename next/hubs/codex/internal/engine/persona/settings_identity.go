package persona

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

// applyIdentitySettings sets the client identity of s. The default originator belongs to the default User-Agent: next to
// another one an absent originator stays empty and follows from that User-Agent.
func applyIdentitySettings(s *Settings, m map[string]any) {
	s.UserAgent, _ = m["user_agent"].(string)
	s.Originator, _ = m["originator"].(string)
	if s.UserAgent == "" {
		s.UserAgent = DefaultUserAgent
		s.Originator = cmp.Or(s.Originator, DefaultOriginator)
	}
}

// CheckSubmittedIdentity refuses settings that clear user_agent. Leaving it out is fine, and so is an empty one in a row
// saved by an older version, which is why ParseAndValidateSettings accepts both. Anything malformed is left to that.
func CheckSubmittedIdentity(rawJSON []byte) error {
	var m map[string]any
	if json.Unmarshal(rawJSON, &m) != nil || m == nil {
		return nil
	}
	normalizeSettingsFieldAliases(m)
	if ua, ok := m["user_agent"].(string); ok && strings.TrimSpace(ua) == "" {
		msg := "user_agent must not be empty; choose a client identity / user_agent 不能为空，请选择客户端身份"
		return fieldcheck.Check(nil).Add("user_agent", "required", msg).Err()
	}
	return nil
}
