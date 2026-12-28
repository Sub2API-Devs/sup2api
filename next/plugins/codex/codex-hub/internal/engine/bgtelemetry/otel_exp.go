package bgtelemetry

import (
	"math"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
)

func (h *HistogramSample) recordExpPositiveOrZero(val float64, count uint64) {
	if count == 0 {
		return
	}
	if val <= 0 {
		h.ExpZeroCount += count
		return
	}
	if len(h.ExpPosCounts) == 0 {
		scale := int32(expHistMaxScale)
		eidx := expBucketIndex(val, int(scale))
		for (eidx < math.MinInt32 || eidx > math.MaxInt32) && scale > expHistMinScale {
			scale--
			eidx >>= 1
		}
		h.ExpScale, h.ExpPosOffset, h.ExpPosCounts = scale, int32(eidx), []uint64{count}
		return
	}

	eidx := expBucketIndex(val, int(h.ExpScale))
	curMin := int64(h.ExpPosOffset)
	curMax := curMin + int64(len(h.ExpPosCounts)) - 1
	newMin, newMax := min(curMin, eidx), max(curMax, eidx)
	for (newMax-newMin+1 > expHistMaxSize || newMin < math.MinInt32 || newMax > math.MaxInt32) && h.ExpScale > expHistMinScale {
		h.downscaleExpBy(1)
		eidx >>= 1
		curMin = int64(h.ExpPosOffset)
		curMax = curMin + int64(len(h.ExpPosCounts)) - 1
		newMin, newMax = min(curMin, eidx), max(curMax, eidx)
	}
	if eidx < curMin {
		prepend := int(curMin - eidx)
		if prepend+len(h.ExpPosCounts) <= expHistMaxSize {
			expanded := make([]uint64, prepend+len(h.ExpPosCounts))
			copy(expanded[prepend:], h.ExpPosCounts)
			h.ExpPosCounts, h.ExpPosOffset = expanded, int32(eidx)
		}
	} else if eidx > curMax {
		needLen := int(eidx - curMin + 1)
		if needLen <= expHistMaxSize {
			expanded := make([]uint64, needLen)
			copy(expanded, h.ExpPosCounts)
			h.ExpPosCounts = expanded
		}
	}
	pos := min(max(int(eidx-int64(h.ExpPosOffset)), 0), len(h.ExpPosCounts)-1)
	h.ExpPosCounts[pos] += count
}

func (h *HistogramSample) downscaleExpBy(delta int32) {
	if delta <= 0 || len(h.ExpPosCounts) == 0 {
		h.ExpScale -= max(delta, 0)
		return
	}
	shift := uint(delta)
	oldStart := int64(h.ExpPosOffset)
	oldEnd := oldStart + int64(len(h.ExpPosCounts)) - 1
	newStart, newEnd := oldStart>>shift, oldEnd>>shift
	out := make([]uint64, newEnd-newStart+1)
	for i, c := range h.ExpPosCounts {
		if c > 0 {
			nb := (oldStart + int64(i)) >> shift
			out[nb-newStart] += c
		}
	}
	h.ExpScale -= delta
	h.ExpPosOffset, h.ExpPosCounts = int32(newStart), out
}

// expBucketIndex maps val > 0 to its OpenTelemetry Base2 exponential histogram
// bucket index i covering (base^i, base^(i+1)] where base = 2^(2^-scale).
func expBucketIndex(val float64, scale int) int64 {
	frac, exp := math.Frexp(val)
	if frac == 0.5 {
		k := int64(exp - 1)
		if scale >= 0 {
			return (k << uint(scale)) - 1
		}
		return (k - 1) >> uint(-scale)
	}
	var idx int64
	if scale >= 0 {
		idx = int64(math.Floor(math.Log2(val) * math.Ldexp(1.0, scale)))
	} else {
		idx = int64(math.Floor(math.Log2(val))) >> uint(-scale)
	}
	if lower := math.Exp2(math.Ldexp(float64(idx), -scale)); !math.IsInf(lower, 0) && lower > 0 && val <= lower {
		idx--
	} else if upper := math.Exp2(math.Ldexp(float64(idx+1), -scale)); !math.IsInf(upper, 0) && upper > 0 && val > upper {
		idx++
	}
	return idx
}

// OtelMinuteShard is persisted at otel:shard:<acct_id>:<min_epoch>:<node_id> (TTL 15m).
type OtelMinuteShard struct {
	MinEpoch   int64                       `json:"min_epoch"`
	NodeID     string                      `json:"node_id"`
	StartNano  int64                       `json:"start_ns"`
	EndNano    int64                       `json:"end_ns"`
	Counters   map[string]*CounterSample   `json:"counters,omitempty"`
	Gauges     map[string]*GaugeSample     `json:"gauges,omitempty"`
	Histograms map[string]*HistogramSample `json:"histograms,omitempty"`
}

// NewOtelMinuteShard allocates an empty minute shard for (minEpoch, nodeID).
func NewOtelMinuteShard(minEpoch int64, nodeID string, nowNano int64) *OtelMinuteShard {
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

// IsEmpty reports whether s contains zero metric series.
func (s *OtelMinuteShard) IsEmpty() bool {
	return s == nil || (len(s.Counters) == 0 && len(s.Gauges) == 0 && len(s.Histograms) == 0)
}

// HasMetrics reports whether s contains at least one recorded metric series.
func (s *OtelMinuteShard) HasMetrics() bool { return !s.IsEmpty() }

func (s *OtelMinuteShard) totalSeries() int {
	return len(s.Counters) + len(s.Gauges) + len(s.Histograms)
}

func seriesKey(name string, tags map[string]string) string {
	if len(tags) == 0 {
		return name
	}
	keys := sortedMapKeys(tags)
	var sb strings.Builder
	sb.WriteString(name)
	for _, k := range keys {
		sb.WriteString("|" + k + "=" + tags[k])
	}
	return sb.String()
}

// validateMetricAndTags enforces codex-rs/otel/src/metrics/validation.rs:14-54 strictly ([P0-1]):
// if metric name, any tag key, or any tag value is invalid (including ',' in bundle_shape),
// the entire metric recording is rejected and dropped rather than silently mutated!
func validateMetricAndTags(name string, tags map[string]string) (map[string]string, bool) {
	if !persona.IsValidOTelMetricName(name) || IsStatsigDisabledMetric(name) {
		return nil, false
	}
	if len(tags) == 0 {
		return nil, true
	}
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		if !persona.IsValidOTelTagKey(k) || !persona.IsValidOTelTagValue(v) {
			return nil, false
		}
		out[k] = v
	}
	return out, true
}

// AddCounter increments a non-disabled validated counter in the shard.
func (s *OtelMinuteShard) AddCounter(name string, inc int64, tags map[string]string, nowNano int64) {
	if inc > 0 {
		s.addCounterInternal(name, inc, false, tags, nowNano)
	}
}

// AddCounterZeroAllowed records a non-negative validated counter increment (including 0).
func (s *OtelMinuteShard) AddCounterZeroAllowed(name string, inc int64, tags map[string]string, nowNano int64) {
	if inc >= 0 {
		s.addCounterInternal(name, inc, true, tags, nowNano)
	}
}

func (s *OtelMinuteShard) addCounterInternal(name string, inc int64, zeroAllowed bool, tags map[string]string, nowNano int64) {
	cleanTags, ok := validateMetricAndTags(name, tags)
	if !ok {
		return
	}
	k := seriesKey(name, cleanTags)
	if s.Counters == nil {
		s.Counters = make(map[string]*CounterSample)
	}
	if cur, exists := s.Counters[k]; exists {
		cur.Value += inc
		if zeroAllowed {
			cur.ZeroCalls++
		}
	} else {
		if s.totalSeries() >= maxSeriesPerShard {
			return
		}
		var zc int64
		if zeroAllowed {
			zc = 1
		}
		s.Counters[k] = &CounterSample{Name: name, Tags: cleanTags, Value: inc, ZeroCalls: zc}
	}
	s.EndNano = max(s.EndNano, nowNano)
}

// SetGauge records a validated latest-value gauge in the shard.
func (s *OtelMinuteShard) SetGauge(name string, val int64, tags map[string]string, nowNano int64) {
	cleanTags, ok := validateMetricAndTags(name, tags)
	if !ok {
		return
	}
	k := seriesKey(name, cleanTags)
	if s.Gauges == nil {
		s.Gauges = make(map[string]*GaugeSample)
	}
	if _, exists := s.Gauges[k]; !exists && s.totalSeries() >= maxSeriesPerShard {
		return
	}
	s.Gauges[k] = &GaugeSample{Name: name, Tags: cleanTags, Value: val}
	s.EndNano = max(s.EndNano, nowNano)
}

// AddDurationMs records a validated millisecond duration histogram sample.
func (s *OtelMinuteShard) AddDurationMs(name string, ms float64, tags map[string]string, nowNano int64) {
	if ms >= 0 && !math.IsNaN(ms) && !math.IsInf(ms, 0) {
		s.addHist(name, "ms", "Duration in milliseconds.", true, ms, tags, nowNano)
	}
}

// AddHistogram records a validated generic non-negative histogram sample.
func (s *OtelMinuteShard) AddHistogram(name string, val float64, tags map[string]string, nowNano int64) {
	if val >= 0 && !math.IsNaN(val) && !math.IsInf(val, 0) {
		s.addHist(name, "", "", false, val, tags, nowNano)
	}
}

func (s *OtelMinuteShard) addHist(name, unit, desc string, isDur bool, val float64, tags map[string]string, nowNano int64) {
	cleanTags, ok := validateMetricAndTags(name, tags)
	if !ok {
		return
	}
	k := seriesKey(name, cleanTags)
	if s.Histograms == nil {
		s.Histograms = make(map[string]*HistogramSample)
	}
	cur, exists := s.Histograms[k]
	if !exists {
		if s.totalSeries() >= maxSeriesPerShard {
			return
		}
		cur = &HistogramSample{Name: name, Unit: unit, Description: desc, IsDuration: isDur, Tags: cleanTags}
		s.Histograms[k] = cur
	}
	cur.recordValue(val)
	s.EndNano = max(s.EndNano, nowNano)
}
