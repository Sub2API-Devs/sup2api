package moderation

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// What the tests share: records, requests and flows.

// traceOf decodes the trace of a listed record.
func traceOf(t *testing.T, ev EventListItem) Trace {
	t.Helper()
	var tr Trace
	if err := json.Unmarshal(ev.Trace, &tr); err != nil {
		t.Fatalf("trace %s: %v", ev.Trace, err)
	}
	return tr
}

// recordOf waits for the record of a request id.
func recordOf(t *testing.T, h *pluginsdktest.Harness, rid string) EventListItem {
	t.Helper()
	return waitEvents(t, h, map[string]string{"request_id": rid}, 1)[0]
}

// queuedNote is the note of a request queued for post moderation.
const queuedNote = notePrefix + "queued"

// protoAnthropic is the client protocol of conversation bodies.
const protoAnthropic = "anthropic.messages"

// openAIFlow sets up the flow most tests run: one OpenAI auditor on the
// upstream base, bound to group 9.
func openAIFlow(t *testing.T, h *pluginsdktest.Harness, base string) int64 {
	t.Helper()
	return setupFlow(t, h, base, []int64{9}, CombineAny, []string{AuditorOpenAI})
}

// conversation is an anthropic.messages request body of turns, user and
// assistant by turns, the first a user's.
func conversation(turns ...string) string {
	msgs := make([]string, len(turns))
	for i, t := range turns {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs[i] = fmt.Sprintf(`{"role":%q,"content":%q}`, role, t)
	}
	return `{"messages":[` + strings.Join(msgs, ",") + `]}`
}

// queuedJob is the job of req as the hook queues it under post timing: a
// test runs it later with runPost, when the worker would.
func queuedJob(t *testing.T, p *Plugin, flow int64, req *pluginv1.GatewayRequestHookRequest) *moderation {
	t.Helper()
	snap := p.snap.Load()
	m, early := p.admit(p.cfg.Load(), req, snap, snap.flows[flow], flowMatch{binding: binding{mode: BindingPost, sampleRate: 100}}, requestModel(req))
	if early != nil || m == nil || m.timing != TimingPost {
		t.Fatalf("admit = %+v, %+v", m, early)
	}
	m.queued = p.now()
	return m
}

// jevWithoutImages switches the images of every Jev auditor off.
func jevWithoutImages(t *testing.T, h *pluginsdktest.Harness) {
	t.Helper()
	for _, a := range decodeData[[]AuditorView](t, h.Do("GET", "/auditors", nil, nil)) {
		if a.Type == AuditorTypeSafe {
			decodeData[AuditorView](t, h.Do("PUT", fmt.Sprintf("/auditors/%d", a.ID), nil, map[string]any{"name": a.Name, "type": a.Type,
				"channel_id": a.ChannelID, "config": map[string]any{"review_images": false}}))
		}
	}
}

// imageMod is an upstream for both auditor types: the moderation API finds
// every image violating (and no text), Jev finds nothing; it counts the Jev
// calls that came with an image, and all calls.
func imageMod(t *testing.T) (base string, jevImages, calls *atomic.Int64) {
	jevImages, calls = new(atomic.Int64), new(atomic.Int64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/moderations" {
			scores := map[string]float64{}
			for _, c := range OpenAICategories {
				scores[c] = 0.01
			}
			if strings.Contains(string(body), "image_url") {
				scores["sexual"] = 0.99
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "omni-mock", "results": []any{map[string]any{"category_scores": scores}}})
			return
		}
		var req struct {
			Questions map[string]json.RawMessage `json:"questions"`
			Assets    map[string]json.RawMessage `json:"assets"`
		}
		_ = json.Unmarshal(body, &req)
		if len(req.Assets) > 0 {
			jevImages.Add(1)
		}
		answers := map[string]any{}
		for c := range req.Questions {
			answers[c] = map[string]any{"type": "noul", "noul": 0.01}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-mock", "answers": answers, "usage": map[string]int{"input_tokens": 10}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL, jevImages, calls
}
