package convert

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

type noSide struct{ name string }

func (noSide) Parse(context.Context, ParseInput) (*Request, []Loss, error) {
	return &Request{}, nil, nil
}
func (noSide) NewWriter(WriteOpen) (Writer, error) { return nil, errors.New("no writer") }
func (noSide) Build(context.Context, *Request, BuildOptions) (*Built, error) {
	return &Built{}, nil
}
func (noSide) NewReader(ReadOpen) (Reader, error) { return nil, errors.New("no reader") }

// A registry converts a protocol with an inbound side to one with an
// outbound side, whoever provides either; the grade is the worse of the
// two sides', and fair at best across platforms.
func TestRegistrySides(t *testing.T) {
	side := noSide{}
	r := NewRegistry(
		Unit{Protocol: "a.x", Inbound: side, Outbound: side},
		Unit{Protocol: "a.y", Outbound: side, Owner: "p", Plugin: "p", Version: "1.2.0"},
		Unit{Protocol: "a.fair", Outbound: side, Grade: GradeFair},
		Unit{Protocol: "b.z", Inbound: side, Outbound: side, Grade: GradeDiscouraged},
		Unit{Protocol: "g.one", Inbound: side, Outbound: side, API: "g"},
		Unit{Protocol: "g.two", Inbound: side, Outbound: side, API: "g"},
	)
	for _, tc := range []struct {
		from, to string
		grade    Grade // 0: no conversion
	}{
		{"a.x", "a.y", GradeGood},
		{"a.x", "a.fair", GradeFair},
		{"a.x", "b.z", GradeFair},
		{"b.z", "a.x", GradeFair},
		{"a.x", "a.x", 0},
		{"a.y", "a.x", 0}, // a.y has no inbound side
		{"g.one", "g.two", 0},
		{"g.one", "a.x", GradeFair},
		{"a.x", "nowhere", 0},
	} {
		c, ok := r.Conversion(tc.from, tc.to)
		want := tc.grade != 0
		if ok != want || ok && (c.Rank != int(tc.grade) || !reflect.DeepEqual(c.Hops, []string{tc.from, tc.to})) {
			t.Errorf("%s -> %s: %+v %v, want grade %s", tc.from, tc.to, c, ok, tc.grade)
		}
	}
	if _, p, ok := r.Outbound("a.y"); !ok || p != (Provider{Protocol: "a.y", Side: SideOutbound, Owner: "p", Plugin: "p", Version: "1.2.0", Grade: GradeGood}) {
		t.Errorf("outbound a.y: %+v %v", p, ok)
	}
	if _, p, ok := r.Inbound("b.z"); !ok || p.Owner != ProviderCore || p.Plugin != ProviderCore || p.Grade != GradeFair {
		t.Errorf("inbound b.z: %+v %v", p, ok)
	}
	if _, _, ok := r.Inbound("a.y"); ok {
		t.Error("a.y has an inbound side")
	}
	ps := r.Providers()
	if len(ps) != 10 || ps[0].Protocol != "a.fair" || ps[1].Protocol != "a.x" || ps[1].Side != SideInbound || ps[2].Side != SideOutbound {
		t.Errorf("providers %+v", ps)
	}
	var nilReg *Registry
	if _, _, ok := nilReg.Inbound("a.x"); ok || nilReg.Providers() != nil {
		t.Error("nil registry has sides")
	}
}

// A transition converter serves its pair in place of the two sides, and
// only its pair.
func TestRegistryLegacy(t *testing.T) {
	side := noSide{}
	legacy := stub{"a.x", "a.y"}
	r := NewRegistry(Unit{Protocol: "a.x", Inbound: side, Outbound: side}, Unit{Protocol: "a.y", Inbound: side, Outbound: side},
		Unit{Legacy: legacy}, Unit{Legacy: stub{"img.gen", "a.y"}})
	if c, _ := r.Resolve("a.x", "a.y"); c != Converter(legacy) {
		t.Errorf("a.x -> a.y is %T", c)
	}
	if c, _ := r.Resolve("a.y", "a.x"); c == nil || reflect.TypeOf(c) != reflect.TypeOf(&pairConverter{}) {
		t.Errorf("a.y -> a.x is %T", c)
	}
	if !r.CanConvert("img.gen", "a.y") || r.CanConvert("img.gen", "a.x") {
		t.Error("a transition converter serves its pair only")
	}
	if _, _, ok := r.Inbound("img.gen"); ok {
		t.Error("a transition converter gives its protocols no side")
	}
	for name, units := range map[string][]Unit{
		"legacy twice":      Legacy(legacy, legacy),
		"inbound twice":     {{Protocol: "a.x", Inbound: side}, {Protocol: "a.x", Inbound: side}},
		"outbound twice":    {{Protocol: "a.x", Outbound: side}, {Protocol: "a.x", Outbound: side}},
		"no side":           {{Protocol: "a.x"}},
		"no protocol":       {{Inbound: side}},
		"legacy with sides": {{Protocol: "a.x", Inbound: side, Legacy: legacy}},
	} {
		if _, err := newRegistry(units); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := newRegistry(Legacy(legacy, legacy)); !errors.Is(err, ErrDuplicate) {
		t.Errorf("duplicate: %v", err)
	}
}

// Every two built-in protocols are a pair, good within a platform and fair
// across two, never through a third protocol; the two Gemini protocols are
// one API and no pair. chat -> responses stays the handwritten converter.
func TestBuiltinPairsAreAssembled(t *testing.T) {
	r := Default()
	n := 0
	for _, in := range canon.Builtins() {
		for _, out := range canon.Builtins() {
			from, to := in.Name, out.Name
			c, ok := r.Resolve(from, to)
			if canon.PlatformOf(from) == canon.PlatformGemini && canon.PlatformOf(to) == canon.PlatformGemini {
				if ok {
					t.Errorf("%s -> %s is a pair", from, to)
				}
				continue
			}
			if from == to {
				continue
			}
			n++
			want := GradeFair
			if canon.PlatformOf(from) == canon.PlatformOf(to) {
				want = GradeGood
			}
			if !ok || c.Grade() != want || len(Hops(c)) != 2 {
				t.Errorf("%s -> %s: registered %v, want grade %s", from, to, ok, want)
			}
		}
	}
	if n != 18 || len(r.Pairs()) != n+2 { // and the two image pairs
		t.Errorf("%d conversation pairs of %d", n, len(r.Pairs()))
	}
	if c, _ := r.Resolve(protocolChat, protocolResponses); reflect.TypeOf(c) != reflect.TypeOf(&pairConverter{}) {
		t.Errorf("chat -> responses is %T, want the IR pair", c)
	}
}
