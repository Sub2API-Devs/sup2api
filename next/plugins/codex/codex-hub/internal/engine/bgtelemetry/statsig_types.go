package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	StatsigTargetAppName = "PUBLIC-EVERYTHING-LEAKS-codex-cli"
	StatsigBrandName     = "codex"
	StatsigSDKType       = "rust-client"
	StatsigSDKVersion    = "0.1.1"
)

// StatsigState persists per-account Statsig evaluation state at tel:statsig:<acct_id> (TTL 24h, zero secrets).
type StatsigState struct {
	ProcessSessionID string          `json:"process_session_id"`
	BootedAtMs       int64           `json:"booted_at_ms,omitempty"`
	ProxyFP          string          `json:"proxy_fp,omitempty"`
	PersonaHash      string          `json:"persona_hash,omitempty"`
	Bootstrapped     bool            `json:"bootstrapped"`
	LastBootstrapMs  int64           `json:"last_bootstrap_ms,omitempty"`
	LastRefreshMs    int64           `json:"last_refresh_ms,omitempty"`
	NextDueMs        int64           `json:"next_due_ms,omitempty"`
	ServerTime       int64           `json:"server_time,omitempty"`
	FullChecksum     *string         `json:"full_checksum,omitempty"`
	DerivedFields    json.RawMessage `json:"derived_fields,omitempty"`
	SanitizedUser    json.RawMessage `json:"sanitized_user,omitempty"`
	GatesCount       int             `json:"gates_count"`
	ConfigsCount     int             `json:"configs_count"`
}

// StatsigBootstrapContext matches StatsigBootstrapContext in codex-rs/backend-client/src/client/statsig.rs:17-27.
type StatsigBootstrapContext struct {
	TargetApp     string  `json:"target_app"`
	StableID      string  `json:"stable_id"`
	AppVersion    string  `json:"app_version"`
	Locale        *string `json:"locale"`
	SystemName    string  `json:"system_name"`
	SystemVersion string  `json:"system_version"`
	WindowType    string  `json:"window_type"`
	BrandName     string  `json:"brand_name"`
}

type statsigSDKMetadata struct {
	SDKType    string `json:"sdkType"`
	SDKVersion string `json:"sdkVersion"`
	SessionID  string `json:"sessionID"`
	StableID   string `json:"stableID,omitempty"`
}

type statsigInitializeRequest struct {
	User                      json.RawMessage    `json:"user"`
	Hash                      string             `json:"hash"`
	SinceTime                 int64              `json:"sinceTime"`
	PartialUserMatchSinceTime *int64             `json:"partialUserMatchSinceTime"`
	PreviousDerivedFields     json.RawMessage    `json:"previousDerivedFields"`
	FullChecksum              *string            `json:"full_checksum"`
	StatsigMetadata           statsigSDKMetadata `json:"statsigMetadata"`
}

// FormatStatsigAPIBase normalizes Endpoints.StatsigAPI, defaulting to chatgptBase when ChatGPT is mocked in tests.
func FormatStatsigAPIBase(rawStatsigAPI, chatgptBase string) string {
	s := strings.TrimRight(strings.TrimSpace(rawStatsigAPI), "/")
	if s != "" {
		s = strings.TrimSuffix(s, "/v1/initialize")
		s = strings.TrimSuffix(s, "/v1")
		return strings.TrimRight(s, "/")
	}
	if chatgptBase != "" && !strings.EqualFold(chatgptBase, DefaultChatGPTBase) {
		return chatgptBase
	}
	return DefaultStatsigAPIBase
}

func buildStatsigBootstrapContext(accountID int64, auth accountAuthSnapshot, officialVer string) StatsigBootstrapContext {
	p := auth.Persona
	var localePtr *string
	if loc := strings.TrimSpace(p.StatsigLocale()); loc != "" {
		localePtr = &loc
	}
	return StatsigBootstrapContext{
		TargetApp:     StatsigTargetAppName,
		StableID:      cmp.Or(strings.TrimSpace(auth.InstallationID), codexprim.AccountInstallationID(accountID)),
		AppVersion:    codexprim.WholeClientVersion(cmp.Or(strings.TrimSpace(p.AppVersion), officialVer, codexprim.DefaultOfficialVersion)),
		Locale:        localePtr,
		SystemName:    cmp.Or(strings.TrimSpace(p.RuntimeOS), "macos"),
		SystemVersion: cmp.Or(strings.TrimSpace(p.OSVersion), "15.7.1"),
		WindowType:    p.StatsigWindowType(),
		BrandName:     StatsigBrandName,
	}
}

func fallbackStatsigUserJSON(bctx StatsigBootstrapContext) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"userID":     "ua-" + bctx.StableID,
		"appVersion": bctx.AppVersion,
		"locale":     bctx.Locale,
		"customIDs": map[string]string{
			"stableID":                 bctx.StableID,
			"source_surface_stable_id": bctx.StableID,
		},
		"custom": map[string]string{
			"brand_name":        bctx.BrandName,
			"codex_window_type": bctx.WindowType,
			"systemName":        bctx.SystemName,
			"systemVersion":     bctx.SystemVersion,
		},
	})
	return raw
}

func coalesceRawJSON(a, b json.RawMessage) json.RawMessage {
	if len(a) > 0 {
		return a
	}
	return b
}

func sanitizeStatsigUserRaw(rawUser []byte, fallback json.RawMessage) json.RawMessage {
	if len(rawUser) == 0 || !json.Valid(rawUser) {
		return fallback
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(rawUser, &m) != nil || m == nil {
		return fallback
	}
	delete(m, "analyticsOnlyMetadata")
	delete(m, "ip")
	delete(m, "country")
	delete(m, "userAgent")
	stripCustomStatsigLocation(m)
	clean, err := json.Marshal(m)
	if err != nil {
		return fallback
	}
	return clean
}

func stripCustomStatsigLocation(m map[string]json.RawMessage) {
	rawCustom, ok := m["custom"]
	if !ok || len(rawCustom) == 0 {
		return
	}
	var custom map[string]json.RawMessage
	if json.Unmarshal(rawCustom, &custom) != nil || custom == nil {
		return
	}
	_, hasIP := custom["ip"]
	_, hasCountry := custom["country"]
	if !hasIP && !hasCountry {
		return
	}
	delete(custom, "ip")
	delete(custom, "country")
	if b, err := json.Marshal(custom); err == nil {
		m["custom"] = b
	}
}

func countJSONEntries(r gjson.Result) int {
	if r.IsObject() {
		return len(r.Map())
	}
	if r.IsArray() {
		return len(r.Array())
	}
	return 0
}

func applyParsedStatsigEvaluations(st *StatsigState, innerRaw []byte, fallbackUser json.RawMessage, isRefresh bool) bool {
	trimmed := strings.TrimSpace(string(innerRaw))
	if len(trimmed) < 2 || trimmed[0] != '{' || !json.Valid([]byte(trimmed)) {
		return false
	}
	doc := gjson.Parse(trimmed)
	if isRefresh && doc.Get("has_updates").Exists() && !doc.Get("has_updates").Bool() {
		if t := doc.Get("time"); t.Type == gjson.Number && t.Int() > 0 {
			st.ServerTime = t.Int()
		}
		return true
	}
	st.GatesCount = countJSONEntries(doc.Get("feature_gates"))
	st.ConfigsCount = countJSONEntries(doc.Get("dynamic_configs"))
	if t := doc.Get("time"); t.Type == gjson.Number && t.Int() > 0 {
		st.ServerTime = t.Int()
	}
	if fc := doc.Get("full_checksum"); fc.Exists() {
		if fc.Type == gjson.String {
			v := fc.Str
			st.FullChecksum = &v
		} else if fc.Type == gjson.Null {
			st.FullChecksum = nil
		}
	}
	if df := doc.Get("derived_fields"); df.IsObject() {
		st.DerivedFields = json.RawMessage(df.Raw)
	} else if len(st.DerivedFields) == 0 {
		st.DerivedFields = json.RawMessage("{}")
	}
	if u := doc.Get("user"); u.IsObject() {
		st.SanitizedUser = sanitizeStatsigUserRaw([]byte(u.Raw), coalesceRawJSON(st.SanitizedUser, fallbackUser))
	} else if len(st.SanitizedUser) == 0 {
		st.SanitizedUser = fallbackUser
	}
	return true
}

func classifyStatsigHTTPError(resp *pluginv1.ExecutionHTTPResponse, err error) (category string, status int, canceled bool) {
	if errors.Is(err, context.Canceled) {
		return "", 0, true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", 0, false
	}
	if err != nil || resp == nil || resp.GetStatus() == 0 {
		return "network", 0, false
	}
	status = int(resp.GetStatus())
	for k, hv := range resp.GetHeaders() {
		if strings.EqualFold(k, "content-encoding") && strings.TrimSpace(hv) != "" && !strings.EqualFold(strings.TrimSpace(hv), "identity") {
			return "network", 0, false
		}
	}
	if status < 200 || status >= 300 {
		return "http", status, false
	}
	return "", status, false
}
