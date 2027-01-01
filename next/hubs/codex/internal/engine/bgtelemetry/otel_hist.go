// Package bgtelemetry implements official codex-rs rust-v0.180.0 OTLP metrics,
// analytics events, Statsig evaluations, 8-way account-sharded wire observation
// ingestion, and the single-owner cluster background lifecycle daemon on top of internal/simstate.
package bgtelemetry

import (
	"maps"
	"math"
	"slices"
	"strings"
)

const (
	StatsigOTLPAPIKeyHeader = "statsig-api-key"
	StatsigOTLPAPIKey       = "client-MkRuleRQBd6qakfnDYqJVR9JuXcY57Ljly3vi5JVUIO"
	DefaultStatsigOTLPURL   = "https://ab.chatgpt.com/otlp/v1/metrics"

	OtelMeterScopeName   = "codex"
	OtelEnvironment      = "dev"
	OtelExporterUA       = "OTel-OTLP-Exporter-Rust/0.31.0"
	OtelSDKName          = "opentelemetry"
	OtelSDKLanguage      = "rust"
	OtelSDKVersion       = "0.31.0"
	OtelTemporalityDelta = 1 // AGGREGATION_TEMPORALITY_DELTA
	ProductSKU           = "unknown"

	expHistMaxSize    = 160
	expHistMaxScale   = 20
	expHistMinScale   = -10
	maxSeriesPerShard = 1024
)

// statsigDisabledMetrics is the exact 11-metric blocklist from
// codex-rs/otel/src/metrics/config.rs:STATSIG_DISABLED_METRICS (rust-v0.180.0).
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

// IsStatsigDisabledMetric reports whether name is excluded from the built-in Statsig OTLP route.
func IsStatsigDisabledMetric(name string) bool {
	return statsigDisabledMetrics[strings.TrimSpace(name)]
}

// millisecondDurationBoundaries matches MILLISECOND_DURATION_BOUNDARIES (34 bounds).
var millisecondDurationBoundaries = []float64{
	0.0, 5.0, 10.0, 25.0, 50.0, 75.0, 100.0, 250.0, 500.0, 750.0, 1000.0,
	1250.0, 1500.0, 1750.0, 2000.0, 2250.0, 2500.0, 3000.0, 3500.0, 4000.0,
	4500.0, 5000.0, 6000.0, 7000.0, 7500.0, 8000.0, 9000.0, 10000.0, 12000.0,
	15000.0, 20000.0, 30000.0, 60000.0, 120000.0,
}

// turnCriticalPathDurationBoundaries matches TURN_CRITICAL_PATH_DURATION_BOUNDARIES (41 bounds).
var turnCriticalPathDurationBoundaries = []float64{
	0.0, 5.0, 10.0, 25.0, 50.0, 75.0, 100.0, 250.0, 500.0, 750.0, 1000.0,
	1250.0, 1500.0, 1750.0, 2000.0, 2250.0, 2500.0, 3000.0, 3500.0, 4000.0,
	4500.0, 5000.0, 6000.0, 7000.0, 7500.0, 8000.0, 9000.0, 10000.0, 12000.0,
	15000.0, 20000.0, 30000.0, 60000.0, 120000.0,
	180000.0, 300000.0, 600000.0, 900000.0, 1800000.0, 3600000.0, 7200000.0,
}

// defaultHistogramBoundaries matches the OpenTelemetry Rust SDK 15 default explicit bounds.
var defaultHistogramBoundaries = []float64{
	0.0, 5.0, 10.0, 25.0, 50.0, 75.0, 100.0, 250.0, 500.0, 750.0, 1000.0,
	2500.0, 5000.0, 7500.0, 10000.0,
}

// toolRegistrationsBoundaries matches TOOL_REGISTRATIONS_METRIC_BUCKETS (20 bounds) in codex-rs/otel/src/metrics/names.rs:125.
var toolRegistrationsBoundaries = []float64{
	0.0, 1.0, 2.0, 5.0, 10.0, 20.0, 30.0, 50.0, 75.0, 100.0, 150.0, 200.0, 300.0, 500.0, 750.0,
	1000.0, 2000.0, 5000.0, 10000.0, 20000.0,
}

func histogramBoundsFor(name string, isDuration bool) []float64 {
	if name == "codex.turn.critical_path.duration_ms" || name == "codex.turn.critical_path.component_ms" {
		return turnCriticalPathDurationBoundaries
	}
	if name == "codex.tools.registered" {
		return toolRegistrationsBoundaries
	}
	if isDuration {
		return millisecondDurationBoundaries
	}
	return defaultHistogramBoundaries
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
	ZeroCalls   int64             `json:"zcnt,omitempty"`
}

// GaugeSample represents one latest-value gauge series inside a minute shard.
type GaugeSample struct {
	Name        string            `json:"name"`
	Description string            `json:"desc,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Value       int64             `json:"val"`
}

// HistogramSample stores pre-bucketed explicit + Base2 exponential histogram stats.
type HistogramSample struct {
	Name         string            `json:"name"`
	Unit         string            `json:"unit,omitempty"`
	Description  string            `json:"desc,omitempty"`
	IsDuration   bool              `json:"dur,omitempty"`
	Tags         map[string]string `json:"tags,omitempty"`
	Count        uint64            `json:"cnt"`
	Sum          float64           `json:"sum"`
	Min          float64           `json:"min"`
	Max          float64           `json:"max"`
	BucketCounts []uint64          `json:"bkt,omitempty"`
	ExpScale     int32             `json:"esc"`
	ExpZeroCount uint64            `json:"ezc,omitempty"`
	ExpPosOffset int32             `json:"epo,omitempty"`
	ExpPosCounts []uint64          `json:"epc,omitempty"`
}

func (h *HistogramSample) clone() *HistogramSample {
	if h == nil {
		return nil
	}
	cp := *h
	cp.Tags = maps.Clone(h.Tags)
	cp.BucketCounts = slices.Clone(h.BucketCounts)
	cp.ExpPosCounts = slices.Clone(h.ExpPosCounts)
	return &cp
}

func (h *HistogramSample) recordValue(val float64) {
	if val < 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return
	}
	bounds := histogramBoundsFor(h.Name, h.IsDuration)
	if len(h.BucketCounts) != len(bounds)+1 {
		grown := make([]uint64, len(bounds)+1)
		copy(grown, h.BucketCounts)
		h.BucketCounts = grown
	}
	if h.Count == 0 {
		h.Min, h.Max, h.ExpScale = val, val, expHistMaxScale
	} else {
		h.Min, h.Max = min(h.Min, val), max(h.Max, val)
	}
	h.Count++
	h.Sum += val
	idx, _ := slices.BinarySearch(bounds, val)
	h.BucketCounts[idx]++
	h.recordExpPositiveOrZero(val, 1)
}

func (h *HistogramSample) mergeFrom(src *HistogramSample) {
	if src == nil || src.Count == 0 {
		return
	}
	if h.Count == 0 {
		*h = *src.clone()
		return
	}
	h.Count += src.Count
	h.Sum += src.Sum
	h.Min, h.Max = min(h.Min, src.Min), max(h.Max, src.Max)
	if len(src.BucketCounts) > 0 {
		if len(h.BucketCounts) < len(src.BucketCounts) {
			grown := make([]uint64, len(src.BucketCounts))
			copy(grown, h.BucketCounts)
			h.BucketCounts = grown
		}
		for i, c := range src.BucketCounts {
			h.BucketCounts[i] += c
		}
	}
	h.ExpZeroCount += src.ExpZeroCount
	h.mergeExpPosFrom(src)
}

func (h *HistogramSample) mergeExpPosFrom(src *HistogramSample) {
	if len(src.ExpPosCounts) == 0 {
		return
	}
	if len(h.ExpPosCounts) == 0 {
		h.ExpScale, h.ExpPosOffset = src.ExpScale, src.ExpPosOffset
		h.ExpPosCounts = slices.Clone(src.ExpPosCounts)
		return
	}
	targetScale := min(h.ExpScale, src.ExpScale)
	if h.ExpScale > targetScale {
		h.downscaleExpBy(h.ExpScale - targetScale)
	}
	srcCopy := HistogramSample{ExpScale: src.ExpScale, ExpPosOffset: src.ExpPosOffset, ExpPosCounts: slices.Clone(src.ExpPosCounts)}
	if srcCopy.ExpScale > targetScale {
		srcCopy.downscaleExpBy(srcCopy.ExpScale - targetScale)
	}
	minIdx := min(int64(h.ExpPosOffset), int64(srcCopy.ExpPosOffset))
	maxIdx := max(int64(h.ExpPosOffset)+int64(len(h.ExpPosCounts))-1, int64(srcCopy.ExpPosOffset)+int64(len(srcCopy.ExpPosCounts))-1)
	for (maxIdx-minIdx+1 > expHistMaxSize || minIdx < math.MinInt32 || maxIdx > math.MaxInt32) && targetScale > expHistMinScale {
		targetScale--
		h.downscaleExpBy(1)
		srcCopy.downscaleExpBy(1)
		minIdx = min(int64(h.ExpPosOffset), int64(srcCopy.ExpPosOffset))
		maxIdx = max(int64(h.ExpPosOffset)+int64(len(h.ExpPosCounts))-1, int64(srcCopy.ExpPosOffset)+int64(len(srcCopy.ExpPosCounts))-1)
	}
	span := min(int(maxIdx-minIdx+1), expHistMaxSize)
	mergedPos := make([]uint64, span)
	addInto := func(offset int64, counts []uint64) {
		for i, c := range counts {
			if c > 0 {
				pos := min(max(int(offset+int64(i)-minIdx), 0), span-1)
				mergedPos[pos] += c
			}
		}
	}
	addInto(int64(h.ExpPosOffset), h.ExpPosCounts)
	addInto(int64(srcCopy.ExpPosOffset), srcCopy.ExpPosCounts)
	h.ExpScale, h.ExpPosOffset, h.ExpPosCounts = targetScale, int32(minIdx), mergedPos
}

func subtractHistogramSample(cur, exp *HistogramSample) *HistogramSample {
	if cur == nil || cur.Count == 0 {
		return nil
	}
	if exp == nil || exp.Count == 0 {
		return cur.clone()
	}
	if cur.Count <= exp.Count {
		return nil
	}
	rem := cur.clone()
	rem.Count = cur.Count - exp.Count
	rem.Sum = max(0, cur.Sum-exp.Sum)
	for i := 0; i < min(len(rem.BucketCounts), len(exp.BucketCounts)); i++ {
		rem.BucketCounts[i] -= min(rem.BucketCounts[i], exp.BucketCounts[i])
	}
	rem.ExpZeroCount -= min(rem.ExpZeroCount, exp.ExpZeroCount)
	rem.subtractExpPos(exp)
	return rem
}

func (rem *HistogramSample) subtractExpPos(exp *HistogramSample) {
	if len(rem.ExpPosCounts) == 0 || len(exp.ExpPosCounts) == 0 {
		return
	}
	targetScale := min(rem.ExpScale, exp.ExpScale)
	if rem.ExpScale > targetScale {
		rem.downscaleExpBy(rem.ExpScale - targetScale)
	}
	expCopy := HistogramSample{ExpScale: exp.ExpScale, ExpPosOffset: exp.ExpPosOffset, ExpPosCounts: slices.Clone(exp.ExpPosCounts)}
	if expCopy.ExpScale > targetScale {
		expCopy.downscaleExpBy(expCopy.ExpScale - targetScale)
	}
	remStart, expStart := int64(rem.ExpPosOffset), int64(expCopy.ExpPosOffset)
	for j, ec := range expCopy.ExpPosCounts {
		idx := expStart + int64(j) - remStart
		if ec > 0 && idx >= 0 && idx < int64(len(rem.ExpPosCounts)) {
			rem.ExpPosCounts[idx] -= min(rem.ExpPosCounts[idx], ec)
		}
	}
	startTrim := 0
	for startTrim < len(rem.ExpPosCounts) && rem.ExpPosCounts[startTrim] == 0 {
		startTrim++
	}
	if startTrim == len(rem.ExpPosCounts) {
		rem.ExpPosOffset, rem.ExpPosCounts = 0, nil
		return
	}
	endTrim := len(rem.ExpPosCounts)
	for endTrim > startTrim && rem.ExpPosCounts[endTrim-1] == 0 {
		endTrim--
	}
	rem.ExpPosOffset += int32(startTrim)
	rem.ExpPosCounts = slices.Clone(rem.ExpPosCounts[startTrim:endTrim])
}
