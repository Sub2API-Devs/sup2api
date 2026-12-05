package usage

import (
	"io"
	"log/slog"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// reconcileService is a Service reconciling against gen.
func reconcileService(gen *recGen) *Service {
	s := &Service{rec: &reconciler{}}
	s.rec.Registry = recRegistry{gen: gen}
	s.rec.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return s
}

// vidRow is a reserved row of the vid plugin's type at a client endpoint.
func vidRow(endpoint string, metrics map[string]any) *reservedRowState {
	p := &pending{PluginKey: "vid", Platform: "vid", Protocol: "vid.gen", AccountType: "vid_key", UpstreamProtocol: "vid.gen", Metrics: metrics}
	return &reservedRowState{p: p, endpoint: endpoint}
}

func TestReconcilePreservesVideoSubmissionFacts(t *testing.T) {
	gen := reconcileGen(nil).(*recGen)
	gen.pf.Usage.Facts = map[string]manifest.UsageFact{
		"video_input": {Type: "boolean"}, "video_estimated": {Type: "boolean"}, "video_seconds": {Type: "number"},
	}
	row := vidRow("/vid/v1/gen", map[string]any{"video_input": true, "video_estimated": true, "video_seconds": 5.0})
	m := reconcileService(gen).reconciledFacts(&settleEntry{}, row, map[string]string{"video_estimated": "false", "video_seconds": "4"})
	if m["video_input"] != true || m["video_estimated"] != false || m["video_seconds"] != float64(4) {
		t.Fatalf("facts: %v", m)
	}
	if row.p.Metrics["video_estimated"] != true {
		t.Fatal("mutated reservation")
	}
}

// The facts of a reserved row are typed by the rules of the endpoint it
// went upstream on, not by the first endpoint of its protocol (CONTRACTS
// §156); a row whose endpoint the generation no longer has keeps the
// estimate's metrics.
func TestReconcileFactsFollowTheEndpoint(t *testing.T) {
	gen := reconcileGen(nil).(*recGen)
	gen.pf.Endpoints = append(gen.pf.Endpoints, manifest.Endpoint{ID: "edit", Method: "POST", Path: "/vid/v1/edit", Protocol: "vid.gen",
		Kind: "proxy", UsageSource: manifest.UsageSourcePlugin, Usage: &manifest.UsageRules{Facts: map[string]manifest.UsageFact{"edits": {Type: "number"}}}})
	s := reconcileService(gen)
	facts := map[string]string{"images": "2", "edits": "3"}
	if m := s.reconciledFacts(&settleEntry{}, vidRow("/vid/v1/edit", nil), facts); len(m) != 1 || m["edits"] != float64(3) {
		t.Fatalf("edit endpoint: %v", m)
	}
	if m := s.reconciledFacts(&settleEntry{}, vidRow("/vid/v1/gen", nil), facts); len(m) != 1 || m["images"] != float64(2) {
		t.Fatalf("generation endpoint: %v", m)
	}
	if m := s.reconciledFacts(&settleEntry{}, vidRow("/vid/v1/gone", nil), facts); m != nil {
		t.Fatalf("unknown endpoint: %v", m)
	}
}
