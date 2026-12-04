package convert

import (
	"cmp"
	"fmt"
	"slices"
)

// Who provides a side of a protocol (design #25 §D.3). A protocol has an
// owner: the core for a built-in protocol, else the plugin declaring its
// platform. Any plugin may bring a converter of a protocol it does not own;
// which one is in effect follows from the owner and the administrators'
// choices alone, never from the order the converters were installed,
// loaded or given in:
//
//   - the outbound side is the owner's, always;
//   - the inbound side is the owner's, unless a Choice hands it to another
//     provider: then it is that provider's, and nobody's while that
//     provider gives none (it is starting or has stopped). No other
//     provider stands in, the owner included: a node that has not loaded
//     the chosen plugin yet must not parse differently from one that has;
//   - with no choice and no converter of the owner the side is nobody's:
//     what other plugins brought waits for an administrator.

// Choice hands one side of a protocol to a provider that is not its owner
// (a row of protocol_converter_choices).
type Choice struct {
	Protocol string
	Side     Side
	// Provider is the key of the plugin whose converter is in effect.
	Provider string
}

// CandidateState is what a provider's converter of a side is.
type CandidateState string

const (
	// StateOwner: the owner's converter, in effect.
	StateOwner CandidateState = "owner"
	// StateReplaced: the converter an administrator chose in place of the
	// owner's, in effect.
	StateReplaced CandidateState = "replaced"
	// StateInactive: not in effect (Candidate.Reason).
	StateInactive CandidateState = "inactive"
)

// Why a converter is not in effect.
const (
	// ReasonOwnerKept: the protocol is another's, whose converter is in
	// effect.
	ReasonOwnerKept = "owner_kept"
	// ReasonOwnerGone: the protocol's owner gives no converter of the
	// side, and nobody chose this one.
	ReasonOwnerGone = "owner_gone"
	// ReasonNotChosen: an administrator chose another provider's.
	ReasonNotChosen = "not_chosen"
	// ReasonOutboundNotReplaceable: the outbound side is the owner's only.
	ReasonOutboundNotReplaceable = "outbound_not_replaceable"
	// ReasonDuplicate: the provider gave the side twice; neither counts.
	ReasonDuplicate = "duplicate"
)

// Candidate is one provider's converter of a side.
type Candidate struct {
	Provider
	State  CandidateState
	Reason string // of StateInactive
}

// SideStatus is who provides one side of a protocol and who else could.
type SideStatus struct {
	Protocol string
	Side     Side
	// Owner is the protocol's owner, "" when nobody declares the protocol.
	Owner string
	// Chosen is the provider a Choice names, "" without one.
	Chosen string
	// Active is the provider in effect, "" when the side is nobody's.
	Active string
	// Candidates are the converters given, by provider.
	Candidates []Candidate
}

// Replaceable reports whether a Choice may hand the side to another
// provider.
func (s Side) Replaceable() bool { return s == SideInbound }

// Selection is what Select decides from.
type Selection struct {
	// Units are every converter given, the core's and the plugins', in any
	// order. A unit's Plugin is its provider.
	Units []Unit
	// Owner is the owner of a protocol (ProviderCore or a plugin's key),
	// false when nobody declares the protocol.
	Owner func(protocol string) (string, bool)
	// Choices are the administrators' choices, in any order.
	Choices []Choice
}

// Select decides who provides each side of each protocol. It returns the
// units in effect, one per side, sorted by protocol with the inbound side
// first and the transition converters last as given, and the status of
// every side a unit was given for, in the same order. Units and choices
// in another order give the same result.
func Select(sel Selection) ([]Unit, []SideStatus) {
	type key struct {
		protocol string
		side     Side
	}
	given := map[key][]Unit{}
	var legacy []Unit
	for _, u := range sel.Units {
		if u.Legacy != nil {
			legacy = append(legacy, u)
			continue
		}
		u.Plugin = cmp.Or(u.Plugin, ProviderCore)
		if u.Inbound != nil {
			k := key{u.Protocol, SideInbound}
			one := u
			one.Outbound = nil
			given[k] = append(given[k], one)
		}
		if u.Outbound != nil {
			k := key{u.Protocol, SideOutbound}
			one := u
			one.Inbound = nil
			given[k] = append(given[k], one)
		}
	}
	chosen := map[key]string{}
	for _, c := range sel.Choices {
		if c.Side.Replaceable() {
			chosen[key{c.Protocol, c.Side}] = c.Provider
		}
	}
	keys := make([]key, 0, len(given))
	for k := range given {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		return cmp.Or(cmp.Compare(a.protocol, b.protocol), cmp.Compare(a.side, b.side))
	})

	units := make([]Unit, 0, len(keys)+len(legacy))
	status := make([]SideStatus, 0, len(keys))
	for _, k := range keys {
		owner := ""
		if sel.Owner != nil {
			owner, _ = sel.Owner(k.protocol)
		}
		st := SideStatus{Protocol: k.protocol, Side: k.side, Owner: owner}
		if c := chosen[k]; c != owner {
			st.Chosen = c
		}
		active, ok := st.decide(given[k])
		if ok {
			active.Owner = owner
			units = append(units, active)
		}
		status = append(status, st)
	}
	return append(units, legacy...), status
}

// decide fills Active and Candidates from the units given for the side and
// returns the unit in effect.
func (st *SideStatus) decide(given []Unit) (Unit, bool) {
	slices.SortStableFunc(given, func(a, b Unit) int { return cmp.Compare(a.Plugin, b.Plugin) })
	want, state := st.Owner, StateOwner
	if st.Chosen != "" {
		want, state = st.Chosen, StateReplaced
	}
	var active Unit
	for i, u := range given {
		c := Candidate{State: StateInactive, Provider: Provider{
			Protocol: st.Protocol, Side: st.Side, Owner: st.Owner, Plugin: u.Plugin, Version: u.Version,
			Grade: min(max(u.Grade, GradeGood), GradeFair),
		}}
		twice := i > 0 && given[i-1].Plugin == u.Plugin || i+1 < len(given) && given[i+1].Plugin == u.Plugin
		switch {
		case twice:
			c.Reason = ReasonDuplicate
		case u.Plugin == want && want != "":
			c.State, st.Active, active = state, u.Plugin, u
		default:
			c.Reason = st.inactive(given)
		}
		st.Candidates = append(st.Candidates, c)
	}
	return active, st.Active != ""
}

// inactive is why a converter that is not the wanted one is not in effect.
func (st *SideStatus) inactive(given []Unit) string {
	switch {
	case !st.Side.Replaceable():
		return ReasonOutboundNotReplaceable
	case st.Chosen != "":
		return ReasonNotChosen
	case st.Owner != "" && slices.ContainsFunc(given, func(u Unit) bool { return u.Plugin == st.Owner }):
		return ReasonOwnerKept
	}
	return ReasonOwnerGone
}

// Bind returns the registry of the converters in effect (Select) and the
// status of every side. Unlike NewRegistry it fails instead of panicking:
// plugins' converters are not the core's to vouch for.
func Bind(sel Selection) (*Registry, []SideStatus, error) {
	units, status := Select(sel)
	r, err := newRegistry(units)
	if err != nil {
		return nil, status, fmt.Errorf("convert: bind converters: %w", err)
	}
	return r, status, nil
}

// Declared returns the unit of the sides a plugin's manifest declares for a
// protocol, for a Selection that decides from what the plugins declare
// (the database) rather than from what a node runs. Its sides convert
// nothing: the unit is for Select, never for a Registry that serves.
func Declared(protocol, plugin, version string, grade Grade, inbound, outbound bool) Unit {
	u := Unit{Protocol: protocol, Plugin: plugin, Version: version, Grade: grade}
	if inbound {
		u.Inbound = declaredInbound{}
	}
	if outbound {
		u.Outbound = declaredOutbound{}
	}
	return u
}

type (
	declaredInbound  struct{ Inbound }
	declaredOutbound struct{ Outbound }
)

// LegacyPairs lists the pairs the core's transition converters serve.
func LegacyPairs() []PairInfo {
	var out []PairInfo
	for _, u := range builtinUnits() {
		if c := u.Legacy; c != nil {
			out = append(out, PairInfo{From: c.From(), To: c.To(), Grade: c.Grade(), Hops: Hops(c)})
		}
	}
	return out
}
