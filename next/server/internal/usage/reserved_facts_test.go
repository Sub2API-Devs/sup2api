package usage

import (
	"io"
	"log/slog"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// AccountType is the plugin's one type, serving its platform.
func (g *recGen) AccountType(plugin, id string) (core.AccountTypeBinding, bool) {
	t := manifest.AccountType{ID: id, Platforms: []manifest.AccountPlatform{{Platform: g.pf.ID}}}
	return core.AccountTypeBinding{Plugin: g.info, Type: t, Client: g.client}, plugin == g.info.Key
}

// overridingGen is a recGen whose type overrides the usage rules of its
// platform's protocols.
type overridingGen struct {
	*recGen
	usage map[string]manifest.UsageRules
}

func (g overridingGen) AccountType(plugin, id string) (core.AccountTypeBinding, bool) {
	b, ok := g.recGen.AccountType(plugin, id)
	b.Type.Platforms[0].Usage = g.usage
	return b, ok
}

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

// vidEditGen is reconcileGen whose vid.gen protocol has a second endpoint,
// edit, declaring a fact of its own.
func vidEditGen() *recGen {
	gen := reconcileGen(nil).(*recGen)
	gen.pf.Endpoints = append(gen.pf.Endpoints, manifest.Endpoint{ID: "edit", Method: "POST", Path: "/vid/v1/edit", Protocol: "vid.gen",
		Kind: "proxy", UsageSource: manifest.UsageSourcePlugin, Usage: &manifest.UsageRules{Facts: map[string]manifest.UsageFact{"edits": {Type: "number"}}}})
	return gen
}

// The facts of a reserved row are typed by the rules of the endpoint it
// went upstream on, not by the first endpoint of its protocol (CONTRACTS
// §156).
func TestReconcileFactsFollowTheEndpoint(t *testing.T) {
	s := reconcileService(vidEditGen())
	facts := map[string]string{"images": "2", "edits": "3"}
	if m := s.reconciledFacts(&settleEntry{}, vidRow("/vid/v1/edit", nil), facts); len(m) != 1 || m["edits"] != float64(3) {
		t.Fatalf("edit endpoint: %v", m)
	}
	if m := s.reconciledFacts(&settleEntry{}, vidRow("/vid/v1/gen", nil), facts); len(m) != 1 || m["images"] != float64(2) {
		t.Fatalf("generation endpoint: %v", m)
	}
}

// When the row's account type is still there but its client endpoint is
// gone, the facts are typed by the first endpoint of its upstream
// protocol with the type's entry for its platform (its usage override
// wins), not dropped; a row whose account type or protocol is gone keeps
// the estimate's metrics.
func TestReconcileFactsFallBackToTheProtocol(t *testing.T) {
	gen := vidEditGen()
	s := reconcileService(gen)
	facts := map[string]string{"images": "2", "edits": "3", "frames": "5"}
	if m := s.reconciledFacts(&settleEntry{}, vidRow("/vid/v1/gone", nil), facts); len(m) != 1 || m["images"] != float64(2) {
		t.Fatalf("unknown endpoint: %v", m)
	}
	frames := map[string]manifest.UsageRules{"vid.gen": {Facts: map[string]manifest.UsageFact{"frames": {Type: "number"}}}}
	overriding := reconcileService(gen)
	overriding.rec.Registry = recRegistry{gen: overridingGen{gen, frames}}
	if m := overriding.reconciledFacts(&settleEntry{}, vidRow("/vid/v1/gone", nil), facts); len(m) != 1 || m["frames"] != float64(5) {
		t.Fatalf("type's override: %v", m)
	}
	row := vidRow("/vid/v1/edit", nil)
	row.p.PluginKey = "gone"
	if m := s.reconciledFacts(&settleEntry{}, row, facts); m != nil {
		t.Fatalf("unknown type: %v", m)
	}
	row = vidRow("/vid/v1/edit", nil)
	row.p.UpstreamProtocol = "vid.gone"
	if m := s.reconciledFacts(&settleEntry{}, row, facts); m != nil {
		t.Fatalf("unknown protocol: %v", m)
	}
}
