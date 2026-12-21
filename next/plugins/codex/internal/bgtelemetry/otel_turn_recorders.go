package bgtelemetry

import (
	"maps"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
)

// RecordTurnMetrics records all non-disabled OTel metrics for one completed single-step turn.
func (s *OtelMinuteShard) RecordTurnMetrics(p persona.Persona, model string, isPrewarm bool, obs BridgeWireObservation, nowNano int64) {
	s.RecordTurnMetricsWithE2E(p, model, isPrewarm, obs, nil, nowNano)
}

// RecordTurnMetricsWithE2E records turn metrics using Persona's default session_source.
func (s *OtelMinuteShard) RecordTurnMetricsWithE2E(p persona.Persona, model string, isPrewarm bool, obs BridgeWireObservation, e2eOverrideMs *int64, nowNano int64) {
	totalTools := reportableObsToolTotal(obs)
	s.RecordTurnMetricsForSession(p, model, "", isPrewarm, obs, e2eOverrideMs, totalTools, nowNano)
}

// RecordTurnMetricsForSession records per-step sampling metrics and final turn completion histograms.
func (s *OtelMinuteShard) RecordTurnMetricsForSession(
	p persona.Persona, model, sessionSource string, isPrewarm bool, obs BridgeWireObservation,
	e2eOverrideMs *int64, totalTurnToolCalls int, nowNano int64,
) {
	failed := obs.IsUpstreamFailure()
	st := strings.ToLower(strings.TrimSpace(obs.CompletedStatus))
	isFinal := failed || st == "incomplete" || st == "interrupted" || !obs.HasPendingToolCalls
	emitTTFM := obs.TTFMMs != nil && *obs.TTFMMs > 0
	s.RecordTurnStepMetrics(p, model, sessionSource, isPrewarm, obs, true, true, emitTTFM, isFinal, e2eOverrideMs, totalTurnToolCalls, nowNano)
}

// RecordInterruptedTurnCompletion records final turn completion histograms and counters on superseded turns.
func (s *OtelMinuteShard) RecordInterruptedTurnCompletion(
	p persona.Persona, model, sessionSource string, e2eMs int64, totalTurnToolCalls int, nowNano int64,
) {
	baseTags := SessionMetricTagsWithSource(p, model, sessionSource)
	if e2eMs >= 0 {
		s.AddDurationMs("codex.turn.e2e_duration_ms", float64(e2eMs), baseTags, nowNano)
	}
	s.recordFinalTurnCompletionCounters(baseTags, totalTurnToolCalls, nowNano)
}

func (s *OtelMinuteShard) recordFinalTurnCompletionCounters(baseTags map[string]string, totalTurnToolCalls int, nowNano int64) {
	withTags := func(extra ...string) map[string]string {
		m := maps.Clone(baseTags)
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}
	s.AddHistogram("codex.turn.tool.call", float64(max(totalTurnToolCalls, 0)), withTags("tmp_mem_enabled", "false"), nowNano)
	s.AddCounter("codex.turn.network_proxy", 1, withTags("active", "false", "tmp_mem_enabled", "false"), nowNano)
	s.AddCounter("codex.turn.memory", 1, withTags(
		"read_allowed", "false", "feature_enabled", "false", "config_use_memories", "true", "has_citations", "false",
	), nowNano)
	s.AddCounterZeroAllowed("codex.turn.unified_exec.running_processes", 0, baseTags, nowNano)
}

// RecordStreamEvents records `codex.sse_event` or `codex.websocket.event` counters and pre-bucketed
// duration histograms, emitting success="true" for Counts AND success="false" for FailedCounts ([P1-4]).
func (s *OtelMinuteShard) RecordStreamEvents(
	baseTags map[string]string, isWS bool, se *StreamEventsObservation, fallbackKind, fallbackSuccess string, nowNano int64,
) {
	evMetric := "codex.sse_event"
	if isWS {
		evMetric = "codex.websocket.event"
	}
	withTags := func(kind, okStr string) map[string]string {
		m := maps.Clone(baseTags)
		m["kind"] = persona.SanitizeMetricTagValue(kind)
		m["success"] = okStr
		return m
	}
	if se == nil || (len(se.Counts) == 0 && len(se.FailedCounts) == 0) {
		if fallbackKind != "" {
			s.AddCounter(evMetric, 1, withTags(fallbackKind, fallbackSuccess), nowNano)
		}
		return
	}

	var domKind, domOK string
	var domCount uint64
	hasExplicitFailedMap := len(se.FailedCounts) > 0
	for _, kind := range sortedMapKeys(se.Counts) {
		cnt := se.Counts[kind]
		if cnt == 0 {
			continue
		}
		okStr := "true"
		if !hasExplicitFailedMap && (kind == "parse_error" || kind == "stream_error") {
			okStr = "false"
		}
		s.AddCounter(evMetric, int64(cnt), withTags(kind, okStr), nowNano)
		if cnt > domCount {
			domKind, domOK, domCount = kind, okStr, cnt
		}
	}
	for _, kind := range sortedMapKeys(se.FailedCounts) {
		cnt := se.FailedCounts[kind]
		if cnt == 0 {
			continue
		}
		s.AddCounter(evMetric, int64(cnt), withTags(kind, "false"), nowNano)
		if cnt > domCount {
			domKind, domOK, domCount = kind, "false", cnt
		}
	}
	if se.DurationCount > 0 && domKind != "" {
		s.addPrebucketedStreamDurationMs(evMetric+".duration_ms", se, withTags(domKind, domOK), nowNano)
	}
}

// RecordTurnStepMetrics records per-step transport/stream/pre-sampling metrics, first-only TTFT/TTFM,
// and final turn completion histograms and counters.
func (s *OtelMinuteShard) RecordTurnStepMetrics(
	p persona.Persona, model, sessionSource string, isPrewarm bool, obs BridgeWireObservation,
	isFirstSamplingStep, emitTTFT, emitTTFM, isFinalTurn bool,
	e2eOverrideMs *int64, totalTurnToolCalls int, nowNano int64,
) {
	baseTags := SessionMetricTagsWithSource(p, model, sessionSource)
	withTags := func(extra ...string) map[string]string {
		m := maps.Clone(baseTags)
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}

	failed := obs.IsUpstreamFailure()
	completedStatus := strings.ToLower(strings.TrimSpace(obs.CompletedStatus))
	isCompleted := !failed && completedStatus == "completed"
	isIncomplete := !failed && completedStatus == "incomplete"

	var evKind, evSuccess string
	switch {
	case failed:
		evKind, evSuccess = "response.failed", "false"
	case isIncomplete:
		evKind, evSuccess = "response.incomplete", "true"
	case isCompleted:
		evKind, evSuccess = "response.completed", "true"
	}

	isWS := strings.EqualFold(obs.Transport, "ws")
	if isWS {
		s.recordWSTransportMetrics(withTags, obs, failed, nowNano)
	}
	s.RecordStreamEvents(baseTags, isWS, obs.StreamEvents, evKind, evSuccess, nowNano)

	if !isPrewarm && !strings.EqualFold(obs.RequestKind, "prewarm") {
		preMs := 0.0
		if obs.PreSamplingMs != nil && *obs.PreSamplingMs >= 0 {
			preMs = float64(*obs.PreSamplingMs)
		}
		firstReqStr := "false"
		if isFirstSamplingStep {
			firstReqStr = "true"
		}
		s.AddDurationMs("codex.turn.pre_sampling.duration_ms", preMs, withTags("is_first_sampling_request", firstReqStr), nowNano)
		if emitTTFT && obs.TTFTMs != nil && *obs.TTFTMs >= 0 {
			s.AddDurationMs("codex.turn.ttft.duration_ms", float64(*obs.TTFTMs), baseTags, nowNano)
		}
		if emitTTFM && obs.TTFMMs != nil && *obs.TTFMMs > 0 {
			s.AddDurationMs("codex.turn.ttfm.duration_ms", float64(*obs.TTFMMs), baseTags, nowNano)
		}
		if isCompleted {
			s.AddCounter("codex.responses.reasoning_replay", 1, withTags("report", "unavailable"), nowNano)
		}
		if isFinalTurn {
			e2ePtr := obs.DurationMs
			if e2eOverrideMs != nil {
				e2ePtr = e2eOverrideMs
			}
			if e2ePtr != nil && *e2ePtr >= 0 {
				s.AddDurationMs("codex.turn.e2e_duration_ms", float64(*e2ePtr), baseTags, nowNano)
			}
			s.recordFinalTurnCompletionCounters(baseTags, totalTurnToolCalls, nowNano)
		}
	}
	s.recordWSTimingHistograms(baseTags, obs.WSTiming, nowNano)
}

func (s *OtelMinuteShard) recordWSTransportMetrics(
	withTags func(extra ...string) map[string]string, obs BridgeWireObservation, failed bool, nowNano int64,
) {
	if obs.ConnectMs != nil && *obs.ConnectMs >= 0 {
		connOK := "true"
		if obs.Status != http.StatusSwitchingProtocols && (obs.Status < 200 || obs.Status >= 300) {
			connOK = "false"
		}
		connTags := withTags("success", connOK, "reauth", "false")
		s.AddCounter("codex.websocket.connect", 1, connTags, nowNano)
		s.AddDurationMs("codex.websocket.connect.duration_ms", float64(*obs.ConnectMs), connTags, nowNano)
	}
	reqOK := "true"
	if failed {
		reqOK = "false"
	}
	reqTags := withTags("success", reqOK)
	s.AddCounter("codex.websocket.request", 1, reqTags, nowNano)
	if obs.DurationMs != nil && *obs.DurationMs >= 0 {
		s.AddDurationMs("codex.websocket.request.duration_ms", float64(*obs.DurationMs), reqTags, nowNano)
	}
}

func (s *OtelMinuteShard) recordWSTimingHistograms(baseTags map[string]string, wt *WSTimingObservation, nowNano int64) {
	if wt == nil {
		return
	}
	if wt.OverheadMs != nil {
		s.AddDurationMs("codex.responses_api_overhead.duration_ms", *wt.OverheadMs, baseTags, nowNano)
	}
	if wt.InferenceMs != nil {
		s.AddDurationMs("codex.responses_api_inference_time.duration_ms", *wt.InferenceMs, baseTags, nowNano)
	}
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
