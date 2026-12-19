package telemetry

import (
	"cmp"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
)

const (
	StatsigClientSDKKey = "client-5wHYJ17qXREVrMoR3Z6fzqxN3AAm9yPbc3XGmp0eKHc"
	StatsigTargetApp    = "PUBLIC-EVERYTHING-LEAKS-codex-cli"
	StatsigBrandName    = "codex"
	StatsigWindowTUI    = "tui"
	StatsigSDKType      = "statsig-server-core-rust"
	StatsigSDKVersion   = "0.1.1"
)

// StatsigBootstrapRequest matches StatsigBootstrapContext in
// codex-rs/backend-client/src/client/statsig.rs:17-27 (8 exact fields).
type StatsigBootstrapRequest struct {
	TargetApp     string  `json:"target_app"`
	StableID      string  `json:"stable_id"`
	AppVersion    string  `json:"app_version"`
	Locale        *string `json:"locale"`
	SystemName    string  `json:"system_name"`
	SystemVersion string  `json:"system_version"`
	WindowType    string  `json:"window_type"`
	BrandName     string  `json:"brand_name"`
}

func statsigWindowType(p Persona) string {
	rpc := cmp.Or(p.RPCTransport, resolveRPCTransport(p.Originator, p.ClientName))
	if strings.EqualFold(rpc, "stdio") {
		return "app-server"
	}
	if strings.EqualFold(p.Originator, "codex_cli_rs") {
		return "cli"
	}
	return StatsigWindowTUI
}

// BuildStatsigBootstrapBody builds the 8-field JSON body for POST /backend-api/wham/statsig/bootstrap.
func BuildStatsigBootstrapBody(p Persona, stableID string) ([]byte, error) {
	locale := "en-US"
	return json.Marshal(StatsigBootstrapRequest{
		TargetApp:     StatsigTargetApp,
		StableID:      stableID,
		AppVersion:    cmp.Or(p.AppVersion, DefaultOfficialVersion),
		Locale:        &locale,
		SystemName:    cmp.Or(p.RuntimeOS, "linux"),
		SystemVersion: cmp.Or(p.OSVersion, "Unknown"),
		WindowType:    statsigWindowType(p),
		BrandName:     StatsigBrandName,
	})
}

// StatsigBootstrapResult holds parsed metadata from {"statsigPayload": "<json>"}.
type StatsigBootstrapResult struct {
	UserJSON    json.RawMessage
	GateCount   int64
	ConfigCount int64
	Exposures   []StatsigExposureEvent
}

// StatsigExposureEvent is one Statsig gate exposure event flushed to POST /v1/rgstr.
type StatsigExposureEvent struct {
	EventName          string            `json:"eventName"`
	User               json.RawMessage   `json:"user,omitempty"`
	Time               int64             `json:"time"`
	Metadata           map[string]string `json:"metadata"`
	SecondaryExposures []any             `json:"secondaryExposures"`
}

type statsigRgstrPayload struct {
	Events          []StatsigExposureEvent `json:"events"`
	StatsigMetadata map[string]string      `json:"statsigMetadata"`
}

// ParseStatsigBootstrapResponse parses {"statsigPayload": "<json>"} returned by
// /backend-api/wham/statsig/bootstrap, extracting sanitized user targeting info
// and evaluated gate/config counts.
func ParseStatsigBootstrapResponse(body []byte, nowMs int64) (StatsigBootstrapResult, bool) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return StatsigBootstrapResult{}, false
	}
	root := gjson.ParseBytes(body)
	payloadStr := root.Get("statsigPayload").Str
	if payloadStr == "" {
		payloadStr = root.Get("statsig_payload").Str
	}
	var inner gjson.Result
	if payloadStr != "" && gjson.Valid(payloadStr) {
		inner = gjson.Parse(payloadStr)
	} else if root.Get("feature_gates").Exists() || root.Get("dynamic_configs").Exists() {
		inner = root
	} else {
		return StatsigBootstrapResult{}, false
	}

	var out StatsigBootstrapResult
	if u := inner.Get("user"); u.IsObject() {
		out.UserJSON = json.RawMessage(u.Raw)
	}

	if gates := inner.Get("feature_gates"); gates.IsObject() {
		gates.ForEach(func(_, _ gjson.Result) bool {
			out.GateCount++
			return true
		})
	}
	if cfgs := inner.Get("dynamic_configs"); cfgs.IsObject() {
		cfgs.ForEach(func(_, _ gjson.Result) bool {
			out.ConfigCount++
			return true
		})
	}
	return out, true
}

// BuildStatsigRgstrBody serializes accumulated gate exposure events for POST /v1/rgstr.
func BuildStatsigRgstrBody(events []StatsigExposureEvent, fallbackUser json.RawMessage) ([]byte, error) {
	if len(events) == 0 {
		return nil, nil
	}
	normalized := make([]StatsigExposureEvent, len(events))
	for i, ev := range events {
		cp := ev
		if len(cp.User) == 0 && len(fallbackUser) > 0 {
			cp.User = fallbackUser
		}
		if cp.SecondaryExposures == nil {
			cp.SecondaryExposures = []any{}
		}
		normalized[i] = cp
	}
	return json.Marshal(statsigRgstrPayload{
		Events: normalized,
		StatsigMetadata: map[string]string{
			"sdkType":    StatsigSDKType,
			"sdkVersion": StatsigSDKVersion,
		},
	})
}

// FormatStatsigRgstrURL ensures the Statsig /v1/rgstr URL carries ?k=<StatsigClientSDKKey>.
func FormatStatsigRgstrURL(rawEndpoint string) string {
	base := strings.TrimSpace(rawEndpoint)
	if base == "" {
		base = "https://ab.chatgpt.com/v1/rgstr"
	}
	u, err := url.Parse(base)
	if err != nil {
		return "https://ab.chatgpt.com/v1/rgstr?k=" + StatsigClientSDKKey
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1/rgstr"
	}
	q := u.Query()
	if q.Get("k") == "" {
		q.Set("k", StatsigClientSDKKey)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// FormatStatsigOTLPURL normalizes the Statsig OTLP metrics endpoint URL.
func FormatStatsigOTLPURL(rawEndpoint string) string {
	base := strings.TrimSpace(rawEndpoint)
	if base == "" {
		return "https://ab.chatgpt.com/otlp/v1/metrics"
	}
	u, err := url.Parse(base)
	if err != nil {
		return "https://ab.chatgpt.com/otlp/v1/metrics"
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/otlp/v1/metrics"
	}
	return u.String()
}

// ParseAccountsCheckPlanType extracts plan_type from GET /backend-api/wham/accounts/check,
// supporting both list-shaped and map-shaped responses in codex-rs/backend-client/src/types.rs.
func ParseAccountsCheckPlanType(body []byte, chatgptAccountID string) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	root := gjson.ParseBytes(body)
	targetID := strings.TrimSpace(chatgptAccountID)
	defaultID := strings.TrimSpace(root.Get("default_account_id").Str)

	accounts := root.Get("accounts")
	if accounts.IsArray() {
		var defPlan, firstPlan string
		for _, entry := range accounts.Array() {
			id := cmp.Or(strings.TrimSpace(entry.Get("id").Str), strings.TrimSpace(entry.Get("account_id").Str))
			pt := strings.ToLower(strings.TrimSpace(entry.Get("plan_type").Str))
			if pt == "" {
				continue
			}
			if targetID != "" && strings.EqualFold(id, targetID) {
				return pt
			}
			if defaultID != "" && strings.EqualFold(id, defaultID) && defPlan == "" {
				defPlan = pt
			}
			if firstPlan == "" {
				firstPlan = pt
			}
		}
		return cmp.Or(defPlan, firstPlan)
	}

	if accounts.IsObject() {
		if targetID != "" {
			if pt := extractMapAccountPlan(accounts.Get(targetID)); pt != "" {
				return pt
			}
		}
		if defaultID != "" {
			if pt := extractMapAccountPlan(accounts.Get(defaultID)); pt != "" {
				return pt
			}
		}
		if pt := extractMapAccountPlan(accounts.Get("default")); pt != "" {
			return pt
		}
		for _, ord := range root.Get("account_ordering").Array() {
			if pt := extractMapAccountPlan(accounts.Get(ord.Str)); pt != "" {
				return pt
			}
		}
		var fallback string
		accounts.ForEach(func(_, v gjson.Result) bool {
			if pt := extractMapAccountPlan(v); pt != "" {
				fallback = pt
				return false
			}
			return true
		})
		return fallback
	}
	return strings.ToLower(strings.TrimSpace(root.Get("plan_type").Str))
}

func extractMapAccountPlan(entry gjson.Result) string {
	if !entry.Exists() {
		return ""
	}
	if pt := strings.TrimSpace(entry.Get("account.plan_type").Str); pt != "" {
		return strings.ToLower(pt)
	}
	if pt := strings.TrimSpace(entry.Get("plan_type").Str); pt != "" {
		return strings.ToLower(pt)
	}
	return ""
}
