package usage

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// A request whose answer the account type's plugin wrote says so
// (answer_source) and keeps the trace of the upstream's answer in its
// anomalies (CONTRACTS §153): a trace, not an anomaly for the summary,
// that an operator reads and the request's owner does not. It changes
// nothing in what the record costs.
func TestAnswerTraceAndSource(t *testing.T) {
	f := newFixture(t)
	relayed, written := f.record("answer-relayed", true), f.record("answer-plugin", true)
	trace := core.AnswerTrace{Source: core.AnswerSourcePlugin, UpstreamStatus: 200, UpstreamBytes: 412,
		UpstreamSHA256: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", AnswerBytes: 388}
	written.Answer = &trace
	written.Conversion = &core.ConversionTrace{V: 1, Grade: "good", Hops: []string{"openai.chat", "anthropic.messages"},
		Inbound:  &core.ConverterProvider{Provider: core.ConverterCore},
		Outbound: &core.ConverterProvider{Provider: "qplug", Version: "1.0.0", ThirdParty: true}}
	f.svc.process(t.Context(), []*core.UsageRecord{relayed, written})

	rows := map[string]map[string]any{}
	for _, r := range f.get(f.user, "/usage", 200)["data"].([]any) {
		m := r.(map[string]any)
		rows[m["request_id"].(string)] = m
	}
	require.Equal(t, core.AnswerSourcePassthrough, rows["answer-relayed"]["answer_source"])
	require.Equal(t, core.AnswerSourcePlugin, rows["answer-plugin"]["answer_source"])
	require.Equal(t, rows["answer-relayed"]["total_cost"], rows["answer-plugin"]["total_cost"])
	conv := rows["answer-plugin"]["conversion"].(map[string]any)
	require.Equal(t, map[string]any{"provider": "core", "version": "", "third_party": false}, conv["inbound"])
	require.Equal(t, map[string]any{"provider": "qplug", "version": "1.0.0", "third_party": true}, conv["outbound"])

	id := f.scalar(`SELECT id::text FROM usage_logs WHERE request_id='answer-plugin'`)
	d := f.get(f.user, "/usage/"+id, 200)["data"].(map[string]any)
	require.Equal(t, core.AnswerSourcePlugin, d["answer_source"])
	var got core.AnswerTrace
	traceOf(t, d, core.AnomalyAnswer, &got)
	require.Equal(t, trace, got)

	sum := f.get(f.user, "/usage/summary?group_by=model&from=2026-09-01T00:00:00Z", 200)["data"].([]any)
	require.Len(t, sum, 1)
	require.Equal(t, float64(0), sum[0].(map[string]any)["anomalies"], "a trace is not an anomaly")

	self := f.get(f.user, "/me/usage/"+id, 200)["data"].(map[string]any)
	require.NotContains(t, self, "answer_source")
	require.NotContains(t, self, "anomalies")
	for _, r := range f.get(f.user, "/me/usage", 200)["data"].([]any) {
		require.NotContains(t, r, "answer_source")
	}
}
