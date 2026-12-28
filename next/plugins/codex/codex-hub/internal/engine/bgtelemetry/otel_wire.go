package bgtelemetry

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
)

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
	BucketCounts      []uint64       `json:"bucketCounts"`
	ExplicitBounds    []float64      `json:"explicitBounds"`
	Min               float64        `json:"min"`
	Max               float64        `json:"max"`
}

type otlpExponentialHistogram struct {
	DataPoints             []otlpExpHistogramDataPoint `json:"dataPoints"`
	AggregationTemporality int                         `json:"aggregationTemporality"`
}

type otlpExpHistogramDataPoint struct {
	Attributes        []otlpKeyValue    `json:"attributes,omitempty"`
	StartTimeUnixNano string            `json:"startTimeUnixNano"`
	TimeUnixNano      string            `json:"timeUnixNano"`
	Count             string            `json:"count"`
	Sum               float64           `json:"sum"`
	Scale             int               `json:"scale"`
	ZeroCount         string            `json:"zeroCount"`
	Positive          otlpExpHistBucket `json:"positive"`
	Negative          otlpExpHistBucket `json:"negative"`
	Min               float64           `json:"min"`
	Max               float64           `json:"max"`
}

type otlpExpHistBucket struct {
	Offset       int64    `json:"offset"`
	BucketCounts []uint64 `json:"bucketCounts"`
}

// FormatStatsigOTLPURL normalizes a configured Statsig OTLP endpoint URL.
func FormatStatsigOTLPURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return DefaultStatsigOTLPURL
	}
	if strings.HasSuffix(s, "/otlp/v1/metrics") || strings.HasSuffix(s, "/v1/metrics") {
		return s
	}
	return s + "/otlp/v1/metrics"
}

// BuildOTLPMetricPayloads builds OTLP/HTTP Delta JSON request bodies using merged.StartNano and exportTimeNano.
func BuildOTLPMetricPayloads(p persona.Persona, merged *OtelMinuteShard, exportTimeNano int64) ([][]byte, error) {
	if merged == nil || !merged.HasMetrics() {
		return nil, nil
	}
	endNano := max(merged.EndNano, exportTimeNano)
	startNano := merged.StartNano
	if startNano <= 0 || startNano >= endNano {
		startNano = max(endNano-60_000_000_000, 1)
	}
	return BuildOTLPMetricPayloadsWithWindow(p, merged, startNano, endNano)
}

// BuildOTLPMetricPayloadsWithWindow builds 2-space indented OTLP/HTTP Delta JSON request bodies
// over an exact contiguous [startNano, endNano] interval (flattened to <= 3 nesting levels):
//   - POST 1: Counter/Gauge + v1 explicit-bucket Histograms
//   - POST 2 (emitted whenever >= 1 histogram series exists): .v2. Base2 ExponentialHistograms.
func BuildOTLPMetricPayloadsWithWindow(p persona.Persona, merged *OtelMinuteShard, startNano, endNano int64) ([][]byte, error) {
	if merged == nil || !merged.HasMetrics() {
		return nil, nil
	}
	if endNano <= 0 {
		endNano = max(merged.EndNano, 2)
	}
	if startNano <= 0 || startNano >= endNano {
		startNano = max(endNano-1_000_000, 1)
	}
	startStr := strconv.FormatInt(startNano, 10)
	endStr := strconv.FormatInt(endNano, 10)

	res := buildOTLPResource(p)
	var v1Metrics []otlpMetric
	v1Metrics = append(v1Metrics, buildCounterMetrics(merged.Counters, startStr, endStr)...)
	v1Metrics = append(v1Metrics, buildGaugeMetrics(merged.Gauges, endStr)...)
	v1Metrics = append(v1Metrics, buildExplicitHistMetrics(merged.Histograms, startStr, endStr)...)
	v2Metrics := buildV2ExponentialMetrics(merged.Histograms, startStr, endStr)

	var payloads [][]byte
	for _, batch := range [][]otlpMetric{v1Metrics, v2Metrics} {
		if len(batch) == 0 {
			continue
		}
		encoded, err := marshalOTLPBatch(res, batch)
		if err != nil {
			return nil, err
		}
		payloads = append(payloads, encoded)
	}
	return payloads, nil
}

func marshalOTLPBatch(res otlpResource, metrics []otlpMetric) ([]byte, error) {
	return json.MarshalIndent(otlpExportMetricsRequest{
		ResourceMetrics: []otlpResourceMetrics{{
			Resource: res,
			ScopeMetrics: []otlpScopeMetrics{{
				Scope:   otlpInstrumentationScope{Name: OtelMeterScopeName},
				Metrics: metrics,
			}},
		}},
	}, "", "  ")
}

func buildOTLPResource(p persona.Persona) otlpResource {
	ver := codexprim.WholeClientVersion(cmp.Or(p.AppVersion, codexprim.DefaultOfficialVersion))
	otelOS := cmp.Or(p.OtelOS, "Ubuntu")
	osVer := persona.SanitizeMetricTagValue(cmp.Or(p.OSVersion, "24.4.0"))
	serviceName := persona.ResolvePersonaTelemetrySpec(p.Originator, p.ClientName).OTLPServiceName
	attrs := []otlpKeyValue{
		{Key: "service.name", Value: otlpAnyValue{StringValue: serviceName}},
		{Key: "service.version", Value: otlpAnyValue{StringValue: ver}},
		{Key: "env", Value: otlpAnyValue{StringValue: OtelEnvironment}},
	}
	if otelOS != "unspecified" {
		attrs = append(attrs, otlpKeyValue{Key: "os", Value: otlpAnyValue{StringValue: otelOS}})
	}
	if osVer != "unspecified" {
		attrs = append(attrs, otlpKeyValue{Key: "os_version", Value: otlpAnyValue{StringValue: osVer}})
	}
	return otlpResource{Attributes: append(attrs,
		otlpKeyValue{Key: "telemetry.sdk.name", Value: otlpAnyValue{StringValue: OtelSDKName}},
		otlpKeyValue{Key: "telemetry.sdk.language", Value: otlpAnyValue{StringValue: OtelSDKLanguage}},
		otlpKeyValue{Key: "telemetry.sdk.version", Value: otlpAnyValue{StringValue: OtelSDKVersion}},
	)}
}

func tagsToOTLPAttributes(tags map[string]string) []otlpKeyValue {
	if len(tags) == 0 {
		return nil
	}
	keys := sortedMapKeys(tags)
	attrs := make([]otlpKeyValue, 0, len(keys))
	for _, k := range keys {
		attrs = append(attrs, otlpKeyValue{Key: k, Value: otlpAnyValue{StringValue: tags[k]}})
	}
	return attrs
}

func buildCounterMetrics(counters map[string]*CounterSample, startStr, endStr string) []otlpMetric {
	byName := make(map[string][]*CounterSample)
	for _, c := range counters {
		if !IsStatsigDisabledMetric(c.Name) && c.Value >= 0 && (c.Value > 0 || c.ZeroCalls > 0) {
			byName[c.Name] = append(byName[c.Name], c)
		}
	}
	out := make([]otlpMetric, 0, len(byName))
	for _, name := range sortedMapKeys(byName) {
		series := byName[name]
		slices.SortFunc(series, func(a, b *CounterSample) int {
			return cmp.Compare(seriesKey(a.Name, a.Tags), seriesKey(b.Name, b.Tags))
		})
		pts, desc := buildCounterPoints(series, startStr, endStr)
		out = append(out, otlpMetric{
			Name: name, Description: desc,
			Sum: &otlpSum{DataPoints: pts, AggregationTemporality: OtelTemporalityDelta, IsMonotonic: true},
		})
	}
	return out
}

func buildCounterPoints(series []*CounterSample, startStr, endStr string) ([]otlpNumberDataPoint, string) {
	pts := make([]otlpNumberDataPoint, 0, len(series))
	var desc string
	for _, c := range series {
		desc = cmp.Or(desc, c.Description)
		pts = append(pts, otlpNumberDataPoint{
			Attributes: tagsToOTLPAttributes(c.Tags), StartTimeUnixNano: startStr,
			TimeUnixNano: endStr, AsInt: strconv.FormatInt(c.Value, 10),
		})
	}
	return pts, desc
}

func buildGaugeMetrics(gauges map[string]*GaugeSample, endStr string) []otlpMetric {
	byName := make(map[string][]*GaugeSample)
	for _, g := range gauges {
		if !IsStatsigDisabledMetric(g.Name) {
			byName[g.Name] = append(byName[g.Name], g)
		}
	}
	out := make([]otlpMetric, 0, len(byName))
	for _, name := range sortedMapKeys(byName) {
		series := byName[name]
		slices.SortFunc(series, func(a, b *GaugeSample) int {
			return cmp.Compare(seriesKey(a.Name, a.Tags), seriesKey(b.Name, b.Tags))
		})
		pts, desc := buildGaugePoints(series, endStr)
		out = append(out, otlpMetric{Name: name, Description: desc, Gauge: &otlpGauge{DataPoints: pts}})
	}
	return out
}

func buildGaugePoints(series []*GaugeSample, endStr string) ([]otlpNumberDataPoint, string) {
	pts := make([]otlpNumberDataPoint, 0, len(series))
	var desc string
	for _, g := range series {
		desc = cmp.Or(desc, g.Description)
		pts = append(pts, otlpNumberDataPoint{
			Attributes: tagsToOTLPAttributes(g.Tags), TimeUnixNano: endStr, AsInt: strconv.FormatInt(g.Value, 10),
		})
	}
	return pts, desc
}

func groupValidHistograms(histograms map[string]*HistogramSample) map[string][]*HistogramSample {
	byName := make(map[string][]*HistogramSample)
	for _, h := range histograms {
		if !IsStatsigDisabledMetric(h.Name) && h.Count > 0 {
			byName[h.Name] = append(byName[h.Name], h)
		}
	}
	for _, series := range byName {
		slices.SortFunc(series, func(a, b *HistogramSample) int {
			return cmp.Compare(seriesKey(a.Name, a.Tags), seriesKey(b.Name, b.Tags))
		})
	}
	return byName
}

func buildExplicitHistMetrics(histograms map[string]*HistogramSample, startStr, endStr string) []otlpMetric {
	byName := groupValidHistograms(histograms)
	out := make([]otlpMetric, 0, len(byName))
	for _, name := range sortedMapKeys(byName) {
		pts, unit, desc := buildExplicitHistPoints(byName[name], startStr, endStr)
		out = append(out, otlpMetric{
			Name: name, Description: desc, Unit: unit,
			Histogram: &otlpHistogram{DataPoints: pts, AggregationTemporality: OtelTemporalityDelta},
		})
	}
	return out
}

func buildExplicitHistPoints(series []*HistogramSample, startStr, endStr string) ([]otlpHistogramDataPoint, string, string) {
	pts := make([]otlpHistogramDataPoint, 0, len(series))
	var unit, desc string
	for _, h := range series {
		unit, desc = cmp.Or(unit, h.Unit), cmp.Or(desc, h.Description)
		bounds := histogramBoundsFor(h.Name, h.IsDuration)
		counts := make([]uint64, len(bounds)+1)
		copy(counts, h.BucketCounts)
		pts = append(pts, otlpHistogramDataPoint{
			Attributes: tagsToOTLPAttributes(h.Tags), StartTimeUnixNano: startStr, TimeUnixNano: endStr,
			Count: strconv.FormatUint(h.Count, 10), Sum: h.Sum, BucketCounts: counts,
			ExplicitBounds: bounds, Min: h.Min, Max: h.Max,
		})
	}
	return pts, unit, desc
}

func buildV2ExponentialMetrics(histograms map[string]*HistogramSample, startStr, endStr string) []otlpMetric {
	byName := groupValidHistograms(histograms)
	if len(byName) == 0 {
		return nil
	}
	out := make([]otlpMetric, 0, len(byName))
	for _, origName := range sortedMapKeys(byName) {
		pts, unit, desc := buildExpHistPoints(byName[origName], startStr, endStr)
		out = append(out, otlpMetric{
			Name: V2HistogramName(origName), Description: desc, Unit: unit,
			ExponentialHistogram: &otlpExponentialHistogram{DataPoints: pts, AggregationTemporality: OtelTemporalityDelta},
		})
	}
	return out
}

func buildExpHistPoints(series []*HistogramSample, startStr, endStr string) ([]otlpExpHistogramDataPoint, string, string) {
	pts := make([]otlpExpHistogramDataPoint, 0, len(series))
	var unit, desc string
	for _, h := range series {
		unit, desc = cmp.Or(unit, h.Unit), cmp.Or(desc, h.Description)
		pos := otlpExpHistBucket{Offset: 0, BucketCounts: []uint64{}}
		if len(h.ExpPosCounts) > 0 {
			pos = otlpExpHistBucket{Offset: int64(h.ExpPosOffset), BucketCounts: slices.Clone(h.ExpPosCounts)}
		}
		pts = append(pts, otlpExpHistogramDataPoint{
			Attributes: tagsToOTLPAttributes(h.Tags), StartTimeUnixNano: startStr, TimeUnixNano: endStr,
			Count: strconv.FormatUint(h.Count, 10), Sum: h.Sum, Scale: int(h.ExpScale),
			ZeroCount: strconv.FormatUint(h.ExpZeroCount, 10),
			Positive:  pos, Negative: otlpExpHistBucket{Offset: 0, BucketCounts: []uint64{}},
			Min: h.Min, Max: h.Max,
		})
	}
	return pts, unit, desc
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
