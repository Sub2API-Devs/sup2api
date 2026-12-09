package convert

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// A parsed request is built for every account it is tried on: a build
// leaves it as it was. Every golden request, parsed once and built twice,
// gives the upstream request of a fresh parse both times.
func TestBuildLeavesTheRequestWhole(t *testing.T) {
	reg := Default()
	dirs, _ := filepath.Glob(filepath.Join("testdata", "golden", "*~*", "*"))
	n := 0
	for _, dir := range dirs {
		from, to, _ := strings.Cut(filepath.Base(filepath.Dir(dir)), "~")
		conv, _ := reg.Resolve(from, to)
		p, ok := conv.(*pairConverter)
		if st, err := os.Stat(dir); !ok || err != nil || !st.IsDir() {
			continue
		}
		t.Run(from+"~"+to+"/"+filepath.Base(dir), func(t *testing.T) {
			opt := loadCase(t, dir).options()
			body := mustRead(t, filepath.Join(dir, "in.request.json"))
			_, fresh, err := p.Prepare(body, opt)
			if err != nil {
				t.Skip("the request is rejected")
			}
			req, _, err := p.in.Parse(opt.Ctx, ParseInput{Body: body, EndpointID: opt.ClientEndpoint, PathParams: map[string]string{canon.ParamModel: opt.Model}, Signature: Signatures})
			if err != nil {
				t.Fatal(err)
			}
			var first *Built
			for i := range 2 {
				built, err := p.out.Build(opt.Ctx, req, BuildOptions{UpstreamModel: opt.UpstreamModel, Fetch: opt.Fetch, ClaudeDefaultMaxTokens: opt.ClaudeDefaultMaxTokens})
				if err != nil {
					t.Fatalf("build %d: %v", i+1, err)
				}
				if !bytes.Equal(built.Body, fresh) {
					t.Fatalf("build %d differs from the build of a fresh parse:\n%s\nfresh:\n%s", i+1, built.Body, fresh)
				}
				if first == nil {
					first = built
				} else if !reflect.DeepEqual(first.Losses, built.Losses) {
					t.Errorf("losses of the second build %v, of the first %v", built.Losses, first.Losses)
				}
			}
			n++
		})
	}
	if n == 0 {
		t.Fatal("no golden request was built")
	}
}

// Whatever conversation a parse gives (a plugin's may give any), every
// built-in protocol builds a request its upstream takes: the rules of
// normalize leave nothing its validator rejects.
func TestBuiltRequestsOfOddConversationsAreValid(t *testing.T) {
	text := func(i int, s string) canon.Part { return canon.Part{Kind: canon.PartText, Path: at(i), Text: s} }
	user := func(i int, s string) canon.Message {
		return canon.Message{Role: canon.RoleUser, Path: at(i), Parts: []canon.Part{text(i, s)}}
	}
	// calls are ids; "id:" is a call without a name.
	assistant := func(i int, s string, calls ...string) canon.Message {
		m := canon.Message{Role: canon.RoleAssistant, Path: at(i)}
		if s != "" {
			m.Parts = append(m.Parts, text(i, s))
		}
		for _, id := range calls {
			name := "f"
			if rest, ok := strings.CutSuffix(id, ":"); ok {
				id, name = rest, ""
			}
			m.Parts = append(m.Parts, canon.Part{Kind: canon.PartToolCall, Path: at(i), Call: &canon.Call{ID: id, Name: name, Kind: canon.ToolFunction, Args: "{}"}})
		}
		return m
	}
	result := func(i int, id, s string) canon.Message {
		return canon.Message{Role: canon.RoleTool, Path: at(i), Parts: []canon.Part{{Kind: canon.PartToolResult, Path: at(i),
			Result: &canon.Result{ID: id, Parts: []canon.Part{text(i, s)}}}}}
	}
	cases := map[string][]canon.Message{
		"an id used again":             {user(0, "go"), assistant(1, "", "call_0"), result(2, "call_0", "one"), assistant(3, "", "call_0", "call_0"), result(4, "call_0", "two"), result(5, "call_0", "three")},
		"a call without a name":        {user(0, "go"), assistant(1, "calling", "a", "n:"), result(2, "n", "N"), result(3, "a", "A"), assistant(4, "", "m:"), result(5, "m", "M")},
		"an empty assistant turn":      {user(0, "go"), {Role: canon.RoleAssistant, Path: at(1)}, assistant(2, ""), user(3, "hello?")},
		"parallel calls split in two":  {user(0, "go"), assistant(1, "", "a"), assistant(2, "", "b"), result(3, "b", "B"), result(4, "a", "A")},
		"a result without its call":    {user(0, "go"), result(1, "gone", "late"), user(2, "and?")},
		"a call nobody answered":       {user(0, "go"), assistant(1, "", "a"), user(2, "never mind")},
		"a result answered twice":      {user(0, "go"), assistant(1, "", "a"), result(2, "a", "A"), result(3, "a", "again")},
		"starts and ends with a model": {assistant(0, "hello"), user(1, "hi"), assistant(2, "so")},
	}
	for name, msgs := range cases {
		for _, p := range canon.Builtins() {
			if p.Task != canon.TaskGenerate || p.Outbound == nil {
				continue
			}
			req := &canon.Request{Model: "m", Platform: canon.PlatformOpenAI, Protocol: canon.ProtocolChat, LastIsTurn: true, Msgs: msgs,
				Tools: []canon.Tool{{Path: "tools[0]", Kind: canon.ToolFunction, Name: "f", Schema: map[string]any{"type": "object"}}}}
			built, err := p.Outbound.Build(context.Background(), req, BuildOptions{UpstreamModel: conformanceUpstreamModel[canon.PlatformOf(p.Name)]})
			if err != nil {
				t.Errorf("%s to %s: %v", name, p.Name, err)
				continue
			}
			if lines := validateUpstream(p.Name, built.Body); len(lines) > 0 {
				t.Errorf("%s: %s rejects the request: %v\n%s", name, p.Name, lines, built.Body)
			}
		}
	}
}

func at(i int) string { return "m[" + string(rune('0'+i)) + "]" }
