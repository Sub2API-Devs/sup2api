package telemetry

import (
	"cmp"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

const (
	StatsigOTLPAPIKeyHeader = "statsig-api-key"
	StatsigOTLPAPIKey       = "client-MkRuleRQBd6qakfnDYqJVR9JuXcY57Ljly3vi5JVUIO"

	OtelServiceName      = "codex_cli_rs"
	OtelMeterScopeName   = "codex"
	OtelEnvironment      = "dev"
	OtelExporterUA       = "OTel-OTLP-Exporter-Rust/0.31.0"
	OtelSDKName          = "opentelemetry"
	OtelSDKLanguage      = "rust"
	OtelSDKVersion       = "0.31.0"
	OtelTemporalityDelta = 1 // AGGREGATION_TEMPORALITY_DELTA
	ProductSKU           = "unknown"

	expHistMaxSize  = 160
	expHistMaxScale = 20
	expHistMinScale = -10
)

// statsigDisabledMetrics is the exact 11-metric blocklist from
// codex-rs/otel/src/metrics/config.rs:STATSIG_DISABLED_METRICS (rust-v0.179.0).
var statsigDisabledMetrics = map[string]bool{
	"codex.api_request":                                   true,
	"codex.api_request.duration_ms":                       true,
	"codex.conversation.turn.count":                       true,
	"exec_server_client_requests_total":                   true,
	"codex.responses_api_engine_iapi_ttft.duration_ms":    true,
	"codex.responses_api_engine_service_tbt.duration_ms":  true,
	"codex.responses_api_engine_service_ttft.duration_ms": true,
	"codex.tool.call":                                     true,
	"codex.tool.call.duration_ms":                         true,
	"codex.turn.cost_microusd":                            true,
	"codex.turn.token_usage":                              true,
}

// IsStatsigDisabledMetric reports whether metric name is excluded from the
// built-in Statsig OTLP route.
func IsStatsigDisabledMetric(name string) bool {
	return statsigDisabledMetrics[strings.TrimSpace(name)]
}

var knownOriginatorTagValues = map[string]bool{
	"codex_desktop":        true,
	"codex-app-server":     true,
	"codex_mcp_server":     true,
	"codex_cli_rs":         true,
	"codex-tui":            true,
	"codex_vscode":         true,
	"none":                 true,
	"codex_exec":           true,
	"codex-cli":            true,
	"codex_sdk_ts":         true,
	"codex-app-server-sdk": true,
}

// BoundedOriginatorTagValue mirrors codex-rs/otel/src/auth_storage/originator.rs:15-21
// and codex-rs/otel/src/metrics/tags.rs:bounded_originator_tag_value.
func BoundedOriginatorTagValue(originator string) string {
	s := SanitizeMetricTagValue(strings.TrimSpace(originator))
	if strings.EqualFold(s, "codex_desktop") {
		return "codex_desktop"
	}
	if knownOriginatorTagValues[s] {
		return s
	}
	return "other"
}

// millisecondDurationBoundaries matches MILLISECOND_DURATION_BOUNDARIES in
// codex-rs/otel/src/metrics/client.rs:72-77.
var millisecondDurationBoundaries = []float64{
	0.0, 5.0, 10.0, 25.0, 50.0, 75.0, 100.0, 250.0, 500.0, 750.0, 1000.0,
	1250.0, 1500.0, 1750.0, 2000.0, 2250.0, 2500.0, 3000.0, 3500.0, 4000.0,
	4500.0, 5000.0, 6000.0, 7000.0, 7500.0, 8000.0, 9000.0, 10000.0, 12000.0,
	15000.0, 20000.0, 30000.0, 60000.0, 120000.0,
}

// turnCriticalPathDurationBoundaries matches TURN_CRITICAL_PATH_DURATION_BOUNDARIES in
// codex-rs/otel/src/metrics/client.rs:79-91 (41 explicit bucket bounds up to 2h).
var turnCriticalPathDurationBoundaries = []float64{
	0.0, 5.0, 10.0, 25.0, 50.0, 75.0, 100.0, 250.0, 500.0, 750.0, 1000.0,
	1250.0, 1500.0, 1750.0, 2000.0, 2250.0, 2500.0, 3000.0, 3500.0, 4000.0,
	4500.0, 5000.0, 6000.0, 7000.0, 7500.0, 8000.0, 9000.0, 10000.0, 12000.0,
	15000.0, 20000.0, 30000.0, 60000.0, 120000.0,
	180000.0, 300000.0, 600000.0, 900000.0, 1800000.0, 3600000.0, 7200000.0,
}

var defaultHistogramBoundaries = []float64{
	0.0, 5.0, 10.0, 25.0, 50.0, 75.0, 100.0, 250.0, 500.0, 750.0, 1000.0,
	2500.0, 5000.0, 7500.0, 10000.0,
}

// V2HistogramName ports codex-rs/otel/src/metrics/client/histograms.rs:v2_histogram_name.
func V2HistogramName(name string) string {
	if idx := strings.LastIndexByte(name, '.'); idx >= 0 {
		return name[:idx] + ".v2." + name[idx+1:]
	}
	if prefix, ok := strings.CutSuffix(name, "_duration_seconds"); ok {
		return prefix + "_v2_duration_seconds"
	}
	return "v2." + name
}

// CounterSample represents one aggregated counter series inside a minute shard.
type CounterSample struct {
	Name        string            `json:"name"`
	Description string            `json:"desc,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Value       int64             `json:"val"`
}

// GaugeSample represents one latest-value gauge series inside a minute shard.
type GaugeSample struct {
	Name        string            `json:"name"`
	Description string            `json:"desc,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Value       int64             `json:"val"`
}

// HistogramSample represents one aggregated histogram series inside a minute shard.
type HistogramSample struct {
	Name        string            `json:"name"`
	Unit        string            `json:"unit,omitempty"`
	Description string            `json:"desc,omitempty"`
	IsDuration  bool              `json:"dur,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Values      []float64         `json:"vals"`
}

// OtelMinuteShard is persisted at otel:shard:<acct_id>:<min_epoch>:<node_id> (TTL 15m, < 16 KiB).
type OtelMinuteShard struct {
	MinEpoch   int64                       `json:"min_epoch"`
	NodeID     string                      `json:"node_id"`
	StartNano  int64                       `json:"start_ns"`
	EndNano    int64                       `json:"end_ns"`
	Counters   map[string]*CounterSample   `json:"counters,omitempty"`
	Gauges     map[string]*GaugeSample     `json:"gauges,omitempty"`
	Histograms map[string]*HistogramSample `json:"histograms,omitempty"`
	Exposures  []StatsigExposureEvent      `json:"exposures,omitempty"`
}

func newOtelMinuteShard(minEpoch int64, nodeID string, nowNano int64) *OtelMinuteShard {
	return &OtelMinuteShard{
		MinEpoch:   minEpoch,
		NodeID:     nodeID,
		StartNano:  minEpoch * 60 * 1_000_000_000,
		EndNano:    nowNano,
		Counters:   make(map[string]*CounterSample),
		Gauges:     make(map[string]*GaugeSample),
		Histograms: make(map[string]*HistogramSample),
	}
}

func (s *OtelMinuteShard) IsEmpty() bool {
	return s == nil || (len(s.Counters) == 0 && len(s.Gauges) == 0 && len(s.Histograms) == 0 && len(s.Exposures) == 0)
}

func (s *OtelMinuteShard) HasMetrics() bool {
	return s != nil && (len(s.Counters) > 0 || len(s.Gauges) > 0 || len(s.Histograms) > 0)
}

func seriesKey(name string, tags map[string]string) string {
	if len(tags) == 0 {
		return name
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var sb strings.Builder
	sb.WriteString(name)
	for _, k := range keys {
		sb.WriteByte('|')
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(tags[k])
	}
	return sb.String()
}

func sanitizeTagsMap(tags map[string]string) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		tk := strings.TrimSpace(k)
		if tk == "" || strings.TrimSpace(v) == "" {
			continue
		}
		out[tk] = SanitizeMetricTagValue(v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// AddCounter increments a non-disabled counter in the shard.
func (s *OtelMinuteShard) AddCounter(name string, inc int64, tags map[string]string, nowNano int64) {
	if inc <= 0 || IsStatsigDisabledMetric(name) {
		return
	}
	cleanTags := sanitizeTagsMap(tags)
	k := seriesKey(name, cleanTags)
	if s.Counters == nil {
		s.Counters = make(map[string]*CounterSample)
	}
	if cur, ok := s.Counters[k]; ok {
		cur.Value += inc
	} else {
		s.Counters[k] = &CounterSample{Name: name, Tags: cleanTags, Value: inc}
	}
	if nowNano > s.EndNano {
		s.EndNano = nowNano
	}
}

// SetGauge records a non-disabled gauge value in the shard.
func (s *OtelMinuteShard) SetGauge(name string, val int64, tags map[string]string, nowNano int64) {
	if IsStatsigDisabledMetric(name) {
		return
	}
	cleanTags := sanitizeTagsMap(tags)
	k := seriesKey(name, cleanTags)
	if s.Gauges == nil {
		s.Gauges = make(map[string]*GaugeSample)
	}
	s.Gauges[k] = &GaugeSample{Name: name, Tags: cleanTags, Value: val}
	if nowNano > s.EndNano {
		s.EndNano = nowNano
	}
}

// AddDurationMs records a millisecond duration histogram sample (unless disabled).
func (s *OtelMinuteShard) AddDurationMs(name string, ms float64, tags map[string]string, nowNano int64) {
	if ms < 0 || math.IsNaN(ms) || math.IsInf(ms, 0) || IsStatsigDisabledMetric(name) {
		return
	}
	s.addHist(name, "ms", "Duration in milliseconds.", true, ms, tags, nowNano)
}

// AddHistogram records a generic histogram sample (unless disabled).
func (s *OtelMinuteShard) AddHistogram(name string, val float64, tags map[string]string, nowNano int64) {
	if math.IsNaN(val) || math.IsInf(val, 0) || IsStatsigDisabledMetric(name) {
		return
	}
	s.addHist(name, "", "", false, val, tags, nowNano)
}

func (s *OtelMinuteShard) addHist(name, unit, desc string, isDur bool, val float64, tags map[string]string, nowNano int64) {
	cleanTags := sanitizeTagsMap(tags)
	k := seriesKey(name, cleanTags)
	if s.Histograms == nil {
		s.Histograms = make(map[string]*HistogramSample)
	}
	cur, ok := s.Histograms[k]
	if !ok {
		cur = &HistogramSample{
			Name:        name,
			Unit:        unit,
			Description: desc,
			IsDuration:  isDur,
			Tags:        cleanTags,
		}
		s.Histograms[k] = cur
	}
	// Cap raw sample slice length per minute series so shard JSON never exceeds 16 KiB.
	if len(cur.Values) < 256 {
		cur.Values = append(cur.Values, val)
	}
	if nowNano > s.EndNano {
		s.EndNano = nowNano
	}
}

// AddExposure appends a Statsig gate exposure to the shard (bounded to <= 32 per minute shard).
func (s *OtelMinuteShard) AddExposure(ev StatsigExposureEvent) {
	if len(s.Exposures) < 32 {
		s.Exposures = append(s.Exposures, ev)
	}
}

// Merge combines src into s.
func (s *OtelMinuteShard) Merge(src *OtelMinuteShard) {
	if src == nil {
		return
	}
	if s.StartNano == 0 || (src.StartNano > 0 && src.StartNano < s.StartNano) {
		s.StartNano = src.StartNano
	}
	if src.EndNano > s.EndNano {
		s.EndNano = src.EndNano
	}
	for k, c := range src.Counters {
		if IsStatsigDisabledMetric(c.Name) {
			continue
		}
		if s.Counters == nil {
			s.Counters = make(map[string]*CounterSample)
		}
		if dst, ok := s.Counters[k]; ok {
			dst.Value += c.Value
		} else {
			cp := *c
			cp.Tags = maps.Clone(c.Tags)
			s.Counters[k] = &cp
		}
	}
	for k, g := range src.Gauges {
		if IsStatsigDisabledMetric(g.Name) {
			continue
		}
		if s.Gauges == nil {
			s.Gauges = make(map[string]*GaugeSample)
		}
		cp := *g
		cp.Tags = maps.Clone(g.Tags)
		s.Gauges[k] = &cp
	}
	for k, h := range src.Histograms {
		if IsStatsigDisabledMetric(h.Name) {
			continue
		}
		if s.Histograms == nil {
			s.Histograms = make(map[string]*HistogramSample)
		}
		if dst, ok := s.Histograms[k]; ok {
			dst.Values = append(dst.Values, h.Values...)
		} else {
			cp := *h
			cp.Tags = maps.Clone(h.Tags)
			cp.Values = append([]float64(nil), h.Values...)
			s.Histograms[k] = &cp
		}
	}
	if len(src.Exposures) > 0 {
		s.Exposures = append(s.Exposures, src.Exposures...)
	}
}

// SubagentMetricTags builds the minimal tag map used by `SessionTelemetry::subagent_counter`
// in `codex-rs/otel/src/subagent.rs:138-158` (business tags + `product_sku` + `originator` ONLY,
// intentionally omitting `model`, `auth_mode`, `session_source`, and `app.version`).
func SubagentMetricTags(p Persona, extra map[string]string) map[string]string {
	tags := make(map[string]string, len(extra)+2)
	for k, v := range extra {
		if v != "" {
			tags[k] = SanitizeMetricTagValue(v)
		}
	}
	tags["product_sku"] = ProductSKU
	tags["originator"] = BoundedOriginatorTagValue(cmp.Or(p.Originator, DefaultOriginator))
	return tags
}

// RecordMultiAgentSpawned records `codex.multi_agent.spawned` (`otel/src/subagent.rs:42-57`).
func (s *OtelMinuteShard) RecordMultiAgentSpawned(p Persona, nowNano int64) {
	s.AddCounter("codex.multi_agent.spawned", 1, SubagentMetricTags(p, nil), nowNano)
}

// RecordMultiAgentTurnLifecycle records `codex.multi_agent.turn.lifecycle` (`otel/src/subagent.rs:60-97`).
func (s *OtelMinuteShard) RecordMultiAgentTurnLifecycle(p Persona, turnKind, status, errorKind, abortReason string, nowNano int64) {
	extra := map[string]string{
		"turn_kind": cmp.Or(turnKind, "initial"),
		"status":    status,
	}
	if errorKind != "" {
		extra["error_kind"] = errorKind
	}
	if abortReason != "" {
		extra["abort_reason"] = abortReason
	}
	s.AddCounter("codex.multi_agent.turn.lifecycle", 1, SubagentMetricTags(p, extra), nowNano)
}

// SessionMetricTags builds the 5 canonical session tags from codex-rs/otel/src/metrics/tags.rs.
func SessionMetricTags(p Persona, model string) map[string]string {
	tags := map[string]string{
		"auth_mode":      "chatgpt",
		"session_source": "cli",
		"originator":     BoundedOriginatorTagValue(cmp.Or(p.Originator, DefaultOriginator)),
		"app.version":    cmp.Or(p.AppVersion, DefaultOfficialVersion),
	}
	if m := strings.TrimSpace(model); m != "" {
		tags["model"] = SanitizeMetricTagValue(m)
	}
	return tags
}

// RecordTurnMetrics records all non-disabled OTel metrics for one completed turn.
func (s *OtelMinuteShard) RecordTurnMetrics(p Persona, model string, isPrewarm bool, obs BridgeWireObservation, nowNano int64) {
	s.RecordTurnMetricsWithE2E(p, model, isPrewarm, obs, nil, nowNano)
}

// RecordTurnMetricsWithE2E records per-step sampling metrics and, when the User Turn completes
// (`!obs.HasPendingToolCalls || obs.IsUpstreamFailure()`), records `codex.turn.e2e_duration_ms`
// once using `e2eOverrideMs` (if non-nil) or `obs.DurationMs`.
func (s *OtelMinuteShard) RecordTurnMetricsWithE2E(p Persona, model string, isPrewarm bool, obs BridgeWireObservation, e2eOverrideMs *int64, nowNano int64) {
	baseTags := SessionMetricTags(p, model)
	withTag := func(k, v string) map[string]string {
		m := maps.Clone(baseTags)
		m[k] = v
		return m
	}

	evKind := "response.completed"
	if obs.IsUpstreamFailure() {
		evKind = "response.failed"
	}

	if strings.EqualFold(obs.Transport, "ws") {
		if obs.ConnectMs != nil && *obs.ConnectMs >= 0 {
			s.AddCounter("codex.websocket.connect", 1, baseTags, nowNano)
			s.AddDurationMs("codex.websocket.connect.duration_ms", float64(*obs.ConnectMs), baseTags, nowNano)
		}
		s.AddCounter("codex.websocket.request", 1, baseTags, nowNano)
		if obs.DurationMs != nil && *obs.DurationMs >= 0 {
			s.AddDurationMs("codex.websocket.request.duration_ms", float64(*obs.DurationMs), baseTags, nowNano)
		}
		s.AddCounter("codex.websocket.event", 1, withTag("kind", evKind), nowNano)
	} else {
		s.AddCounter("codex.sse_event", 1, withTag("kind", evKind), nowNano)
	}

	if !isPrewarm && !strings.EqualFold(obs.RequestKind, "prewarm") {
		if obs.TTFTMs != nil && *obs.TTFTMs >= 0 {
			s.AddDurationMs("codex.turn.ttft.duration_ms", float64(*obs.TTFTMs), baseTags, nowNano)
		}
		e2ePtr := obs.DurationMs
		if e2eOverrideMs != nil {
			e2ePtr = e2eOverrideMs
		}
		if (!obs.HasPendingToolCalls || obs.IsUpstreamFailure()) && e2ePtr != nil && *e2ePtr >= 0 {
			s.AddDurationMs("codex.turn.e2e_duration_ms", float64(*e2ePtr), baseTags, nowNano)
		}
		s.AddCounter("codex.responses.reasoning_replay", 1, withTag("report", "unavailable"), nowNano)
		if obs.Tools != nil && obs.Tools.Total > 0 {
			s.AddCounter("codex.turn.tool.call", int64(obs.Tools.Total), baseTags, nowNano)
		}
	}

	if wt := obs.WSTiming; wt != nil {
		if wt.OverheadMs != nil {
			s.AddDurationMs("codex.responses_api_overhead.duration_ms", *wt.OverheadMs, baseTags, nowNano)
		}
		if wt.InferenceMs != nil {
			s.AddDurationMs("codex.responses_api_inference_time.duration_ms", *wt.InferenceMs, baseTags, nowNano)
		}
		// The 3 disabled engine metrics below are passed through AddDurationMs and automatically
		// dropped by IsStatsigDisabledMetric, matching codex-rs session_telemetry.rs + config.rs.
		if wt.EngineIAPITTFTMs != nil {
			s.AddDurationMs("codex.responses_api_engine_iapi_ttft.duration_ms", *wt.EngineIAPITTFTMs, baseTags, nowNano)
		}
		if wt.EngineServiceTTFTMs != nil {
			s.AddDurationMs("codex.responses_api_engine_service_ttft.duration_ms", *wt.EngineServiceTTFTMs, baseTags, nowNano)
		}
		if wt.EngineIAPITBTMs != nil {
			s.AddDurationMs("codex.responses_api_engine_iapi_tbt.duration_ms", *wt.EngineIAPITBTMs, baseTags, nowNano)
		}
		if wt.EngineServiceTBTMs != nil {
			s.AddDurationMs("codex.responses_api_engine_service_tbt.duration_ms", *wt.EngineServiceTBTMs, baseTags, nowNano)
		}
	}
}

// ---------------------------------------------------------------- OTLP/HTTP JSON Wire Builder

type otlpExportMetricsRequest struct {
	ResourceMetrics []otlpResourceMetrics `json:"resourceMetrics"`
}

type otlpResourceMetrics struct {
	Resource     otlpResource       `json:"resource"`
	ScopeMetrics []otlpScopeMetrics `json:"scopeMetrics"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes"`
}

type otlpScopeMetrics struct {
	Scope   otlpInstrumentationScope `json:"scope"`
	Metrics []otlpMetric             `json:"metrics"`
}

type otlpInstrumentationScope struct {
	Name string `json:"name"`
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue string `json:"stringValue"`
}

type otlpMetric struct {
	Name                 string                    `json:"name"`
	Description          string                    `json:"description,omitempty"`
	Unit                 string                    `json:"unit,omitempty"`
	Sum                  *otlpSum                  `json:"sum,omitempty"`
	Gauge                *otlpGauge                `json:"gauge,omitempty"`
	Histogram            *otlpHistogram            `json:"histogram,omitempty"`
	ExponentialHistogram *otlpExponentialHistogram `json:"exponentialHistogram,omitempty"`
}

type otlpSum struct {
	DataPoints             []otlpNumberDataPoint `json:"dataPoints"`
	AggregationTemporality int                   `json:"aggregationTemporality"`
	IsMonotonic            bool                  `json:"isMonotonic"`
}

type otlpGauge struct {
	DataPoints []otlpNumberDataPoint `json:"dataPoints"`
}

type otlpNumberDataPoint struct {
	Attributes        []otlpKeyValue `json:"attributes,omitempty"`
	StartTimeUnixNano string         `json:"startTimeUnixNano,omitempty"`
	TimeUnixNano      string         `json:"timeUnixNano"`
	AsInt             string         `json:"asInt"`
}

type otlpHistogram struct {
	DataPoints             []otlpHistogramDataPoint `json:"dataPoints"`
	AggregationTemporality int                      `json:"aggregationTemporality"`
}

type otlpHistogramDataPoint struct {
	Attributes        []otlpKeyValue `json:"attributes,omitempty"`
	StartTimeUnixNano string         `json:"startTimeUnixNano"`
	TimeUnixNano      string         `json:"timeUnixNano"`
	Count             string         `json:"count"`
	Sum               float64        `json:"sum"`
	BucketCounts      []string       `json:"bucketCounts"`
	ExplicitBounds    []float64      `json:"explicitBounds"`
	Min               float64        `json:"min"`
	Max               float64        `json:"max"`
}

type otlpExponentialHistogram struct {
	DataPoints             []otlpExpHistogramDataPoint `json:"dataPoints"`
	AggregationTemporality int                         `json:"aggregationTemporality"`
}

type otlpExpHistogramDataPoint struct {
	Attributes        []otlpKeyValue     `json:"attributes,omitempty"`
	StartTimeUnixNano string             `json:"startTimeUnixNano"`
	TimeUnixNano      string             `json:"timeUnixNano"`
	Count             string             `json:"count"`
	Sum               float64            `json:"sum"`
	Scale             int                `json:"scale"`
	ZeroCount         string             `json:"zeroCount"`
	Positive          *otlpExpHistBucket `json:"positive,omitempty"`
	Min               float64            `json:"min"`
	Max               float64            `json:"max"`
}

type otlpExpHistBucket struct {
	Offset       int64    `json:"offset"`
	BucketCounts []string `json:"bucketCounts"`
}

// BuildOTLPMetricPayloads builds the OTLP/HTTP Delta JSON request bodies for a
// harvested shard batch, reproducing codex-rs dual PeriodicReader behavior:
//   - POST 1: Counter/Gauge + v1 explicit-bucket Histograms
//   - POST 2 (emitted whenever >= 1 histogram series exists): .v2. Base2 ExponentialHistograms
//     (max_size: 160, max_scale: 20).
func BuildOTLPMetricPayloads(p Persona, merged *OtelMinuteShard, exportTimeNano int64) ([][]byte, error) {
	if merged == nil || !merged.HasMetrics() {
		return nil, nil
	}
	startNano := merged.StartNano
	endNano := max(merged.EndNano, exportTimeNano)
	if startNano <= 0 || startNano > endNano {
		startNano = endNano - 60_000_000_000
	}
	startStr := strconv.FormatInt(startNano, 10)
	endStr := strconv.FormatInt(endNano, 10)

	res := buildOTLPResource(p)

	// Group series by metric name in deterministic sorted order.
	v1Metrics := buildV1Metrics(merged, startStr, endStr)
	v2Metrics := buildV2ExponentialMetrics(merged, startStr, endStr)

	var payloads [][]byte
	if len(v1Metrics) > 0 {
		b1, err := json.Marshal(otlpExportMetricsRequest{
			ResourceMetrics: []otlpResourceMetrics{{
				Resource: res,
				ScopeMetrics: []otlpScopeMetrics{{
					Scope:   otlpInstrumentationScope{Name: OtelMeterScopeName},
					Metrics: v1Metrics,
				}},
			}},
		})
		if err != nil {
			return nil, err
		}
		payloads = append(payloads, b1)
	}
	if len(v2Metrics) > 0 {
		b2, err := json.Marshal(otlpExportMetricsRequest{
			ResourceMetrics: []otlpResourceMetrics{{
				Resource: res,
				ScopeMetrics: []otlpScopeMetrics{{
					Scope:   otlpInstrumentationScope{Name: OtelMeterScopeName},
					Metrics: v2Metrics,
				}},
			}},
		})
		if err != nil {
			return nil, err
		}
		payloads = append(payloads, b2)
	}
	return payloads, nil
}

func buildOTLPResource(p Persona) otlpResource {
	ver := cmp.Or(p.AppVersion, DefaultOfficialVersion)
	otelOS := cmp.Or(p.OtelOS, "Linux")
	osVer := SanitizeMetricTagValue(cmp.Or(p.OSVersion, "Unknown"))
	attrs := []otlpKeyValue{
		{Key: "service.name", Value: otlpAnyValue{StringValue: OtelServiceName}},
		{Key: "service.version", Value: otlpAnyValue{StringValue: ver}},
		{Key: "env", Value: otlpAnyValue{StringValue: OtelEnvironment}},
	}
	if otelOS != "unspecified" {
		attrs = append(attrs, otlpKeyValue{Key: "os", Value: otlpAnyValue{StringValue: otelOS}})
	}
	if osVer != "unspecified" {
		attrs = append(attrs, otlpKeyValue{Key: "os_version", Value: otlpAnyValue{StringValue: osVer}})
	}
	attrs = append(attrs,
		otlpKeyValue{Key: "telemetry.sdk.name", Value: otlpAnyValue{StringValue: OtelSDKName}},
		otlpKeyValue{Key: "telemetry.sdk.language", Value: otlpAnyValue{StringValue: OtelSDKLanguage}},
		otlpKeyValue{Key: "telemetry.sdk.version", Value: otlpAnyValue{StringValue: OtelSDKVersion}},
	)
	return otlpResource{Attributes: attrs}
}

func tagsToOTLPAttributes(tags map[string]string) []otlpKeyValue {
	if len(tags) == 0 {
		return nil
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	attrs := make([]otlpKeyValue, 0, len(keys))
	for _, k := range keys {
		attrs = append(attrs, otlpKeyValue{
			Key:   k,
			Value: otlpAnyValue{StringValue: tags[k]},
		})
	}
	return attrs
}

func buildV1Metrics(merged *OtelMinuteShard, startStr, endStr string) []otlpMetric {
	var out []otlpMetric

	// 1. Counters
	byCounterName := make(map[string][]*CounterSample)
	for _, c := range merged.Counters {
		if IsStatsigDisabledMetric(c.Name) || c.Value <= 0 {
			continue
		}
		byCounterName[c.Name] = append(byCounterName[c.Name], c)
	}
	counterNames := sortedMapKeys(byCounterName)
	for _, name := range counterNames {
		series := byCounterName[name]
		slices.SortFunc(series, func(a, b *CounterSample) int {
			return cmp.Compare(seriesKey(a.Name, a.Tags), seriesKey(b.Name, b.Tags))
		})
		pts := make([]otlpNumberDataPoint, 0, len(series))
		var desc string
		for _, c := range series {
			desc = cmp.Or(desc, c.Description)
			pts = append(pts, otlpNumberDataPoint{
				Attributes:        tagsToOTLPAttributes(c.Tags),
				StartTimeUnixNano: startStr,
				TimeUnixNano:      endStr,
				AsInt:             strconv.FormatInt(c.Value, 10),
			})
		}
		out = append(out, otlpMetric{
			Name:        name,
			Description: desc,
			Sum: &otlpSum{
				DataPoints:             pts,
				AggregationTemporality: OtelTemporalityDelta,
				IsMonotonic:            true,
			},
		})
	}

	// 2. Gauges
	byGaugeName := make(map[string][]*GaugeSample)
	for _, g := range merged.Gauges {
		if IsStatsigDisabledMetric(g.Name) {
			continue
		}
		byGaugeName[g.Name] = append(byGaugeName[g.Name], g)
	}
	for _, name := range sortedMapKeys(byGaugeName) {
		series := byGaugeName[name]
		slices.SortFunc(series, func(a, b *GaugeSample) int {
			return cmp.Compare(seriesKey(a.Name, a.Tags), seriesKey(b.Name, b.Tags))
		})
		pts := make([]otlpNumberDataPoint, 0, len(series))
		var desc string
		for _, g := range series {
			desc = cmp.Or(desc, g.Description)
			pts = append(pts, otlpNumberDataPoint{
				Attributes:   tagsToOTLPAttributes(g.Tags),
				TimeUnixNano: endStr,
				AsInt:        strconv.FormatInt(g.Value, 10),
			})
		}
		out = append(out, otlpMetric{
			Name:        name,
			Description: desc,
			Gauge:       &otlpGauge{DataPoints: pts},
		})
	}

	// 3. v1 Explicit-bucket Histograms
	byHistName := make(map[string][]*HistogramSample)
	for _, h := range merged.Histograms {
		if IsStatsigDisabledMetric(h.Name) || len(h.Values) == 0 {
			continue
		}
		byHistName[h.Name] = append(byHistName[h.Name], h)
	}
	for _, name := range sortedMapKeys(byHistName) {
		series := byHistName[name]
		slices.SortFunc(series, func(a, b *HistogramSample) int {
			return cmp.Compare(seriesKey(a.Name, a.Tags), seriesKey(b.Name, b.Tags))
		})
		pts := make([]otlpHistogramDataPoint, 0, len(series))
		var unit, desc string
		for _, h := range series {
			unit = cmp.Or(unit, h.Unit)
			desc = cmp.Or(desc, h.Description)
			bounds := defaultHistogramBoundaries
			if h.Name == "codex.turn.critical_path.duration_ms" {
				bounds = turnCriticalPathDurationBoundaries
			} else if h.IsDuration {
				bounds = millisecondDurationBoundaries
			}
			pts = append(pts, buildExplicitHistPoint(h.Values, bounds, h.Tags, startStr, endStr))
		}
		out = append(out, otlpMetric{
			Name:        name,
			Description: desc,
			Unit:        unit,
			Histogram: &otlpHistogram{
				DataPoints:             pts,
				AggregationTemporality: OtelTemporalityDelta,
			},
		})
	}
	return out
}

func buildExplicitHistPoint(vals []float64, bounds []float64, tags map[string]string, startStr, endStr string) otlpHistogramDataPoint {
	counts := make([]uint64, len(bounds)+1)
	var sum float64
	minV, maxV := vals[0], vals[0]
	for _, v := range vals {
		sum += v
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
		idx, found := slices.BinarySearch(bounds, v)
		if found {
			// OTel explicit bucket i is (bounds[i-1], bounds[i]], inclusive upper bound!
			counts[idx]++
		} else {
			counts[idx]++
		}
	}
	strCounts := make([]string, len(counts))
	for i, c := range counts {
		strCounts[i] = strconv.FormatUint(c, 10)
	}
	return otlpHistogramDataPoint{
		Attributes:        tagsToOTLPAttributes(tags),
		StartTimeUnixNano: startStr,
		TimeUnixNano:      endStr,
		Count:             strconv.Itoa(len(vals)),
		Sum:               sum,
		BucketCounts:      strCounts,
		ExplicitBounds:    bounds,
		Min:               minV,
		Max:               maxV,
	}
}

func buildV2ExponentialMetrics(merged *OtelMinuteShard, startStr, endStr string) []otlpMetric {
	byHistName := make(map[string][]*HistogramSample)
	for _, h := range merged.Histograms {
		if IsStatsigDisabledMetric(h.Name) || len(h.Values) == 0 {
			continue
		}
		byHistName[h.Name] = append(byHistName[h.Name], h)
	}
	if len(byHistName) == 0 {
		return nil
	}
	var out []otlpMetric
	for _, origName := range sortedMapKeys(byHistName) {
		series := byHistName[origName]
		slices.SortFunc(series, func(a, b *HistogramSample) int {
			return cmp.Compare(seriesKey(a.Name, a.Tags), seriesKey(b.Name, b.Tags))
		})
		pts := make([]otlpExpHistogramDataPoint, 0, len(series))
		var unit, desc string
		for _, h := range series {
			unit = cmp.Or(unit, h.Unit)
			desc = cmp.Or(desc, h.Description)
			pts = append(pts, buildBase2ExpHistPoint(h.Values, h.Tags, startStr, endStr))
		}
		out = append(out, otlpMetric{
			Name:        V2HistogramName(origName),
			Description: desc,
			Unit:        unit,
			ExponentialHistogram: &otlpExponentialHistogram{
				DataPoints:             pts,
				AggregationTemporality: OtelTemporalityDelta,
			},
		})
	}
	return out
}

func buildBase2ExpHistPoint(vals []float64, tags map[string]string, startStr, endStr string) otlpExpHistogramDataPoint {
	var sum float64
	minV, maxV := vals[0], vals[0]
	var zeroCount uint64
	var positives []float64
	for _, v := range vals {
		sum += v
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
		if v <= 0 {
			zeroCount++
		} else {
			positives = append(positives, v)
		}
	}

	scale := expHistMaxScale
	var posBucket *otlpExpHistBucket
	if len(positives) > 0 {
		minIdx := expBucketIndex(positives[0], scale)
		maxIdx := minIdx
		for _, v := range positives[1:] {
			idx := expBucketIndex(v, scale)
			if idx < minIdx {
				minIdx = idx
			}
			if idx > maxIdx {
				maxIdx = idx
			}
		}
		for maxIdx-minIdx+1 > expHistMaxSize && scale > expHistMinScale {
			scale--
			minIdx >>= 1
			maxIdx >>= 1
		}
		span := int(maxIdx - minIdx + 1)
		counts := make([]uint64, span)
		for _, v := range positives {
			idx := expBucketIndex(v, scale)
			pos := int(idx - minIdx)
			if pos < 0 {
				pos = 0
			} else if pos >= span {
				pos = span - 1
			}
			counts[pos]++
		}
		strCounts := make([]string, span)
		for i, c := range counts {
			strCounts[i] = strconv.FormatUint(c, 10)
		}
		posBucket = &otlpExpHistBucket{
			Offset:       minIdx,
			BucketCounts: strCounts,
		}
	}

	return otlpExpHistogramDataPoint{
		Attributes:        tagsToOTLPAttributes(tags),
		StartTimeUnixNano: startStr,
		TimeUnixNano:      endStr,
		Count:             strconv.Itoa(len(vals)),
		Sum:               sum,
		Scale:             scale,
		ZeroCount:         strconv.FormatUint(zeroCount, 10),
		Positive:          posBucket,
		Min:               minV,
		Max:               maxV,
	}
}

// expBucketIndex maps val > 0 to its OpenTelemetry Base2 exponential histogram
// bucket index i covering (2^(i*2^-scale), 2^((i+1)*2^-scale)].
func expBucketIndex(val float64, scale int) int64 {
	frac, exp := math.Frexp(val)
	if frac == 0.5 {
		// Exact power of two: val == 2^(exp-1), upper inclusive bound of bucket (exp-1)*2^scale - 1.
		k := int64(exp - 1)
		if scale >= 0 {
			return (k << uint(scale)) - 1
		}
		shift := uint(-scale)
		return ((k - 1) >> shift)
	}
	if scale >= 0 {
		return int64(math.Floor(math.Log2(val) * math.Ldexp(1.0, scale)))
	}
	return int64(math.Floor(math.Log2(val))) >> uint(-scale)
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
