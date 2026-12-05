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
// may have several endpoints, each with its own rules. When the current
// generation cannot say which endpoint that was (the row's account type or
// client endpoint is gone) the rules are those of the first endpoint of
// the upstream protocol on its platform (protocolTarget), so the facts the
// plugin reported are still typed. false when the protocol is gone too.
func (s *Service) usageRulesFor(row *reservedRowState) (manifest.UsageRules, bool) {
	gen := s.rec.Registry.Current()
	if gen == nil || row.p.UpstreamProtocol == "" {
		return manifest.UsageRules{}, false
	}
	t, ok := upstreamTarget(gen, row)
	if !ok {
		t, ok = protocolTarget(gen, row.p)
	}
	if !ok {
		return manifest.UsageRules{}, false
	}
	return usagerules.For(t.Platform, &t.Endpoint, t.Definition, row.p.UpstreamProtocol), true
}

// upstreamTarget is the upstream endpoint of a reserved row: the one
// core.UpstreamEndpoint picks for its account type, client endpoint (its
// platform's endpoint of the row's path and protocol), stream mode and
// upstream protocol.
func upstreamTarget(gen core.Generation, row *reservedRowState) (core.EndpointTarget, bool) {
	p := row.p
	bt, typed := gen.AccountType(p.PluginKey, p.AccountType)
	pb, platformed := gen.Platform(p.Platform)
	if !typed || !platformed {
		return core.EndpointTarget{}, false
	}
	eps := pb.Platform.Endpoints
	i := slices.IndexFunc(eps, func(e manifest.Endpoint) bool { return e.Path == row.endpoint && e.Protocol == p.Protocol })
	if i < 0 {
		return core.EndpointTarget{}, false
	}
	r := core.ClientRequest{Platform: &pb.Platform, Endpoint: eps[i], Stream: row.stream}
	return core.UpstreamEndpoint(gen, bt, r, p.UpstreamProtocol)
}

// protocolTarget is the first endpoint of p's upstream protocol on the
// platform owning it, with the account type's entry for that platform when
// the type still has one (a zero entry overrides nothing): the endpoint
// usageRulesFor falls back on.
func protocolTarget(gen core.Generation, p *pending) (core.EndpointTarget, bool) {
	pb, ok := gen.PlatformForProtocol(p.UpstreamProtocol)
	if !ok {
		return core.EndpointTarget{}, false
	}
	i := slices.IndexFunc(pb.Platform.Endpoints, func(e manifest.Endpoint) bool { return e.Protocol == p.UpstreamProtocol })
	if i < 0 {
		return core.EndpointTarget{}, false
	}
	t := core.EndpointTarget{Definition: &pb.Platform, Endpoint: pb.Platform.Endpoints[i]}
	if bt, ok := gen.AccountType(p.PluginKey, p.AccountType); ok {
		t.Platform, _ = bt.Supports(pb.Platform.ID)
	}
	return t, true
}
