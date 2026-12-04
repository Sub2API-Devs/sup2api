package convert

import (
	"sync"
	"time"
)

// Health counts how the plugins' converters did on this node within the
// last hour: the calls of each side of each protocol a plugin provides, how
// many failed, and how long the request calls took. A failure is the
// converter's own (ConverterError), never the request's or the upstream's.
// The zero value is ready to use; a nil *Health counts nothing.
type Health struct {
	mu sync.Mutex
	by map[healthKey]*healthWindow
	// now is the clock, time.Now when nil.
	now func() time.Time
}

type healthKey struct {
	plugin, protocol string
	side             Side
}

// healthMinutes is how far back Health counts.
const healthMinutes = 60

// latencyBounds are the upper bounds, in milliseconds, of the buckets the
// durations of the request calls are counted in; longer ones fall in a
// last bucket reported as the last bound.
var latencyBounds = [...]float64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}

// healthSlot is one minute of a converter.
type healthSlot struct {
	minute          int64
	calls, failures int
	latency         [len(latencyBounds) + 1]int
}

// healthWindow is the last hour of a converter, a slot per minute.
type healthWindow [healthMinutes]healthSlot

// HealthStats is the last hour of one side of a protocol a plugin provides.
type HealthStats struct {
	Calls, Failures int
	// P99Ms is the 99th percentile of the duration of the request calls
	// (parse, build) in milliseconds, as the upper bound of its bucket; 0
	// with no such call.
	P99Ms float64
}

func (h *Health) minute() int64 {
	if h.now != nil {
		return h.now().Unix() / 60
	}
	return time.Now().Unix() / 60
}

// note counts one call of p. took is the duration of a request call, 0 for
// a reply stream, whose length is the reply's.
func (h *Health) note(p Provider, failed bool, took time.Duration) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	k := healthKey{p.Plugin, p.Protocol, p.Side}
	w := h.by[k]
	if w == nil {
		if h.by == nil {
			h.by = map[healthKey]*healthWindow{}
		}
		w = &healthWindow{}
		h.by[k] = w
	}
	now := h.minute()
	s := &w[now%healthMinutes]
	if s.minute != now {
		*s = healthSlot{minute: now}
	}
	s.calls++
	if failed {
		s.failures++
	}
	if took > 0 {
		s.latency[latencyBucket(took)]++
	}
}

func latencyBucket(took time.Duration) int {
	ms := float64(took) / float64(time.Millisecond)
	for i, bound := range latencyBounds {
		if ms <= bound {
			return i
		}
	}
	return len(latencyBounds)
}

// Stats is the last hour of p.
func (h *Health) Stats(p Provider) HealthStats {
	if h == nil {
		return HealthStats{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	w := h.by[healthKey{p.Plugin, p.Protocol, p.Side}]
	if w == nil {
		return HealthStats{}
	}
	var out HealthStats
	var latency [len(latencyBounds) + 1]int
	timed, oldest := 0, h.minute()-healthMinutes
	for i := range w {
		s := &w[i]
		if s.minute <= oldest {
			continue
		}
		out.Calls, out.Failures = out.Calls+s.calls, out.Failures+s.failures
		for b, n := range s.latency {
			latency[b] += n
			timed += n
		}
	}
	out.P99Ms = percentile(latency[:], timed, 0.99)
	return out
}

// percentile is the upper bound of the bucket holding the q-th of total
// durations, 0 with none.
func percentile(latency []int, total int, q float64) float64 {
	if total == 0 {
		return 0
	}
	rank, seen := int(float64(total)*q+0.5), 0
	for b, n := range latency {
		if seen += n; seen >= max(rank, 1) {
			return latencyBounds[min(b, len(latencyBounds)-1)]
		}
	}
	return latencyBounds[len(latencyBounds)-1]
}
