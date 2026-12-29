package hubcfg

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	MaxGzipRequestMinBytes   = 128 * 1024 * 1024
	MaxActiveSessionsLimit   = 10000
	MinSessionIdleTimeoutSec = 60
	MaxSessionIdleTimeoutSec = 86400
	MinSessionRecycleTurns   = 20
	MaxSessionRecycleTurns   = 100000
)

// Settings holds the local connection credentials persisted in Sup2API for
// connecting to antigravity-hub.
type Settings struct {
	HubBaseURL string `json:"hub_base_url"`
	HubAPIKey  string `json:"hub_api_key"`
}

// DefaultSettings returns an empty connection settings snapshot.
func DefaultSettings() *Settings {
	return &Settings{}
}

// RemoteSettings mirrors antigravity-hub's authoritative global settings
// (GET / PUT /api/v1/settings).
type RemoteSettings struct {
	UpstreamEngine         string   `json:"upstream_engine"`
	AgyBin                 string   `json:"agy_bin"`
	UpstreamBaseURL        string   `json:"upstream_base_url"`
	FallbackProjectID      string   `json:"fallback_project_id"`
	ClientPersona          string   `json:"client_persona"`
	ClientVersion          string   `json:"client_version"`
	UTLSProfile            string   `json:"utls_profile"`
	UTLSHTTP2              bool     `json:"utls_http2"`
	SessionIdleTimeoutSec  int      `json:"session_idle_timeout_sec"`
	MaxActiveSessions      int      `json:"max_active_sessions"`
	SessionRecycleTurns    int      `json:"session_recycle_turns"`
	RequireProxy           bool     `json:"require_proxy"`
	VerifyEgressOnLogin    bool     `json:"verify_egress_on_login"`
	BlockDatacenterASN     bool     `json:"block_datacenter_asn"`
	BlockSameSubnet24      bool     `json:"block_same_subnet24"`
	BlockTaintedIP         bool     `json:"block_tainted_ip"`
	BlockSharedEgress      bool     `json:"block_shared_egress"`
	HighRiskProxyHosts     []string `json:"high_risk_proxy_hosts"`
	EgressCheckURL         string   `json:"egress_check_url"`
	QuotaGateEnabled       bool     `json:"quota_gate_enabled"`
	MinRemainingFraction   float64  `json:"min_remaining_fraction"`
	BlockBannedFamilyGroup bool     `json:"block_banned_family_group"`
	NormalizeRequests      bool     `json:"normalize_requests"`
	StripBillingHeaders    bool     `json:"strip_billing_headers"`
	GzipRequestMinBytes    int      `json:"gzip_request_min_bytes"`
}

// DefaultRemoteSettings returns the canonical default HubSettings values.
func DefaultRemoteSettings() RemoteSettings {
	return RemoteSettings{
		UpstreamEngine:         "auto",
		AgyBin:                 "/usr/local/bin/agy",
		UpstreamBaseURL:        "https://daily-cloudcode-pa.googleapis.com",
		FallbackProjectID:      "bamboo-precept-lgxtn",
		ClientPersona:          "cli",
		ClientVersion:          "1.6.0",
		UTLSProfile:            "golang",
		UTLSHTTP2:              false,
		SessionIdleTimeoutSec:  900,
		MaxActiveSessions:      0,
		SessionRecycleTurns:    250,
		RequireProxy:           false,
		VerifyEgressOnLogin:    false,
		BlockDatacenterASN:     false,
		BlockSameSubnet24:      false,
		BlockTaintedIP:         false,
		BlockSharedEgress:      false,
		HighRiskProxyHosts:     []string{"isp.decodo.com", "accel.ipflygates.com"},
		EgressCheckURL:         "https://ipinfo.io/json",
		QuotaGateEnabled:       true,
		MinRemainingFraction:   0,
		BlockBannedFamilyGroup: true,
		NormalizeRequests:      true,
		StripBillingHeaders:    true,
		GzipRequestMinBytes:    0,
	}
}

// CloneRemoteSettings returns a deep copy of r.
func CloneRemoteSettings(r RemoteSettings) RemoteSettings {
	cp := r
	if r.HighRiskProxyHosts != nil {
		cp.HighRiskProxyHosts = slices.Clone(r.HighRiskProxyHosts)
	} else {
		cp.HighRiskProxyHosts = []string{}
	}
	return cp
}

// ParseAndValidateSettings validates local plugin settings JSON and returns
// the normalized connection-only JSON when normalization is needed.
func ParseAndValidateSettings(raw []byte) (*Settings, json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return DefaultSettings(), nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, nil, pluginsdk.FieldErrors{}.Add("", "invalid_json", "settings must be a JSON object / 设置必须是 JSON 对象").Err()
	}
	var wire Settings
	if err := decodeConnectionFields(obj, &wire); err != nil {
		return nil, nil, err
	}
	var fc pluginsdk.FieldErrors
	normURL, urlErr := NormalizeBaseURL(wire.HubBaseURL)
	if urlErr != nil {
		fc = fc.Add("hub_base_url", "invalid_url", urlErr.Error())
	}
	rawKey := strings.TrimSpace(wire.HubAPIKey)
	if rawKey != "" && rawKey != subhubclient.MaskedSecret && !IsValidSecretToken(rawKey) {
		fc = fc.Add("hub_api_key", "pattern", "hub_api_key must not contain spaces or control characters / 管理密钥不能包含空格或控制字符")
	}
	if err := fc.Err(); err != nil {
		return nil, nil, err
	}
	out := &Settings{HubBaseURL: normURL, HubAPIKey: rawKey}
	canon, _ := json.Marshal(out)
	if needsSettingsNormalization(obj, wire, out) {
		return out, canon, nil
	}
	return out, nil, nil
}

func decodeConnectionFields(obj map[string]json.RawMessage, out *Settings) error {
	var fc pluginsdk.FieldErrors
	if v, ok := obj["hub_base_url"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		if json.Unmarshal(v, &out.HubBaseURL) != nil {
			fc = fc.Add("hub_base_url", "type", "hub_base_url must be a string / hub_base_url 必须是字符串")
		}
	}
	if v, ok := obj["hub_api_key"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		if json.Unmarshal(v, &out.HubAPIKey) != nil {
			fc = fc.Add("hub_api_key", "type", "hub_api_key must be a string / hub_api_key 必须是字符串")
		}
	}
	return fc.Err()
}

func needsSettingsNormalization(obj map[string]json.RawMessage, wire Settings, norm *Settings) bool {
	if wire.HubBaseURL != norm.HubBaseURL || wire.HubAPIKey != norm.HubAPIKey {
		return true
	}
	for k := range obj {
		if k != "hub_base_url" && k != "hub_api_key" {
			return true
		}
	}
	return false
}

// HasHubSettingsFields reports whether data looks like an antigravity-hub
// settings payload rather than an unrelated service response.
func HasHubSettingsFields(data gjson.Result) bool {
	if !data.IsObject() {
		return false
	}
	return data.Get("upstream_engine").Exists() ||
		data.Get("client_persona").Exists() ||
		data.Get("session_idle_timeout_sec").Exists() ||
		data.Get("quota_gate_enabled").Exists()
}

// ParseRemoteSettingsFromHubData parses a HubSettings JSON object, filling any
// omitted fields from DefaultRemoteSettings.
func ParseRemoteSettingsFromHubData(data gjson.Result) RemoteSettings {
	out := DefaultRemoteSettings()
	if !data.IsObject() {
		return out
	}
	_ = json.Unmarshal([]byte(data.Raw), &out)
	return normalizeRemoteFields(out)
}

// ParseRemoteSettingsPatch validates a PUT /hub/settings payload and returns the
// submitted fields only, normalized. Fields the hub settings do not have are
// left out; null is refused, as it would not say which value is meant.
func ParseRemoteSettingsPatch(raw []byte) (map[string]json.RawMessage, error) {
	validated, err := ParseAndValidateRemoteSettings(raw)
	if err != nil {
		return nil, err
	}
	var submitted, patch map[string]json.RawMessage
	_ = json.Unmarshal(raw, &submitted)
	canon, _ := json.Marshal(validated)
	_ = json.Unmarshal(canon, &patch)
	var fc pluginsdk.FieldErrors
	for field := range patch {
		v, ok := submitted[field]
		if !ok {
			delete(patch, field)
		} else if bytes.Equal(v, []byte("null")) {
			fc = fc.Add(field, "type", field+" must not be null / "+field+" 不能为 null")
		}
	}
	if len(patch) == 0 {
		fc = fc.Add("", "required", "no known setting was submitted / 未提交任何可识别的设置项")
	}
	if err := fc.Err(); err != nil {
		return nil, err
	}
	return patch, nil
}

// ParseAndValidateRemoteSettings validates a hub settings object, filling any
// omitted fields from DefaultRemoteSettings.
func ParseAndValidateRemoteSettings(raw []byte) (RemoteSettings, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !gjson.ParseBytes(trimmed).IsObject() {
		return RemoteSettings{}, pluginsdk.FieldErrors{}.Add("", "invalid_json", "settings must be a JSON object / 设置必须是 JSON 对象").Err()
	}
	out := DefaultRemoteSettings()
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return RemoteSettings{}, pluginsdk.FieldErrors{}.Add("", "invalid_json", "invalid settings payload / 设置格式不正确").Err()
	}
	out = normalizeRemoteFields(out)
	var fc pluginsdk.FieldErrors
	fc = validateRemoteStrings(fc, out)
	fc = validateRemoteNumbers(fc, out)
	if err := fc.Err(); err != nil {
		return RemoteSettings{}, err
	}
	return out, nil
}

func normalizeRemoteFields(in RemoteSettings) RemoteSettings {
	switch strings.ToLower(strings.TrimSpace(in.UpstreamEngine)) {
	case "", "auto":
		in.UpstreamEngine = "auto"
	case "acp":
		in.UpstreamEngine = "acp"
	case "utls", "http", "v1internal":
		in.UpstreamEngine = "utls"
	default:
		in.UpstreamEngine = strings.ToLower(strings.TrimSpace(in.UpstreamEngine))
	}
	switch strings.ToLower(strings.TrimSpace(in.ClientPersona)) {
	case "", "cli":
		in.ClientPersona = "cli"
	case "hub":
		in.ClientPersona = "hub"
	default:
		in.ClientPersona = strings.ToLower(strings.TrimSpace(in.ClientPersona))
	}
	switch strings.ToLower(strings.TrimSpace(in.UTLSProfile)) {
	case "", "golang":
		in.UTLSProfile = "golang"
	case "chrome", "chrome_auto":
		in.UTLSProfile = "chrome"
	case "randomized", "random":
		in.UTLSProfile = "randomized"
	default:
		in.UTLSProfile = strings.ToLower(strings.TrimSpace(in.UTLSProfile))
	}
	in.AgyBin = strings.TrimSpace(in.AgyBin)
	in.UpstreamBaseURL = strings.TrimSpace(in.UpstreamBaseURL)
	in.FallbackProjectID = strings.TrimSpace(in.FallbackProjectID)
	in.ClientVersion = strings.TrimSpace(in.ClientVersion)
	in.EgressCheckURL = strings.TrimSpace(in.EgressCheckURL)
	in.HighRiskProxyHosts = cleanHostList(in.HighRiskProxyHosts)
	return in
}

func validateRemoteStrings(fc pluginsdk.FieldErrors, s RemoteSettings) pluginsdk.FieldErrors {
	for _, item := range []struct{ field, val string }{
		{"upstream_engine", s.UpstreamEngine},
		{"agy_bin", s.AgyBin},
		{"upstream_base_url", s.UpstreamBaseURL},
		{"fallback_project_id", s.FallbackProjectID},
		{"client_persona", s.ClientPersona},
		{"client_version", s.ClientVersion},
		{"utls_profile", s.UTLSProfile},
		{"egress_check_url", s.EgressCheckURL},
	} {
		if !IsValidHeaderValue(item.val) {
			fc = fc.Add(item.field, "pattern", item.field+" must not contain control characters / "+item.field+" 不能包含控制字符")
		}
	}
	switch s.UpstreamEngine {
	case "auto", "acp", "utls":
	default:
		fc = fc.Add("upstream_engine", "enum", "upstream_engine must be auto, acp, or utls / upstream_engine 必须为 auto、acp 或 utls")
	}
	switch s.ClientPersona {
	case "cli", "hub":
	default:
		fc = fc.Add("client_persona", "enum", "client_persona must be cli or hub / client_persona 必须为 cli 或 hub")
	}
	switch s.UTLSProfile {
	case "golang", "chrome", "randomized":
	default:
		fc = fc.Add("utls_profile", "enum", "utls_profile must be golang, chrome, or randomized / utls_profile 必须为 golang、chrome 或 randomized")
	}
	for _, h := range s.HighRiskProxyHosts {
		if !IsValidHeaderValue(h) || strings.ContainsAny(h, " \t") {
			fc = fc.Add("high_risk_proxy_hosts", "pattern", "proxy host entries must not contain spaces or control characters / 高危代理域名不能包含空格或控制字符")
			break
		}
	}
	return fc
}

func validateRemoteNumbers(fc pluginsdk.FieldErrors, s RemoteSettings) pluginsdk.FieldErrors {
	if s.SessionIdleTimeoutSec != 0 && (s.SessionIdleTimeoutSec < MinSessionIdleTimeoutSec || s.SessionIdleTimeoutSec > MaxSessionIdleTimeoutSec) {
		fc = fc.Add("session_idle_timeout_sec", "range", "session_idle_timeout_sec must be 0 or between 60 and 86400 / 会话空闲超时必须为 0 或在 60 到 86400 秒之间")
	}
	if s.MaxActiveSessions < 0 || s.MaxActiveSessions > MaxActiveSessionsLimit {
		fc = fc.Add("max_active_sessions", "range", "max_active_sessions must be between 0 and 10000 / 最大活跃会话数必须在 0 到 10000 之间")
	}
	if s.SessionRecycleTurns != 0 && (s.SessionRecycleTurns < MinSessionRecycleTurns || s.SessionRecycleTurns > MaxSessionRecycleTurns) {
		fc = fc.Add("session_recycle_turns", "range", "session_recycle_turns must be 0 or between 20 and 100000 / 会话轮换轮次必须为 0 或在 20 到 100000 之间")
	}
	if math.IsNaN(s.MinRemainingFraction) || math.IsInf(s.MinRemainingFraction, 0) || s.MinRemainingFraction < 0 || s.MinRemainingFraction > 1 {
		fc = fc.Add("min_remaining_fraction", "range", "min_remaining_fraction must be between 0 and 1 / 最低剩余配额比例必须在 0 到 1 之间")
	}
	if s.GzipRequestMinBytes < 0 || s.GzipRequestMinBytes > MaxGzipRequestMinBytes {
		fc = fc.Add("gzip_request_min_bytes", "range", "gzip_request_min_bytes must be between 0 and 134217728 (128MiB) / 请求压缩阈值必须在 0 到 134217728（128MiB）之间")
	}
	return fc
}

func cleanHostList(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	seen := make(map[string]bool, len(hosts))
	for _, raw := range hosts {
		h := strings.ToLower(strings.TrimSpace(raw))
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}
