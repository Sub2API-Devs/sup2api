package convert

import (
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// choiceOwners: the core owns core.*, plugin "own" owns own.*, and nobody
// declares gone.*.
func choiceOwners(protocol string) (string, bool) {
	switch canon.PlatformOf(protocol) {
	case "core":
		return ProviderCore, true
	case "own":
		return "own", true
	}
	return "", false
}

// choiceUnits are the converters of one core protocol and two plugin
// protocols, with two plugins ("alt", "more") bringing converters of
// protocols they do not own.
func choiceUnits() []Unit {
	side := noSide{}
	return []Unit{
		{Protocol: "core.chat", Inbound: side, Outbound: side},
		{Protocol: "core.chat", Inbound: side, Outbound: side, Plugin: "alt", Version: "1.0.0"},
		{Protocol: "core.chat", Inbound: side, Plugin: "more", Version: "2.0.0"},
		{Protocol: "own.x", Inbound: side, Outbound: side, Plugin: "own"},
		{Protocol: "own.x", Inbound: side, Plugin: "alt", Version: "1.0.0"},
		{Protocol: "gone.y", Inbound: side, Outbound: side, Plugin: "alt", Version: "1.0.0"},
		{Legacy: &chatResponses{}},
	}
}

func activeOf(status []SideStatus) map[string]string {
	out := map[string]string{}
	for _, s := range status {
		out[s.Protocol+"/"+string(s.Side)] = s.Active
	}
	return out
}

func candidate(t *testing.T, status []SideStatus, protocol string, side Side, provider string) Candidate {
	t.Helper()
	for _, s := range status {
		if s.Protocol != protocol || s.Side != side {
			continue
		}
		for _, c := range s.Candidates {
			if c.Plugin == provider {
				return c
			}
		}
	}
	t.Fatalf("%s/%s has no candidate of %s", protocol, side, provider)
	return Candidate{}
}

func TestSelectOwnerByDefault(t *testing.T) {
	units, status := Select(Selection{Units: choiceUnits(), Owner: choiceOwners})
	want := map[string]string{
		"core.chat/inbound": ProviderCore, "core.chat/outbound": ProviderCore,
		"own.x/inbound": "own", "own.x/outbound": "own",
		// Nobody declares gone.*: what alt brought does not take over.
		"gone.y/inbound": "", "gone.y/outbound": "",
	}
	if got := activeOf(status); !reflect.DeepEqual(got, want) {
		t.Fatalf("active %v, want %v", got, want)
	}
	if len(units) != 5 || units[4].Legacy == nil {
		t.Fatalf("units in effect: %d, want four sides and the transition converter", len(units))
	}
	for _, tc := range []struct {
		protocol string
		side     Side
		provider string
		state    CandidateState
		reason   string
	}{
		{"core.chat", SideInbound, ProviderCore, StateOwner, ""},
		{"core.chat", SideInbound, "alt", StateInactive, ReasonOwnerKept},
		{"core.chat", SideInbound, "more", StateInactive, ReasonOwnerKept},
		{"core.chat", SideOutbound, "alt", StateInactive, ReasonOutboundNotReplaceable},
		{"own.x", SideInbound, "alt", StateInactive, ReasonOwnerKept},
		{"gone.y", SideInbound, "alt", StateInactive, ReasonOwnerGone},
		{"gone.y", SideOutbound, "alt", StateInactive, ReasonOutboundNotReplaceable},
	} {
		c := candidate(t, status, tc.protocol, tc.side, tc.provider)
		if c.State != tc.state || c.Reason != tc.reason {
			t.Errorf("%s/%s of %s: %s %q, want %s %q", tc.protocol, tc.side, tc.provider, c.State, c.Reason, tc.state, tc.reason)
		}
	}
}

func TestSelectChoice(t *testing.T) {
	choices := []Choice{
		{Protocol: "core.chat", Side: SideInbound, Provider: "alt"},
		{Protocol: "gone.y", Side: SideInbound, Provider: "alt"},
		// Not a choice: the outbound side is the owner's, and naming the
		// owner is having no choice.
		{Protocol: "core.chat", Side: SideOutbound, Provider: "alt"},
		{Protocol: "own.x", Side: SideInbound, Provider: "own"},
	}
	r, status, err := Bind(Selection{Units: choiceUnits(), Owner: choiceOwners, Choices: choices})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"core.chat/inbound": "alt", "core.chat/outbound": ProviderCore,
		"own.x/inbound": "own", "own.x/outbound": "own",
		"gone.y/inbound": "alt", "gone.y/outbound": "",
	}
	if got := activeOf(status); !reflect.DeepEqual(got, want) {
		t.Fatalf("active %v, want %v", got, want)
	}
	if _, p, ok := r.Inbound("core.chat"); !ok || p.Plugin != "alt" || p.Owner != ProviderCore || p.Version != "1.0.0" {
		t.Errorf("inbound core.chat: %+v %v", p, ok)
	}
	// Nobody declares gone.*: the provider chosen for it has no owner.
	if _, p, ok := r.Inbound("gone.y"); !ok || p.Plugin != "alt" || p.Owner != "" {
		t.Errorf("inbound gone.y: %+v %v", p, ok)
	}
	if _, p, ok := r.Outbound("core.chat"); !ok || p.Plugin != ProviderCore {
		t.Errorf("outbound core.chat: %+v %v", p, ok)
	}
	if c := candidate(t, status, "core.chat", SideInbound, "alt"); c.State != StateReplaced {
		t.Errorf("alt: %s, want replaced", c.State)
	}
	for _, provider := range []string{ProviderCore, "more"} {
		if c := candidate(t, status, "core.chat", SideInbound, provider); c.State != StateInactive || c.Reason != ReasonNotChosen {
			t.Errorf("%s: %s %q, want inactive not_chosen", provider, c.State, c.Reason)
		}
	}
	if s := status[0]; s.Protocol != "core.chat" || s.Chosen != "alt" || s.Owner != ProviderCore {
		t.Errorf("first status: %+v", s)
	}
}

// A chosen provider that gives no converter (its plugin is not loaded on
// this node yet, or has stopped) leaves the side to nobody: the owner does
// not stand in, so the provider in effect never depends on what a node has
// loaded so far.
func TestSelectChosenProviderAbsent(t *testing.T) {
	var units []Unit
	for _, u := range choiceUnits() {
		if u.Plugin != "alt" {
			units = append(units, u)
		}
	}
	r, status, err := Bind(Selection{Units: units, Owner: choiceOwners, Choices: []Choice{{Protocol: "core.chat", Side: SideInbound, Provider: "alt"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := activeOf(status)["core.chat/inbound"]; got != "" {
		t.Errorf("inbound core.chat is %q's, want nobody's", got)
	}
	if _, _, ok := r.Inbound("core.chat"); ok {
		t.Error("the registry has an inbound side of core.chat")
	}
	if _, _, ok := r.Outbound("core.chat"); !ok {
		t.Error("the outbound side of core.chat is gone")
	}
}

// The provider in effect is the same whatever order the converters were
// installed or loaded in, and whatever order the choices are read in.
func TestSelectOrderIndependent(t *testing.T) {
	choices := []Choice{
		{Protocol: "core.chat", Side: SideInbound, Provider: "more"},
		{Protocol: "own.x", Side: SideInbound, Provider: "alt"},
	}
	_, want := Select(Selection{Units: choiceUnits(), Owner: choiceOwners, Choices: choices})
	if got := activeOf(want); got["core.chat/inbound"] != "more" || got["own.x/inbound"] != "alt" || got["own.x/outbound"] != "own" {
		t.Fatalf("active %v", got)
	}
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		units, cs := choiceUnits(), append([]Choice(nil), choices...)
		rnd.Shuffle(len(units), func(i, j int) { units[i], units[j] = units[j], units[i] })
		rnd.Shuffle(len(cs), func(i, j int) { cs[i], cs[j] = cs[j], cs[i] })
		inEffect, got := Select(Selection{Units: units, Owner: choiceOwners, Choices: cs})
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("status differs by order:\n got %+v\nwant %+v", got, want)
		}
		for i, u := range inEffect[:len(inEffect)-1] {
			if u.Protocol != want[i].Protocol && want[i].Active != "" {
				t.Fatalf("unit %d is of %s", i, u.Protocol)
			}
		}
	}
}

// A provider giving a side twice has neither counted.
func TestSelectDuplicate(t *testing.T) {
	side := noSide{}
	units := []Unit{
		{Protocol: "own.x", Inbound: side, Plugin: "own"},
		{Protocol: "own.x", Inbound: side, Plugin: "own"},
		{Protocol: "own.x", Inbound: side, Plugin: "alt"},
	}
	_, status := Select(Selection{Units: units, Owner: choiceOwners})
	if status[0].Active != "" {
		t.Errorf("active %q, want nobody", status[0].Active)
	}
	if c := candidate(t, status, "own.x", SideInbound, "own"); c.Reason != ReasonDuplicate {
		t.Errorf("own: %q, want duplicate", c.Reason)
	}
}
