package convert

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// PairInfo describes one protocol pair a Registry can convert.
type PairInfo struct {
	From, To string
	Grade    Grade
	Hops     []string
}

type pair struct{ from, to string }

// side is one side of a protocol in a registry.
type side[T any] struct {
	impl T
	Provider
	api  string
	task canon.Task
	// caps are what an inbound side needs, what an outbound side offers.
	caps []string
}

// pairs reports whether an inbound side converts to an outbound side: the
// same task, every capability the inbound side needs offered, and not two
// protocols of one API.
func pairs(in side[Inbound], out side[Outbound]) bool {
	return in.api != out.api && in.task == out.task && !slices.ContainsFunc(in.caps, func(c string) bool { return !slices.Contains(out.caps, c) })
}

// Registry holds the two sides of every protocol that converts, and the
// transition converters. A client protocol with an inbound side converts
// to an upstream protocol with an outbound side of the same task offering
// what the inbound side needs (Unit.Task, Needs, Offers), whoever provides
// either;
// a transition converter serves its own pair in their place. A Registry
// does not change once built. The zero value and a nil *Registry are empty
// registries. Registry implements core.ProtocolConverters.
type Registry struct {
	in    map[string]side[Inbound]
	out   map[string]side[Outbound]
	pairs map[pair]Converter // every pair, assembled or legacy
}

var _ core.ProtocolConverters = (*Registry)(nil)

// Source gives the registry in effect: a *Registry itself, which never
// changes, or whoever binds the plugins' converters and the administrators'
// choices again as they change.
type Source interface {
	// Registry is never nil.
	Registry() *Registry
}

// Registry implements Source: r itself.
func (r *Registry) Registry() *Registry { return r }

// ErrDuplicate is returned when a side of a protocol, or the transition
// converter of a pair, is given twice.
var ErrDuplicate = errors.New("convert: converter already registered")

// NewRegistry returns the registry of units. It panics on an invalid or
// duplicate unit: the units of the core are a programming error away.
func NewRegistry(units ...Unit) *Registry {
	r, err := newRegistry(units)
	if err != nil {
		panic(err)
	}
	return r
}

// Legacy returns transition converters as units.
func Legacy(cs ...Converter) []Unit {
	out := make([]Unit, len(cs))
	for i, c := range cs {
		out[i] = Unit{Legacy: c}
	}
	return out
}

// Default returns a new registry of the built-in units (builtinUnits).
func Default() *Registry { return NewRegistry(builtinUnits()...) }

// Builtin returns the built-in units: what the core gives a Selection.
func Builtin() []Unit { return builtinUnits() }

func newRegistry(units []Unit) (*Registry, error) {
	r := &Registry{in: map[string]side[Inbound]{}, out: map[string]side[Outbound]{}, pairs: map[pair]Converter{}}
	for _, u := range units {
		add := r.addSides
		if u.Legacy != nil {
			add = r.addLegacy
		}
		if err := add(u); err != nil {
			return nil, err
		}
	}
	for from, in := range r.in {
		for to, out := range r.out {
			k := pair{from, to}
			if _, legacy := r.pairs[k]; legacy || !pairs(in, out) {
				continue
			}
			r.pairs[k] = &pairConverter{from: from, to: to, grade: pairGrade(in.Provider, out.Provider), in: in.impl, out: out.impl}
		}
	}
	r.addFormPairs()
	return r, nil
}

// addLegacy adds a transition converter. From and To must be non-empty and
// different, and Grade one a converter may report.
func (r *Registry) addLegacy(u Unit) error {
	c := u.Legacy
	from, to := c.From(), c.To()
	switch {
	case u.Protocol != "" || u.Inbound != nil || u.Outbound != nil:
		return fmt.Errorf("convert: transition converter %s -> %s comes with sides of %q", from, to, u.Protocol)
	case from == "" || to == "" || from == to:
		return fmt.Errorf("convert: invalid converter %q -> %q", from, to)
	case !c.Grade().converted():
		return fmt.Errorf("convert: converter %s -> %s has grade %s", from, to, c.Grade())
	}
	k := pair{from, to}
	if _, ok := r.pairs[k]; ok {
		return fmt.Errorf("%w: %s -> %s", ErrDuplicate, from, to)
	}
	r.pairs[k] = c
	return nil
}

// addSides adds the sides of a protocol.
func (r *Registry) addSides(u Unit) error {
	if u.Protocol == "" || u.Inbound == nil && u.Outbound == nil {
		return fmt.Errorf("convert: unit of protocol %q has no side", u.Protocol)
	}
	// A unit naming neither is the core's own. One a plugin provides keeps
	// its owner as given: empty when nobody declares the protocol (Select).
	owner := u.Owner
	if owner == "" && u.Plugin == "" {
		owner = ProviderCore
	}
	p := Provider{
		Protocol: u.Protocol, Owner: owner, Plugin: cmp.Or(u.Plugin, ProviderCore),
		Version: u.Version, Grade: min(max(u.Grade, GradeGood), GradeFair),
	}
	api := cmp.Or(u.API, u.Protocol)
	if u.Inbound != nil {
		if _, ok := r.in[u.Protocol]; ok {
			return fmt.Errorf("%w: %s inbound", ErrDuplicate, u.Protocol)
		}
		p.Side = SideInbound
		r.in[u.Protocol] = side[Inbound]{u.Inbound, p, api, u.Task, u.Needs}
	}
	if u.Outbound != nil {
		if _, ok := r.out[u.Protocol]; ok {
			return fmt.Errorf("%w: %s outbound", ErrDuplicate, u.Protocol)
		}
		p.Side = SideOutbound
		r.out[u.Protocol] = side[Outbound]{u.Outbound, p, api, u.Task, u.Offers}
	}
	return nil
}

// pairGrade is the grade of converting between two sides: the worse of
// theirs, and no better than fair across two platforms (CONVERT-MATRIX
// §5.2).
func pairGrade(in, out Provider) Grade {
	g := max(in.Grade, out.Grade)
	if canon.PlatformOf(in.Protocol) != canon.PlatformOf(out.Protocol) {
		g = max(g, GradeFair)
	}
	return g
}

// Inbound returns the inbound side of a protocol and who provides it.
func (r *Registry) Inbound(protocol string) (Inbound, Provider, bool) {
	if r == nil {
		return nil, Provider{}, false
	}
	s, ok := r.in[protocol]
	return s.impl, s.Provider, ok
}

// Outbound returns the outbound side of a protocol and who provides it.
func (r *Registry) Outbound(protocol string) (Outbound, Provider, bool) {
	if r == nil {
		return nil, Provider{}, false
	}
	s, ok := r.out[protocol]
	return s.impl, s.Provider, ok
}

// Providers lists who provides each side of each protocol, sorted by
// protocol, inbound first.
func (r *Registry) Providers() []Provider {
	if r == nil {
		return nil
	}
	out := make([]Provider, 0, len(r.in)+len(r.out))
	for _, s := range r.in {
		out = append(out, s.Provider)
	}
	for _, s := range r.out {
		out = append(out, s.Provider)
	}
	slices.SortFunc(out, func(a, b Provider) int {
		return cmp.Or(cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.Side, b.Side))
	})
	return out
}

// Resolve returns the converter serving a clientProtocol endpoint with an
// upstreamProtocol account: the pair's transition converter, else the two
// sides as one, else the form conversion of two protocols of one API
// (formConverter). Identical protocols need no converter and report false.
func (r *Registry) Resolve(clientProtocol, upstreamProtocol string) (Converter, bool) {
	if r == nil {
		return nil, false
	}
	c, ok := r.pairs[pair{clientProtocol, upstreamProtocol}]
	return c, ok
}

// CanConvert reports whether Resolve finds a converter.
func (r *Registry) CanConvert(clientProtocol, upstreamProtocol string) bool {
	_, ok := r.Resolve(clientProtocol, upstreamProtocol)
	return ok
}

// Conversion implements core.ProtocolConverters.
func (r *Registry) Conversion(clientProtocol, upstreamProtocol string) (core.Conversion, bool) {
	c, ok := r.Resolve(clientProtocol, upstreamProtocol)
	if !ok {
		return core.Conversion{}, false
	}
	out := core.Conversion{Rank: int(c.Grade()), Grade: c.Grade().String(), Hops: Hops(c)}
	if l, ok := c.(lossless); ok && l.Lossless() {
		// A converter that loses nothing (the transport passthrough of a
		// WebSocket turn) serves a type before any conversion of its grade.
		out.Rank = 0
	}
	out.Inbound, out.Outbound, out.Legacy = r.ProvidersOf(c)
	out.Form = IsForm(c)
	if req, ok := c.(OptionRequirer); ok {
		out.Requires = req.Requires()
	}
	if out.Inbound == coreProvider && out.Outbound == coreProvider {
		out.LossyHints = lossyHints(clientProtocol, upstreamProtocol)
	}
	return out, true
}

// ProvidersOf are who provides the two sides of c, a converter the registry
// resolved: the client protocol's inbound side and the upstream protocol's
// outbound side. legacy: a transition converter of the core serves the pair
// in place of the two sides. A form conversion is the core's, and no
// transition converter (CONTRACTS §155).
func (r *Registry) ProvidersOf(c Converter) (inbound, outbound core.ConverterProvider, legacy bool) {
	if IsForm(c) {
		return coreProvider, coreProvider, false
	}
	if _, assembled := c.(*pairConverter); !assembled {
		return coreProvider, coreProvider, true
	}
	return r.in[c.From()].ref(), r.out[c.To()].ref(), false
}

// coreProvider is the core providing a side of a protocol it owns.
var coreProvider = core.ConverterProvider{Provider: ProviderCore}

// ref is the side's provider as a core.Conversion names it.
func (s side[T]) ref() core.ConverterProvider {
	return core.ConverterProvider{Provider: s.Plugin, Version: s.Version, ThirdParty: s.Plugin != s.Owner}
}

// Pairs lists the convertible pairs, sorted by From then To.
func (r *Registry) Pairs() []PairInfo {
	if r == nil {
		return nil
	}
	out := make([]PairInfo, 0, len(r.pairs))
	for _, c := range r.pairs {
		out = append(out, PairInfo{From: c.From(), To: c.To(), Grade: c.Grade(), Hops: Hops(c)})
	}
	slices.SortFunc(out, func(a, b PairInfo) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	})
	return out
}
