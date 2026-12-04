package converters

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// The converters in effect on this node (design #25 §C.3 and §D.3): the
// core's and those the running plugins serve (ConverterService), under the
// administrators' choices. The registry is bound again whenever the
// plugins of the node change (a generation) or the choices do, so the
// gateway and the account module, which both ask here, always agree.
//
// A plugin's converters take part once its process serves them; whether one
// is in effect is decided as everywhere else (convert.Select). On a node
// that does not serve the converter of an enabled plugin an administrator
// chose (it has not loaded the plugin, its process died, the plugin gave
// the side twice, or speaks another IR), the owner provides meanwhile, and the administrators are told once the node has
// been without it for absentGrace (checkAbsent).

// ReasonIRVersion: the plugin's SDK speaks another major version of the IR
// than the core, so its converters cannot be called (design #25 §I.1).
const ReasonIRVersion = "ir_version_mismatch"

// live is what this node converts with.
type live struct {
	registry *convert.Registry
	// refused are the plugins whose converters cannot be called here, with
	// the reason.
	refused map[string]string
	// active are the plugin converters in effect, for the health check.
	active []convert.Provider
}

// absence is an enabled plugin's chosen converter this node does not
// serve.
type absence struct {
	plugin string
	// why is the convert.Fallback* of the side.
	why string
	// since is when the node was first bound without it, told when the
	// administrators were last told.
	since, told time.Time
}

// absentGrace is how long a node may be without a chosen converter before
// the administrators are told: a node that starts, and a plugin that is
// being enabled, load it within that.
const absentGrace = 2 * time.Minute

var (
	_ convert.Source          = (*Service)(nil)
	_ core.ProtocolConverters = (*Service)(nil)
)

// Registry implements convert.Source: the converters in effect on this
// node now. It is never nil.
func (s *Service) Registry() *convert.Registry { return s.live.Load().registry }

// Conversion implements core.ProtocolConverters with the converters in
// effect now.
func (s *Service) Conversion(clientProtocol, upstreamProtocol string) (core.Conversion, bool) {
	return s.Registry().Conversion(clientProtocol, upstreamProtocol)
}

// refused is why the converters of a running plugin cannot be called on
// this node, "" when they can.
func (s *Service) refused(plugin string) string { return s.live.Load().refused[plugin] }

// rebind binds the converters of generation g under the choices this node
// holds. Converters that cannot be bound leave the registry as it was: a
// conversion that works is not taken away for one that does not.
func (s *Service) rebind(g core.Generation) {
	s.bindMu.Lock()
	defer s.bindMu.Unlock()
	next := &live{refused: map[string]string{}}
	units := s.remoteUnits(g, next.refused)
	reg, sides, err := s.Bind(units, next.refused)
	if err != nil {
		slog.Error("converters: bind the converters of the plugins", "err", err)
		return
	}
	next.registry = reg
	absent := map[string]absence{}
	for _, st := range sides {
		if st.Fallback != "" && st.Fallback != convert.FallbackNotEnabled {
			a := s.absent[st.Protocol]
			if a.plugin != st.Chosen || a.why != st.Fallback {
				a = absence{plugin: st.Chosen, why: st.Fallback, since: time.Now()}
			}
			absent[st.Protocol] = a
		}
		for _, c := range st.Candidates {
			if c.State != convert.StateInactive && c.Plugin != convert.ProviderCore {
				next.active = append(next.active, c.Provider)
			}
		}
	}
	s.absent = absent
	s.live.Store(next)
}

// rebindCurrent is rebind for the generation in effect.
func (s *Service) rebindCurrent() {
	if s.d.Registry != nil {
		s.rebind(s.d.Registry.Current())
	}
}

// remoteUnits are the converters the plugins of g serve, as units. A
// plugin that does not speak the core's IR is left out and noted in
// refused.
func (s *Service) remoteUnits(g core.Generation, refused map[string]string) []convert.Unit {
	source, ok := g.(core.ConverterGeneration)
	if !ok {
		return nil
	}
	var units []convert.Unit
	for _, b := range source.ConverterProviders() {
		version, err := irwire.Negotiate(irwire.Version, b.IRVersion)
		if err != nil {
			slog.Warn("converters: the plugin's converters are not in effect", "plugin", b.Plugin.Key, "reason", ReasonIRVersion,
				"ir_version", b.IRVersion, "core_ir_version", irwire.Version)
			refused[b.Plugin.Key] = ReasonIRVersion
			continue
		}
		for _, c := range b.Converters {
			units = append(units, convert.Remote(convert.RemoteConfig{
				Client: b.Client, Plugin: b.Plugin.Key, Version: b.Plugin.Version, Converter: c, IRVersion: version, Health: &s.calls, CallTimeout: s.callTimeout,
			}))
		}
	}
	return units
}

// ConverterHealth implements Health with what this node counted.
func (s *Service) ConverterHealth(p convert.Provider) HealthView {
	st := s.calls.Stats(p)
	return HealthView{Failures: st.Failures, Calls: st.Calls, P99Ms: st.P99Ms}
}

// checkHealth reads the database again (a node that missed a message on
// the bus catches up here), tells the administrators about the plugin
// converters in effect that keep failing on this node (NoteUnhealthy: once
// a day each) and about the chosen converters this node is without
// (checkAbsent), and returns how many of both there are.
func (s *Service) checkHealth(ctx context.Context) (unhealthy int) {
	if err := s.Refresh(ctx); err != nil {
		slog.WarnContext(ctx, "converters: read the choices", "err", err)
	}
	for _, p := range s.live.Load().active {
		st := s.calls.Stats(p)
		if s.NoteUnhealthy(ctx, p, st.Failures, st.Calls) {
			unhealthy++
		}
	}
	return unhealthy + s.checkAbsent(ctx, time.Now())
}

// checkAbsent tells the administrators about the converters of enabled
// plugins an administrator chose that this node has been without for
// absentGrace at now (NoteAbsent), once in unhealthyEvery for a protocol and reason,
// and returns how many there are.
func (s *Service) checkAbsent(ctx context.Context, now time.Time) (n int) {
	s.bindMu.Lock()
	var due []string
	for protocol, a := range s.absent {
		if now.Sub(a.since) < absentGrace {
			continue
		}
		n++
		if a.told.IsZero() || now.Sub(a.told) >= unhealthyEvery*time.Second {
			a.told = now
			s.absent[protocol] = a
			due = append(due, protocol)
		}
	}
	absent := maps.Clone(s.absent)
	s.bindMu.Unlock()
	slices.Sort(due)
	for _, protocol := range due {
		s.NoteAbsent(ctx, protocol, absent[protocol].plugin, absent[protocol].why)
	}
	return n
}
