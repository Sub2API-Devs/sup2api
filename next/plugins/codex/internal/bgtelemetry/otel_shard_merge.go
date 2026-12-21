package bgtelemetry

import (
	"maps"
	"slices"
)

func (s *OtelMinuteShard) addPrebucketedStreamDurationMs(name string, se *StreamEventsObservation, tags map[string]string, nowNano int64) {
	if se == nil || se.DurationCount == 0 {
		return
	}
	cleanTags, ok := validateMetricAndTags(name, tags)
	if !ok {
		return
	}
	bounds := millisecondDurationBoundaries
	bkts := make([]uint64, len(bounds)+1)
	var sumBuckets uint64
	for i := 0; i < min(len(se.DurationBuckets), len(bkts)); i++ {
		bkts[i] = se.DurationBuckets[i]
		sumBuckets += bkts[i]
	}
	if sumBuckets == 0 {
		mean := 0.0
		if se.DurationSumMs >= 0 {
			mean = se.DurationSumMs / float64(se.DurationCount)
		}
		idx, _ := slices.BinarySearch(bounds, mean)
		bkts[idx] = se.DurationCount
	}
	sample := &HistogramSample{
		Name: name, Unit: "ms", Description: "Duration in milliseconds.", IsDuration: true,
		Tags: cleanTags, Count: se.DurationCount, Sum: max(se.DurationSumMs, 0),
		Min: max(se.DurationMinMs, 0), Max: max(se.DurationMaxMs, 0),
		BucketCounts: bkts, ExpScale: expHistMaxScale,
	}
	for i, c := range bkts {
		if c == 0 {
			continue
		}
		rep := 0.0
		if i > 0 && i < len(bounds) {
			rep = (bounds[i-1] + bounds[i]) * 0.5
		} else if i >= len(bounds) {
			rep = max(sample.Max, bounds[len(bounds)-1]+1)
		}
		sample.recordExpPositiveOrZero(rep, c)
	}
	k := seriesKey(name, cleanTags)
	if s.Histograms == nil {
		s.Histograms = make(map[string]*HistogramSample)
	}
	if cur, exists := s.Histograms[k]; exists {
		cur.mergeFrom(sample)
	} else if s.totalSeries() < maxSeriesPerShard {
		s.Histograms[k] = sample
	}
	s.EndNano = max(s.EndNano, nowNano)
}

// Merge combines src into s losslessly.
func (s *OtelMinuteShard) Merge(src *OtelMinuteShard) {
	if src == nil {
		return
	}
	if s.StartNano == 0 || (src.StartNano > 0 && src.StartNano < s.StartNano) {
		s.StartNano = src.StartNano
	}
	s.EndNano = max(s.EndNano, src.EndNano)
	for k, c := range src.Counters {
		if IsStatsigDisabledMetric(c.Name) {
			continue
		}
		if s.Counters == nil {
			s.Counters = make(map[string]*CounterSample)
		}
		if dst, ok := s.Counters[k]; ok {
			dst.Value += c.Value
			dst.ZeroCalls += c.ZeroCalls
		} else if s.totalSeries() < maxSeriesPerShard {
			cp := *c
			cp.Tags = maps.Clone(c.Tags)
			s.Counters[k] = &cp
		}
	}
	for k, g := range src.Gauges {
		if !IsStatsigDisabledMetric(g.Name) {
			if s.Gauges == nil {
				s.Gauges = make(map[string]*GaugeSample)
			}
			if _, ok := s.Gauges[k]; ok || s.totalSeries() < maxSeriesPerShard {
				cp := *g
				cp.Tags = maps.Clone(g.Tags)
				s.Gauges[k] = &cp
			}
		}
	}
	for k, h := range src.Histograms {
		if !IsStatsigDisabledMetric(h.Name) && h.Count > 0 {
			if s.Histograms == nil {
				s.Histograms = make(map[string]*HistogramSample)
			}
			if dst, ok := s.Histograms[k]; ok {
				dst.mergeFrom(h)
			} else if s.totalSeries() < maxSeriesPerShard {
				s.Histograms[k] = h.clone()
			}
		}
	}
}

// SubtractExported returns a copy of s containing any delta added after exported was read.
func (s *OtelMinuteShard) SubtractExported(exported *OtelMinuteShard) *OtelMinuteShard {
	if s == nil {
		return nil
	}
	startNano := s.StartNano
	if exported != nil {
		startNano = max(exported.EndNano, s.StartNano)
	}
	out := NewOtelMinuteShard(s.MinEpoch, s.NodeID, s.EndNano)
	out.StartNano = startNano
	for k, c := range s.Counters {
		remVal, remZ := c.Value, c.ZeroCalls
		if exported != nil {
			if ec, ok := exported.Counters[k]; ok {
				remVal -= ec.Value
				remZ -= ec.ZeroCalls
			}
		}
		if remVal > 0 || remZ > 0 {
			cp := *c
			cp.Tags = maps.Clone(c.Tags)
			cp.Value, cp.ZeroCalls = max(remVal, 0), max(remZ, 0)
			out.Counters[k] = &cp
		}
	}
	for k, g := range s.Gauges {
		if exported == nil || exported.Gauges[k] == nil || exported.Gauges[k].Value != g.Value {
			cp := *g
			cp.Tags = maps.Clone(g.Tags)
			out.Gauges[k] = &cp
		}
	}
	for k, h := range s.Histograms {
		var eh *HistogramSample
		if exported != nil {
			eh = exported.Histograms[k]
		}
		if remH := subtractHistogramSample(h, eh); remH != nil && remH.Count > 0 {
			out.Histograms[k] = remH
		}
	}
	return out
}
