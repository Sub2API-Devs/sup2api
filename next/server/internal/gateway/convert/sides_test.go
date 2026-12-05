package convert

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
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

// Every two built-in protocols of a conversation are a pair, good within a
// platform and fair across two, never through a third protocol; the two
// Gemini protocols are one API and pair only by the form conversion
// (form.go, TestFormPairs). chat -> responses stays the
// handwritten converter. The embedding protocols are TestEmbedPairs', the
// count protocols TestCountPairs', the image ones TestImagePairs'.
func TestBuiltinPairsAreAssembled(t *testing.T) {
	r := Default()
	n := 0
	for _, in := range canon.Builtins() {
		for _, out := range canon.Builtins() {
			if in.Task != canon.TaskGenerate || out.Task != canon.TaskGenerate || len(in.Needs) > 0 || out.Outbound == nil {
				continue
			}
			from, to := in.Name, out.Name
			c, ok := r.Resolve(from, to)
			if canon.PlatformOf(from) == canon.PlatformGemini && canon.PlatformOf(to) == canon.PlatformGemini || in.Task != out.Task {
				if from != to && (!ok || !IsForm(c)) {
					t.Errorf("%s -> %s: %T, want the form conversion", from, to, c)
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
	// and the six image pairs, the three embedding pairs, the two count
	// pairs, and the WebSocket turns to the five conversation protocols
	// but its own (responses_ws.go), and the two Gemini form conversions
	if n != 18 || len(r.Pairs()) != n+2+4+3+2+5+2 {
		t.Errorf("%d conversation pairs of %d", n, len(r.Pairs()))
	}
	if c, _ := r.Resolve(protocolChat, protocolResponses); reflect.TypeOf(c) != reflect.TypeOf(&pairConverter{}) {
		t.Errorf("chat -> responses is %T, want the IR pair", c)
	}
}

// A side pairs only with a side of its task, and an inbound side needing a
// capability only with an outbound side offering it; a remote side's task
// is its protocol's domain.
func TestRegistryTasksAndCapabilities(t *testing.T) {
	side := noSide{}
	r := NewRegistry(
		Unit{Protocol: "a.chat", Inbound: side, Outbound: side},
		Unit{Protocol: "b.chat", Inbound: side, Outbound: side, Offers: []string{canon.CapImageOutput, "other"}},
		Unit{Protocol: "a.embed", Inbound: side, Outbound: side, Task: canon.TaskEmbed},
		Unit{Protocol: "b.embed", Inbound: side, Outbound: side, Task: canon.TaskEmbed},
		Unit{Protocol: "b.count", Inbound: side, Outbound: side, Task: canon.TaskCount},
		Unit{Protocol: "a.image", Inbound: side, Needs: []string{canon.CapImageOutput}},
		Unit{Protocol: "c.image", Inbound: side, Needs: []string{canon.CapImageOutput, "more"}},
	)
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{"a.chat", "b.chat", true},
		{"b.chat", "a.chat", true},
		{"a.embed", "b.embed", true},
		{"a.chat", "a.embed", false},
		{"a.embed", "b.chat", false},
		{"a.chat", "b.count", false},
		{"b.count", "a.embed", false},
		{"a.image", "b.chat", true},
		{"a.image", "a.chat", false}, // offers no image output
		{"a.image", "b.embed", false},
		{"c.image", "b.chat", false}, // needs more than b.chat offers
	} {
		if got := r.CanConvert(tc.from, tc.to); got != tc.ok {
			t.Errorf("%s -> %s: %v, want %v", tc.from, tc.to, got, tc.ok)
		}
	}

	for protocol, want := range map[string]canon.Task{
		"openai.embeddings": canon.TaskEmbed, "gemini.batch_embed": canon.TaskEmbed, "gemini.embed": canon.TaskEmbed,
		"anthropic.count_tokens": canon.TaskCount, "gemini.count_tokens": canon.TaskCount,
		"openai.chat": canon.TaskGenerate, "openai.images": canon.TaskGenerate, "acme.whatever": canon.TaskGenerate,
	} {
		u := Remote(RemoteConfig{Plugin: "p", Version: "1.0.0", Converter: manifest.Converter{Protocol: protocol, Inbound: true, Outbound: true}})
		var needs []string
		if protocol == "openai.images" {
			// An image client's side needs an upstream answering images,
			// as the built-in one does.
			needs = []string{canon.CapImageOutput}
		}
		if u.Task != want || !slices.Equal(u.Needs, needs) || u.Offers != nil {
			t.Errorf("remote %s: task %s, needs %v, offers %v; want task %s, needs %v", protocol, u.Task, u.Needs, u.Offers, want, needs)
		}
	}
	// Only an inbound side needs anything.
	if u := Remote(RemoteConfig{Plugin: "p", Version: "1.0.0", Converter: manifest.Converter{Protocol: "openai.images_edit", Outbound: true}}); u.Needs != nil {
		t.Errorf("outbound-only remote images_edit needs %v", u.Needs)
	}
}

// The token count protocols pair with each other only, fair both ways.
func TestCountPairs(t *testing.T) {
	var got []string
	for _, p := range Default().Pairs() {
		if strings.HasSuffix(p.From, ".count_tokens") || strings.HasSuffix(p.To, ".count_tokens") {
			got = append(got, p.From+"~"+p.To+":"+p.Grade.String())
		}
	}
	want := []string{"anthropic.count_tokens~gemini.count_tokens:fair", "gemini.count_tokens~anthropic.count_tokens:fair"}
	if !slices.Equal(got, want) {
		t.Errorf("count pairs %v, want %v", got, want)
	}
}

// The embedding protocols pair with each other only: OpenAI with Gemini's
// batch method both ways and gemini.embed's clients with OpenAI; Gemini's
// two methods are one API.
func TestEmbedPairs(t *testing.T) {
	r := Default()
	var got []string
	for _, p := range r.Pairs() {
		if strings.Contains(p.From, "embed") || strings.Contains(p.To, "embed") {
			got = append(got, p.From+"~"+p.To+":"+p.Grade.String())
		}
	}
	want := []string{"gemini.batch_embed~openai.embeddings:fair", "gemini.embed~openai.embeddings:fair", "openai.embeddings~gemini.batch_embed:fair"}
	if !slices.Equal(got, want) {
		t.Errorf("embedding pairs %v, want %v", got, want)
	}
}

// The built-in protocols are of a conversation but for the token counts
// (and the embeddings, TestEmbedPairs); the Gemini conversation ones offer image
// output, the image ones need it.
func TestBuiltinUnitsTasks(t *testing.T) {
	for _, u := range builtinUnits() {
		if u.Legacy != nil || u.Task == canon.TaskEmbed {
			continue
		}
		wantTask := canon.TaskGenerate
		if strings.HasSuffix(u.Protocol, ".count_tokens") {
			wantTask = canon.TaskCount
		}
		wantOffers := canon.PlatformOf(u.Protocol) == canon.PlatformGemini && wantTask == canon.TaskGenerate
		var wantNeeds []string
		if imagePair(PairInfo{From: u.Protocol}) {
			wantNeeds = []string{canon.CapImageOutput}
		}
		if u.Task != wantTask || !slices.Equal(u.Needs, wantNeeds) || slices.Contains(u.Offers, canon.CapImageOutput) != wantOffers {
			t.Errorf("%s: task %s, needs %v, offers %v", u.Protocol, u.Task, u.Needs, u.Offers)
		}
	}
}

// The image protocols convert to the Gemini protocols through the IR and
// to Responses through the transition converter, and to nothing else: no
// other upstream answers with images.
func TestImagePairs(t *testing.T) {
	r := Default()
	var got []string
	for _, from := range []string{protocolImages, protocolImagesEdit} {
		for _, p := range r.Pairs() {
			if p.From != from {
				continue
			}
			c, _ := r.Resolve(p.From, p.To)
			kind := "legacy"
			if throughIR(c) {
				kind = "ir"
			}
			got = append(got, p.From+">"+p.To+":"+kind+":"+c.Grade().String())
		}
	}
	slices.Sort(got)
	want := []string{
		"openai.images>gemini.generate:ir:fair", "openai.images>gemini.stream_generate:ir:fair", "openai.images>openai.responses:legacy:good",
		"openai.images_edit>gemini.generate:ir:fair", "openai.images_edit>gemini.stream_generate:ir:fair", "openai.images_edit>openai.responses:legacy:good",
	}
	if !slices.Equal(got, want) {
		t.Errorf("image pairs %v, want %v", got, want)
	}
}
