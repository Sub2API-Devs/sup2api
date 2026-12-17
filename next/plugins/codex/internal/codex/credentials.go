package codex

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
)

// credentials are the stored fields BuildUpstream and the refresh
// need. The full set is documented in docs/PLUGIN-CODEX.md §4.
type credentials struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	IDToken          string `json:"id_token"`
	ChatGPTAccountID string `json:"chatgpt_account_id"`
	// InstallationID is the account's own Codex installation id (UUIDv4,
	// filled in by ValidateCredentials and the authorizations).
	InstallationID string `json:"installation_id"`
	// UserAgent and Originator are the account's own client headers, ""
	// for none (agent.go).
	UserAgent  string `json:"user_agent"`
	Originator string `json:"originator"`
}

func parseCredentials(raw string) (credentials, error) {
	var c credentials
	if strings.TrimSpace(raw) == "" {
		return c, nil
	}
	err := json.Unmarshal([]byte(raw), &c)
	c.AccessToken = strings.TrimSpace(c.AccessToken)
	c.RefreshToken = strings.TrimSpace(c.RefreshToken)
	c.IDToken = strings.TrimSpace(c.IDToken)
	c.ChatGPTAccountID = strings.TrimSpace(c.ChatGPTAccountID)
	c.InstallationID = strings.TrimSpace(c.InstallationID)
	c.UserAgent = strings.TrimSpace(c.UserAgent)
	c.Originator = strings.TrimSpace(c.Originator)
	return c, err
}

// knownType reports whether the account type is one of the plugin's.
func knownType(typ string) bool { return typ == TypeDevice || typ == TypeOAuth }

// masked is the value the core shows (and sends back) for a stored
// sensitive field; it means "keep the stored value".
const masked = "******"

// ValidateCredentials implements pluginsdk.Platform. Only access_token is
// required: the refresh token and the identity fields are optional (an
// account without them simply cannot be renewed or shows no email). String
// fields are trimmed, expires_at becomes a number, and email /
// chatgpt_account_id / plan_type missing from the credentials are filled in
// from the id_token payload (see jwtClaims for why it is not verified).
func (p *Plugin) ValidateCredentials(_ context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	typ := in.GetAccountType()
	if !knownType(typ) {
		return invalid("account_type", "unsupported", "unsupported account type "+strconv.Quote(typ)+" / 不支持的账号类型"), nil
	}
	var m credMap
	if err := json.Unmarshal([]byte(orEmptyObject(in.GetCredentialsJson())), &m); err != nil || m == nil {
		return invalid("access_token", "invalid", "credentials must be a JSON object / 凭证必须是 JSON 对象"), nil
	}
	changed := m.trimStrings()
	if bad := m.checkStrings(); bad != nil {
		return bad, nil
	}
	expChanged, bad := m.normalizeExpiresAt()
	if bad != nil {
		return bad, nil
	}
	filled := m.fillIdentity()
	instFilled := m.fillInstallationID()
	out := &pluginv1.ValidateCredentialsResponse{}
	if changed || expChanged || filled || instFilled {
		b, _ := json.Marshal(m)
		out.NormalizedCredentialsJson = string(b)
	}
	return out, nil
}

// credMap is the submitted credential object ValidateCredentials checks and
// normalizes in place.
type credMap map[string]any

// stringFields are the optional credential fields that must be strings
// besides the client headers (agentError).
var stringFields = []string{"refresh_token", "id_token", "email", "chatgpt_account_id", "plan_type", "installation_id"}

// str reads a string field: ("", true) when absent or null, ok=false when
// the value is not a string.
func (m credMap) str(k string) (string, bool) {
	v, present := m[k]
	if !present || v == nil {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

// trimStrings trims every string value and reports whether one changed.
func (m credMap) trimStrings() bool {
	changed := false
	for k, v := range m {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != s {
			m[k] = strings.TrimSpace(s)
			changed = true
		}
	}
	return changed
}

// checkStrings requires a non-empty access_token, string-typed optional
// fields and client headers (agentFields) that can be sent as header values.
func (m credMap) checkStrings() *pluginv1.ValidateCredentialsResponse {
	at, ok := m.str("access_token")
	if !ok {
		return invalid("access_token", "pattern", "access_token must be a string / access_token 必须是字符串")
	}
	if at == "" {
		return invalid("access_token", "required", "access_token is required: authorize the account first / 请先完成授权以获取 access_token")
	}
	for _, k := range stringFields {
		v, ok := m.str(k)
		if !ok {
			return invalid(k, "pattern", k+" must be a string / "+k+" 必须是字符串")
		}
		if k == "installation_id" && v != "" && !isUUIDv4(v) {
			return invalid(k, "pattern", "installation_id must be a valid UUID v4 / installation_id 必须是合法的 UUID v4")
		}
	}
	if k, code, msg := m.savedAgentError(); k != "" {
		return invalid(k, code, msg)
	}
	return nil
}

// agentError names the first client header (agentFields) of m that is not a
// string or cannot be sent as a header value: its field, code and message,
// k "" when there is none. The account's credentials and the authorization
// routes, which carry the form's values (readCall), are checked alike.
func (m credMap) agentError() (k, code, msg string) {
	for _, k := range agentFields {
		v, ok := m.str(k)
		if !ok {
			return k, "pattern", k + " must be a string / " + k + " 必须是字符串"
		}
		if !paramoverride.ValidHeaderValue(v) {
			return k, "pattern", k + " must not contain control characters / " + k + " 不能包含控制字符"
		}
	}
	return "", "", ""
}

// savedAgentError is agentError plus the rule of a saved or authorizing
// user_agent: its system must be Linux (isLinuxUserAgent), "" for the
// default. Applied where a value is saved (ValidateCredentials,
// ValidateSettings) or an authorization sends the form's value (readCall),
// never at Configure or at request time: a stored value keeps working.
func (m credMap) savedAgentError() (k, code, msg string) {
	if k, code, msg = m.agentError(); k != "" {
		return k, code, msg
	}
	if ua, _ := m.str("user_agent"); ua != "" && !isLinuxUserAgent(ua) {
		return "user_agent", "linux_only", "the system in the User-Agent's parentheses must be Linux or a Linux distribution, e.g. (Ubuntu 24.4.0; x86_64): the plugin's TLS fingerprint is the official Linux build's, a macOS/Windows (or unrecognized) system would contradict it / User-Agent 括号里的系统必须是 Linux 或 Linux 发行版，例如 (Ubuntu 24.4.0; x86_64)：插件的 TLS 指纹固定为官方 Linux 版，macOS/Windows（或无法识别的）系统会与之矛盾"
	}
	return "", "", ""
}

// normalizeExpiresAt turns a string expires_at into a number (an empty one is
// dropped) and refuses anything that is not Unix seconds, a non-negative
// integer that fits int64, whether it came as a number or a string.
func (m credMap) normalizeExpiresAt() (changed bool, bad *pluginv1.ValidateCredentialsResponse) {
	const msg = "expires_at must be Unix seconds / expires_at 必须是 Unix 秒"
	switch v := m["expires_at"].(type) {
	case nil:
		return false, nil
	case float64:
		if v < 0 || v != math.Trunc(v) || v >= math.MaxInt64 {
			return false, invalid("expires_at", "pattern", msg)
		}
		return false, nil
	case string:
		if v == "" {
			delete(m, "expires_at")
			return true, nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return false, invalid("expires_at", "pattern", msg)
		}
		m["expires_at"] = n
		return true, nil
	default:
		return false, invalid("expires_at", "pattern", msg)
	}
}

// fillIdentity fills email, plan_type and chatgpt_account_id from the
// submitted id_token where the credentials leave them empty. A masked
// id_token ("******", the stored one) is not read.
func (m credMap) fillIdentity() bool {
	idt, _ := m.str("id_token")
	if idt == "" || idt == masked {
		return false
	}
	id := parseIdentity(idt, "")
	changed := false
	fill := func(k, v string) {
		if cur, _ := m.str(k); cur == "" && v != "" {
			m[k] = v
			changed = true
		}
	}
	fill("email", id.Email)
	fill("plan_type", id.PlanType)
	fill("chatgpt_account_id", id.AccountID)
	return changed
}

// fillInstallationID ensures every saved Codex account in sub2api persists its
// own dedicated UUIDv4 installation_id alongside its credentials.
func (m credMap) fillInstallationID() bool {
	if cur, _ := m.str("installation_id"); cur != "" {
		return false
	}
	m["installation_id"] = newUUID()
	return true
}

// invalid is the ValidateCredentials answer refusing field.
func invalid(field, code, msg string) *pluginv1.ValidateCredentialsResponse {
	return accountform.Invalid(accountform.FieldError(field, code, msg))
}

func orEmptyObject(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}
