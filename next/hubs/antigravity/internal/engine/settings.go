// Package engine coordinates Antigravity OAuth, quota/family-group protection, egress inspection,
// request/response sanitization, failure classification and execution, with the official agy CLI as the only way to
// Google.
package engine

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

const (
	DefaultAgyBin = "/usr/local/bin/agy"

	MaxActiveSessionsLimit   = 10000
	MinSessionIdleTimeoutSec = 60
	MaxSessionIdleTimeoutSec = 86400
	MinSessionRecycleTurns   = 20
	MaxSessionRecycleTurns   = 100000
)

var defaultHighRiskProxyHosts = []string{
	"isp.decodo.com",
	"accel.ipflygates.com",
}

// HubSettings holds the 15 snake_case runtime settings persisted in hub_settings.
type HubSettings struct {
	AgyBin                 string   `json:"agy_bin"`
	SessionIdleTimeoutSec  int      `json:"session_idle_timeout_sec"`
	MaxActiveSessions      int      `json:"max_active_sessions"`
	SessionRecycleTurns    int      `json:"session_recycle_turns"`
	RequireProxy           bool     `json:"require_proxy"`
	BlockDatacenterASN     bool     `json:"block_datacenter_asn"`
	BlockSameSubnet24      bool     `json:"block_same_subnet24"`
	BlockTaintedIP         bool     `json:"block_tainted_ip"`
	BlockSharedEgress      bool     `json:"block_shared_egress"`
	HighRiskProxyHosts     []string `json:"high_risk_proxy_hosts"`
	QuotaGateEnabled       bool     `json:"quota_gate_enabled"`
	MinRemainingFraction   float64  `json:"min_remaining_fraction"`
	BlockBannedFamilyGroup bool     `json:"block_banned_family_group"`
	NormalizeRequests      bool     `json:"normalize_requests"`
	StripBillingHeaders    bool     `json:"strip_billing_headers"`
}

// DefaultSettings returns the contract-locked default HubSettings with the agy binary of this deployment.
func DefaultSettings(cliBin string) HubSettings {
	hosts := make([]string, len(defaultHighRiskProxyHosts))
	copy(hosts, defaultHighRiskProxyHosts)
	return HubSettings{
		AgyBin:                 cmp.Or(strings.TrimSpace(cliBin), DefaultAgyBin),
		SessionIdleTimeoutSec:  900,
		MaxActiveSessions:      0,
		SessionRecycleTurns:    250,
		RequireProxy:           false,
		BlockDatacenterASN:     false,
		BlockSameSubnet24:      false,
		BlockTaintedIP:         false,
		BlockSharedEgress:      false,
		HighRiskProxyHosts:     hosts,
		QuotaGateEnabled:       true,
		MinRemainingFraction:   0,
		BlockBannedFamilyGroup: true,
		NormalizeRequests:      true,
		StripBillingHeaders:    true,
	}
}

// ParseAndValidateSettings decodes rawJSON onto base while ignoring unknown JSON fields (§2.4),
// validates numeric ranges, and returns normalized settings plus canonical JSON bytes.
// agy_bin names a program the Hub runs: it is fixed at the start (base holds it) and cannot be changed here.
func ParseAndValidateSettings(base HubSettings, rawJSON []byte) (HubSettings, []byte, error) {
	trimmed := strings.TrimSpace(string(rawJSON))
	if trimmed == "" || trimmed == "{}" {
		norm, err := normalizeSettings(base)
		if err != nil {
			return HubSettings{}, nil, err
		}
		b, _ := json.Marshal(norm)
		return norm, b, nil
	}
	var objCheck map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &objCheck); err != nil || objCheck == nil {
		return HubSettings{}, nil, fmt.Errorf("settings must be a JSON object / 设置必须是 JSON 对象")
	}
	next := base
	if base.HighRiskProxyHosts != nil {
		cp := make([]string, len(base.HighRiskProxyHosts))
		copy(cp, base.HighRiskProxyHosts)
		next.HighRiskProxyHosts = cp
	}
	// Unknown JSON fields are intentionally ignored per contract §2.4.
	if err := json.Unmarshal([]byte(trimmed), &next); err != nil {
		return HubSettings{}, nil, fmt.Errorf("invalid settings field types / 设置字段类型无效: %w", err)
	}
	if bin := strings.TrimSpace(next.AgyBin); bin != "" && bin != base.AgyBin {
		return HubSettings{}, nil, fmt.Errorf("agy_bin is fixed at startup (ANTIGRAVITY_HUB_CLI_BIN) and cannot be changed / agy_bin 只能由启动环境变量 ANTIGRAVITY_HUB_CLI_BIN 指定，不能在线修改")
	}
	next.AgyBin = base.AgyBin
	norm, err := normalizeSettings(next)
	if err != nil {
		return HubSettings{}, nil, err
	}
	b, err := json.Marshal(norm)
	return norm, b, err
}

func normalizeSettings(s HubSettings) (HubSettings, error) {
	s.AgyBin = cmp.Or(strings.TrimSpace(s.AgyBin), DefaultAgyBin)
	if s.MaxActiveSessions < 0 || s.MaxActiveSessions > MaxActiveSessionsLimit {
		return s, fmt.Errorf("max_active_sessions must be between 0 and %d / max_active_sessions 必须在 0 到 %d 之间", MaxActiveSessionsLimit, MaxActiveSessionsLimit)
	}
	if s.SessionIdleTimeoutSec != 0 && (s.SessionIdleTimeoutSec < MinSessionIdleTimeoutSec || s.SessionIdleTimeoutSec > MaxSessionIdleTimeoutSec) {
		return s, fmt.Errorf("session_idle_timeout_sec must be 0 or between %d and %d / session_idle_timeout_sec 必须为 0 或在 %d 到 %d 之间", MinSessionIdleTimeoutSec, MaxSessionIdleTimeoutSec, MinSessionIdleTimeoutSec, MaxSessionIdleTimeoutSec)
	}
	if s.SessionRecycleTurns != 0 && (s.SessionRecycleTurns < MinSessionRecycleTurns || s.SessionRecycleTurns > MaxSessionRecycleTurns) {
		return s, fmt.Errorf("session_recycle_turns must be 0 or between %d and %d / session_recycle_turns 必须为 0 或在 %d 到 %d 之间", MinSessionRecycleTurns, MaxSessionRecycleTurns, MinSessionRecycleTurns, MaxSessionRecycleTurns)
	}
	if math.IsNaN(s.MinRemainingFraction) || math.IsInf(s.MinRemainingFraction, 0) || s.MinRemainingFraction < 0 || s.MinRemainingFraction > 1 {
		return s, fmt.Errorf("min_remaining_fraction must be between 0 and 1 / 最小剩余配额比例必须在 0 到 1 之间")
	}
	s.HighRiskProxyHosts = cleanHostList(s.HighRiskProxyHosts)
	return s, nil
}

func cleanHostList(raw []string) []string {
	if raw == nil {
		cp := make([]string, len(defaultHighRiskProxyHosts))
		copy(cp, defaultHighRiskProxyHosts)
		return cp
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		h := strings.ToLower(strings.TrimSpace(item))
		h = strings.TrimSuffix(h, ".")
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}
