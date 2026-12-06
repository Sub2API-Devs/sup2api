package irwire

import (
	"fmt"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
)

// The IR version this library writes: "<Major>.<Minor>". A minor version
// only adds to the one before it.
const (
	Major   = 1
	Minor   = 1
	Version = "1.1"
)

// addition is what a minor version added, with the loss it is when a
// converter of an older version cannot be given it.
type addition struct {
	minor    int
	category irv1.Loss_Category
}

// added lists every field and enum value that came after 1.0, by its full
// protobuf name ("sub2api.ir.v1.Sampling.top_k",
// "sub2api.ir.v1.Reasoning.EFFORT_MAX"). What is not listed is in 1.0.
//
// Adding a field or an enum value to the proto files means adding it here,
// with the minor version that carries it (and raising Minor and Version):
// TestEveryNameIsRegistered fails otherwise. That is what keeps an older
// plugin converter from dropping content without a loss being recorded.
var added = map[protoreflect.FullName]addition{
	// 1.1: task types (embeddings, token counts) and image output. The zero
	// values (TASK_GENERATE, Image.ROLE_INPUT) mean what 1.0 means: a
	// conversation request carries none of these and loses nothing.
	"sub2api.ir.v1.Request.task":              {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.TASK_GENERATE":             {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.TASK_EMBED":                {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.TASK_COUNT":                {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.Request.embed":             {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.EmbedSpec.dimensions":      {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.EmbedSpec.task_type":       {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.EmbedSpec.titles":          {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.EmbedSpec.encoding_format": {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.BlockStart.TYPE_EMBEDDING": {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.BlockStart.embedding":      {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.Usage.count_only":          {1, irv1.Loss_CATEGORY_OTHER},
	"sub2api.ir.v1.Request.output":            {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.OutputSpec.modalities":     {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.OutputSpec.image":          {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageSpec.n":               {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageSpec.size":            {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageSpec.aspect_ratio":    {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageSpec.quality":         {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageSpec.background":      {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageSpec.format":          {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageSpec.compression":     {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageSpec.partial_images":  {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.Image.role":                {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.Image.ROLE_INPUT":          {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.Image.ROLE_MASK":           {1, irv1.Loss_CATEGORY_IMAGE},
	"sub2api.ir.v1.ImageData.revised_prompt":  {1, irv1.Loss_CATEGORY_IMAGE},
}

// Since is the minor version a field or enum value came with.
func Since(name protoreflect.FullName) int { return added[name].minor }

// ParseVersion reads "<major>.<minor>".
func ParseVersion(v string) (major, minor int, err error) {
	a, b, ok := strings.Cut(v, ".")
	if ok {
		if major, err = strconv.Atoi(a); err == nil {
			minor, err = strconv.Atoi(b)
		}
	}
	if !ok || err != nil || major < 0 || minor < 0 {
		return 0, 0, fmt.Errorf("irwire: %q is not an IR version", v)
	}
	return major, minor, nil
}

// Negotiate is the version two sides speak: the lower of the two minors.
// Sides of different major versions do not speak (a converter refused with
// ir_version_mismatch).
func Negotiate(ours, theirs string) (string, error) {
	major, minor, err := ParseVersion(ours)
	if err != nil {
		return "", err
	}
	theirMajor, theirMinor, err := ParseVersion(theirs)
	if err != nil {
		return "", err
	}
	if major != theirMajor {
		return "", fmt.Errorf("irwire: IR version %s does not speak %s", ours, theirs)
	}
	return fmt.Sprintf("%d.%d", major, min(minor, theirMinor)), nil
}

// Strip takes out of m (a Request, or any message of the IR) what came
// after the given version, and returns each as a loss at its IR path
// ("messages[3].parts[1].thinking.sealed"). The core calls it on what it
// hands to a converter that negotiated an older version, and puts the
// losses to the account's loss policy.
func Strip(m proto.Message, version string) ([]*irv1.Loss, error) {
	_, minor, err := ParseVersion(version)
	if err != nil {
		return nil, err
	}
	var out []*irv1.Loss
	walk(m.ProtoReflect(), "", func(msg protoreflect.Message, path string) {
		msg.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			at := below(path, string(fd.Name()))
			if a, late := added[fd.FullName()]; late && a.minor > minor {
				msg.Clear(fd)
				out = append(out, &irv1.Loss{Category: a.category, Path: at})
				return true
			}
			if a, late := lateEnum(fd, v); late && a.minor > minor {
				msg.Clear(fd)
				out = append(out, &irv1.Loss{Category: a.category, Path: at})
			}
			return true
		})
	})
	return out, nil
}

// lateEnum reports a singular enum field holding a value that came after
// 1.0.
func lateEnum(fd protoreflect.FieldDescriptor, v protoreflect.Value) (addition, bool) {
	if fd.Enum() == nil || fd.IsList() {
		return addition{}, false
	}
	value := fd.Enum().Values().ByNumber(v.Enum())
	if value == nil {
		return addition{}, false
	}
	a, late := added[value.FullName()]
	return a, late
}

// UnknownLosses returns a loss for every place in m that holds fields this
// library does not know: content of a newer version that a converter built
// with this one cannot have read. The SDK adds them to what a plugin
// converter reports, so the content is not dropped silently.
func UnknownLosses(m proto.Message) []*irv1.Loss {
	var out []*irv1.Loss
	walk(m.ProtoReflect(), "", func(msg protoreflect.Message, path string) {
		if len(msg.GetUnknown()) > 0 {
			out = append(out, &irv1.Loss{Category: categoryAt(path), Path: orPath(path, "request"), Note: "unknown fields of a newer IR version"})
		}
	})
	return out
}

// categoryAt is the loss category of content at an IR path, by what holds
// it.
func categoryAt(path string) irv1.Loss_Category {
	for _, c := range []struct {
		part     string
		category irv1.Loss_Category
	}{
		{"tool", irv1.Loss_CATEGORY_TOOL},
		{"thinking", irv1.Loss_CATEGORY_REASONING},
		{"reasoning", irv1.Loss_CATEGORY_REASONING},
		{"image", irv1.Loss_CATEGORY_IMAGE},
	} {
		if strings.Contains(path, c.part) {
			return c.category
		}
	}
	return irv1.Loss_CATEGORY_OTHER
}

// walk visits m and every message below it, each with its IR path, parents
// first; visit may clear fields of the message it is given.
func walk(m protoreflect.Message, path string, visit func(protoreflect.Message, string)) {
	visit(m, path)
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Message() == nil || fd.IsMap() {
			return true
		}
		at := below(path, string(fd.Name()))
		if !fd.IsList() {
			walk(v.Message(), at, visit)
			return true
		}
		for i := range v.List().Len() {
			walk(v.List().Get(i).Message(), fmt.Sprintf("%s[%d]", at, i), visit)
		}
		return true
	})
}
