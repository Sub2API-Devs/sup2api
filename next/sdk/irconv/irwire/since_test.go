package irwire

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

const namesOf10 = "testdata/ir-1.0.names"

// wireNames lists every field and enum value of the IR by its full name.
func wireNames() []string {
	var out []string
	var messages func(protoreflect.MessageDescriptors)
	enums := func(list protoreflect.EnumDescriptors) {
		for i := range list.Len() {
			for j := range list.Get(i).Values().Len() {
				out = append(out, string(list.Get(i).Values().Get(j).FullName()))
			}
		}
	}
	messages = func(list protoreflect.MessageDescriptors) {
		for i := range list.Len() {
			m := list.Get(i)
			for j := range m.Fields().Len() {
				out = append(out, string(m.Fields().Get(j).FullName()))
			}
			enums(m.Enums())
			messages(m.Messages())
		}
	}
	for _, f := range []protoreflect.FileDescriptor{irv1.File_sub2api_ir_v1_common_proto, irv1.File_sub2api_ir_v1_request_proto, irv1.File_sub2api_ir_v1_event_proto} {
		enums(f.Enums())
		messages(f.Messages())
	}
	slices.Sort(out)
	return out
}

// Every field and enum value of the IR is either one of 1.0 (the list in
// testdata, which never changes) or registered in `added` with the minor
// version it came with. Nothing of 1.0 goes away: a removed field stays
// reserved, and listed.
func TestEveryNameIsRegistered(t *testing.T) {
	names := wireNames()
	if os.Getenv("UPDATE_GOLDEN") == "1" && Minor == 0 {
		require.NoError(t, os.WriteFile(namesOf10, []byte(strings.Join(names, "\n")+"\n"), 0o644))
	}
	raw, err := os.ReadFile(namesOf10)
	require.NoError(t, err)
	first := strings.Fields(string(raw))

	for _, name := range names {
		a, late := added[protoreflect.FullName(name)]
		switch {
		case slices.Contains(first, name):
			require.False(t, late, "%s is in 1.0 and registered as added", name)
		case !late:
			t.Errorf("%s is not in IR 1.0: register it in since.go with the minor version that adds it", name)
		default:
			require.Positive(t, a.minor, name)
			require.LessOrEqual(t, a.minor, Minor, "%s: raise Minor and Version", name)
			require.NotZero(t, a.category, name)
		}
	}
	for name := range added {
		require.Contains(t, names, string(name), "registered in since.go, not in the proto files")
	}
	for _, name := range first {
		if !slices.Contains(names, name) {
			t.Errorf("%s of IR 1.0 is gone from the proto files: a field number is never reused, keep it or reserve it and keep the name listed", name)
		}
	}
	major, minor, err := ParseVersion(Version)
	require.NoError(t, err)
	require.Equal(t, []int{Major, Minor}, []int{major, minor})
}

func TestNegotiate(t *testing.T) {
	for _, c := range []struct{ ours, theirs, want string }{
		{"1.0", "1.0", "1.0"},
		{"1.3", "1.1", "1.1"},
		{"1.1", "1.7", "1.1"},
	} {
		got, err := Negotiate(c.ours, c.theirs)
		require.NoError(t, err)
		require.Equal(t, c.want, got)
	}
	for _, c := range [][2]string{{"1.0", "2.0"}, {"1.0", ""}, {"1", "1.0"}, {"1.0", "1.x"}, {"1.0", "1.-1"}} {
		_, err := Negotiate(c[0], c[1])
		require.Error(t, err, c)
	}
}

// later pretends some of the IR came with later minor versions.
func later(t *testing.T, names map[protoreflect.FullName]addition) {
	saved := added
	added = names
	t.Cleanup(func() { added = saved })
}

func TestStripTakesOutWhatAnOlderConverterDoesNotKnow(t *testing.T) {
	later(t, map[protoreflect.FullName]addition{
		"sub2api.ir.v1.Sampling.top_k":       {1, irv1.Loss_CATEGORY_OTHER},
		"sub2api.ir.v1.Thinking.sealed":      {1, irv1.Loss_CATEGORY_REASONING},
		"sub2api.ir.v1.Reasoning.EFFORT_MAX": {2, irv1.Loss_CATEGORY_REASONING},
		"sub2api.ir.v1.Tool.web_search":      {2, irv1.Loss_CATEGORY_TOOL},
		"sub2api.ir.v1.Request.service":      {3, irv1.Loss_CATEGORY_OTHER},
	})
	c := fullRequest()
	c.Reasoning.Effort = "max"
	paths := func(list []*irv1.Loss) (out []string) {
		for _, l := range list {
			out = append(out, l.GetCategory().String()+" "+l.GetPath())
		}
		slices.Sort(out)
		return out
	}

	w := EncodeRequest(c, fullEnvelope)
	losses, err := Strip(w, "1.0")
	require.NoError(t, err)
	require.Equal(t, []string{
		"CATEGORY_OTHER sampling.top_k",
		"CATEGORY_OTHER service",
		"CATEGORY_REASONING messages[2].parts[1].thinking.sealed",
		"CATEGORY_REASONING reasoning.effort",
		"CATEGORY_TOOL tools[2].web_search",
	}, paths(losses))
	require.Nil(t, w.GetSampling().TopK)
	require.Nil(t, w.GetService())
	require.Empty(t, w.GetMessages()[2].GetParts()[1].GetThinking().GetSealed())
	require.Zero(t, w.GetReasoning().GetEffort())
	require.Nil(t, w.GetTools()[2].GetWebSearch())
	// The rest is as it was.
	require.Equal(t, 0.5, w.GetSampling().GetTemperature())
	require.Equal(t, int64(32000), w.GetReasoning().GetBudgetTokens())

	// A converter of 1.1 gets what 1.1 has; one of the current version gets
	// everything.
	w = EncodeRequest(c, fullEnvelope)
	losses, err = Strip(w, "1.1")
	require.NoError(t, err)
	require.Equal(t, []string{"CATEGORY_OTHER service", "CATEGORY_REASONING reasoning.effort", "CATEGORY_TOOL tools[2].web_search"}, paths(losses))
	require.Equal(t, int64(40), w.GetSampling().GetTopK())

	w = EncodeRequest(c, fullEnvelope)
	losses, err = Strip(w, "1.3")
	require.NoError(t, err)
	require.Empty(t, losses)
	require.True(t, proto.Equal(EncodeRequest(c, fullEnvelope), w))

	_, err = Strip(w, "one")
	require.Error(t, err)
}

// What 1.1 added is either set only by the requests and replies of a new
// task or of image output, or a zero value meaning what 1.0 means: a
// conversation request and its reply lose nothing on their way to a
// converter of 1.0. The others lose what 1.0 cannot say, as losses.
func TestStripTo10(t *testing.T) {
	w := EncodeRequest(fullRequest(), fullEnvelope)
	losses, err := Strip(w, "1.0")
	require.NoError(t, err)
	require.Empty(t, losses)
	require.True(t, proto.Equal(EncodeRequest(fullRequest(), fullEnvelope), w))

	evs := new(Encoder).Encode(fullStream())
	var got []string
	for _, ev := range evs {
		ls, err := Strip(ev, "1.0")
		require.NoError(t, err)
		for _, l := range ls {
			got = append(got, l.GetCategory().String()+" "+l.GetPath())
		}
	}
	// Only the blocks a conversation does not have: an embedding, the
	// prompt an image was drawn from.
	require.Equal(t, []string{"CATEGORY_IMAGE image_data.revised_prompt", "CATEGORY_OTHER block_start.embedding", "CATEGORY_OTHER block_start.type"}, sortedCopy(got))
	ls, err := Strip(new(Encoder).Encode(counted())[1], "1.0")
	require.NoError(t, err)
	require.Equal(t, "usage.count_only", ls[0].GetPath())

	want := map[string][]string{
		"openai.embeddings":      {"CATEGORY_OTHER embed", "CATEGORY_OTHER task"},
		"anthropic.count_tokens": {"CATEGORY_OTHER task"},
		"openai.images_edit":     {"CATEGORY_IMAGE messages[0].parts[2].image.role", "CATEGORY_IMAGE output"},
	}
	for _, c := range taskRequests() {
		w := EncodeRequest(c, Envelope{})
		ls, err := Strip(w, "1.0")
		require.NoError(t, err)
		var paths []string
		for _, l := range ls {
			paths = append(paths, l.GetCategory().String()+" "+l.GetPath())
		}
		require.Equal(t, want[c.Protocol], sortedCopy(paths), c.Protocol)
		require.Nil(t, w.GetEmbed())
		require.Nil(t, w.GetOutput())
		require.Zero(t, w.GetTask())
	}
}

func sortedCopy(list []string) []string {
	out := slices.Clone(list)
	slices.Sort(out)
	return out
}

func TestStripLeavesTheCurrentVersionAlone(t *testing.T) {
	w := EncodeRequest(fullRequest(), fullEnvelope)
	losses, err := Strip(w, Version)
	require.NoError(t, err)
	require.Empty(t, losses)
	require.True(t, proto.Equal(EncodeRequest(fullRequest(), fullEnvelope), w))
	require.Zero(t, Since("sub2api.ir.v1.Request.model"))
}

// A converter built with this library, handed content of a newer one, did
// not read the fields it does not know: each place holding some is a loss.
func TestUnknownLosses(t *testing.T) {
	w := EncodeRequest(fullRequest(), fullEnvelope)
	require.Empty(t, UnknownLosses(w))

	newer := protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "from 1.9")
	for _, m := range []proto.Message{w, w.GetSampling(), w.GetTools()[0], w.GetMessages()[2].GetParts()[0].GetThinking(), w.GetMessages()[1].GetParts()[1].GetImage()} {
		m.ProtoReflect().SetUnknown(newer)
	}
	var got []string
	for _, l := range UnknownLosses(overWire(t, w)) {
		require.NotEmpty(t, l.GetNote())
		got = append(got, l.GetCategory().String()+" "+l.GetPath())
	}
	slices.Sort(got)
	require.Equal(t, []string{
		"CATEGORY_IMAGE messages[1].parts[1].image",
		"CATEGORY_OTHER request",
		"CATEGORY_OTHER sampling",
		"CATEGORY_REASONING messages[2].parts[0].thinking",
		"CATEGORY_TOOL tools[0]",
	}, got)

	// The same holds for a reply.
	ev := new(Encoder).Encode([]canon.Delta{{Op: canon.DeltaFinish, Finish: &canon.Finish{}}})[0]
	ev.GetFinish().ProtoReflect().SetUnknown(newer)
	require.Equal(t, "finish", UnknownLosses(ev)[0].GetPath())
}
