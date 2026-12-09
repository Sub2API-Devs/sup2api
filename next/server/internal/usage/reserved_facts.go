package usage

import (
	"maps"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/usagerules"
)

// reconciledFacts types the facts the plugin reported for the real usage
// against the same manifest declarations the gateway checks a live report
// against (CONTRACTS §25.3): only declared keys survive, and only values that
// fit the declared type. Returns nil when nothing could be resolved, in which
// case the estimate's metrics stand.
func (s *Service) reconciledFacts(e *settleEntry, row *reservedRowState, facts map[string]string) map[string]any {
	if len(facts) == 0 {
		return nil
	}
	rules, ok := s.usageRulesFor(row)
	if !ok {
		s.rec.log.Warn("reconcile: cannot resolve the usage facts of this endpoint, keeping the estimate's metrics",
			"entry", e.id, "endpoint", row.endpoint, "protocol", row.p.UpstreamProtocol)
		return nil
	}
	// A poll often reports only changed facts. Keep request-time facts (such
	// as video input) when upstream does not echo them in its final response.
	out := make(map[string]any, len(row.p.Metrics)+len(facts))
	maps.Copy(out, row.p.Metrics)
	for key, raw := range facts {
		if v, ok := s.typedFact(e, rules, key, raw); ok {
			out[key] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// typedFact is the reported fact key of value raw as its declaration in
// rules types it; false (logged) for an undeclared fact or one that does
// not fit its type, which is dropped.
func (s *Service) typedFact(e *settleEntry, rules manifest.UsageRules, key, raw string) (any, bool) {
	f, ok := rules.Facts[key]
	if !ok {
		s.rec.log.Warn("reconcile: plugin reported an undeclared usage fact, dropped",
			"entry", e.id, "plugin", e.pluginKey, "fact", key)
		return nil, false
	}
	v, ok := usagerules.Fact(f, raw)
	if !ok {
		s.rec.log.Warn("reconcile: plugin reported a usage fact that does not fit its declared type, dropped",
			"entry", e.id, "plugin", e.pluginKey, "fact", key, "type", f.Type)
	}
	return v, ok
}

// usageRulesFor resolves the usage rules of the endpoint a reserved row
// went upstream on, as the gateway's route of the request did
// (usagerules.For of core.UpstreamEndpoint, CONTRACTS §156): one protocol
// may have several endpoints, each with its own rules. When the row's
// account type is still there but the current generation cannot say which
// endpoint that was (its client endpoint is gone), the rules are those of
// the first endpoint of the upstream protocol on its platform, with the
// type's entry for that platform (protocolTarget), so the facts the plugin
// reported are still typed. false when the type or the protocol is gone.
func (s *Service) usageRulesFor(row *reservedRowState) (manifest.UsageRules, bool) {
	gen := s.rec.Registry.Current()
	if gen == nil || row.p.UpstreamProtocol == "" {
		return manifest.UsageRules{}, false
	}
	bt, ok := gen.AccountType(row.p.PluginKey, row.p.AccountType)
	if !ok {
		return manifest.UsageRules{}, false
	}
	t, ok := upstreamTarget(gen, bt, row)
	if !ok {
		t, ok = protocolTarget(gen, bt, row.p.UpstreamProtocol)
	}
	if !ok {
		return manifest.UsageRules{}, false
	}
	return usagerules.For(t.Platform, &t.Endpoint, t.Definition, row.p.UpstreamProtocol), true
}

// upstreamTarget is the upstream endpoint of a reserved row of account
// type bt: the one core.UpstreamEndpoint picks for its client endpoint (its
// platform's endpoint of the row's path and protocol), stream mode and
// upstream protocol.
func upstreamTarget(gen core.Generation, bt core.AccountTypeBinding, row *reservedRowState) (core.EndpointTarget, bool) {
	pb, ok := gen.Platform(row.p.Platform)
	if !ok {
		return core.EndpointTarget{}, false
	}
	eps := pb.Platform.Endpoints
	i := slices.IndexFunc(eps, func(e manifest.Endpoint) bool { return e.Path == row.endpoint && e.Protocol == row.p.Protocol })
	if i < 0 {
		return core.EndpointTarget{}, false
	}
	r := core.ClientRequest{Platform: &pb.Platform, Endpoint: eps[i], Stream: row.stream}
	return core.UpstreamEndpoint(gen, bt, r, row.p.UpstreamProtocol)
}

// protocolTarget is the first endpoint of upstream on the platform owning
// it, with account type bt's entry for that platform (a zero entry, when
// the type has none, overrides nothing): the endpoint usageRulesFor falls
// back on.
func protocolTarget(gen core.Generation, bt core.AccountTypeBinding, upstream string) (core.EndpointTarget, bool) {
	pb, ok := gen.PlatformForProtocol(upstream)
	if !ok {
		return core.EndpointTarget{}, false
	}
	i := slices.IndexFunc(pb.Platform.Endpoints, func(e manifest.Endpoint) bool { return e.Protocol == upstream })
	if i < 0 {
		return core.EndpointTarget{}, false
	}
	ap, _ := bt.Supports(pb.Platform.ID)
	return core.EndpointTarget{Platform: ap, Definition: &pb.Platform, Endpoint: pb.Platform.Endpoints[i]}, true
}
