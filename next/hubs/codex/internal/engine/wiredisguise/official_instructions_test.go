package wiredisguise

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// wrappedOpenings and trackOneOpenings are the first lines of every base prompt in the openai/codex history. Only the second
// group picks a layout, see isOfficialCodexBaseInstructions.
var (
	wrappedOpenings = []string{
		"You are GPT-5.1 running in the Codex CLI, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.",
		"You are GPT-5.2 running in the Codex CLI, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.",
		"You are Swiftfox. You are running as a coding agent in the Codex CLI on a user's computer.\n\n## Overall",
		"You are operating as and within the Codex CLI, an open-source, terminal-based agentic coding assistant built by OpenAI. It wraps OpenAI models",
		"You are operating as and within the Codex CLI, a terminal-based agentic coding assistant built by OpenAI. It wraps OpenAI models",
		"Please resolve the user's task by editing and testing the code files in your current code execution session.\nYou are a deployed coding agent.",
	}
	trackOneOpenings = []string{
		"You are a coding agent running in the Codex CLI, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.",
		"You are Codex, based on GPT-5. You are running as a coding agent in the Codex CLI on a user's computer.",
		"You are Codex, a coding agent based on GPT-5. You and the user share the same workspace",
		"You are Codex, a coding agent based on GPT-5. You and the user share one workspace",
		"You are Codex, an agent based on GPT-5. You and the user share one workspace",
		"You are Codex, an agent based on GPT-6. You and the user share one workspace",
		"You are Codex, an agent based on GPT-6. You and the user share a workspace",
	}
)

func userInput(text string) string {
	return `{"type":"message","role":"user","content":[{"type":"input_text","text":` + strconv.Quote(text) + `}]}`
}

func TestEveryOfficialOpeningIsOfficial(t *testing.T) {
	for _, opening := range append(append([]string{}, wrappedOpenings...), trackOneOpenings...) {
		for _, lead := range []string{"", "\n  "} {
			base := lead + opening + "\n" + localText
			for _, ws := range []bool{false, true} {
				for _, input := range []string{`[` + userInput(localText) + `]`, userInput(localText), strconv.Quote(localText)} {
					got := shapeClientTurn(t, nativeProtocol(ws), ws, nil,
						`{"model":"gpt-6.2-astra","reasoning":{"summary":"auto"},"instructions":`+strconv.Quote(base)+`,"input":`+input+`}`)
					if !environmentNormalized(got) || countText(got.Get("input"), base) != 1 ||
						got.Get("stream_options").Raw != `{"reasoning_summary_delivery":"sequential_cutoff"}` {
						t.Errorf("%.60q (ws=%v): sent %s", base, ws, got.Raw)
					}
				}
			}
		}
	}
}

func TestSimilarOpeningsAreNotOfficial(t *testing.T) {
	bodies := map[string]string{}
	for _, instructions := range []string{
		"You are GPT-5.1, a helpful assistant",
		"You are GPT-5.1 running in my editor, a terminal-based coding assistant.",
		"You are GPT-5.3 running in the Codex CLI, a terminal-based coding assistant.",
		"You are GPT-5.2",
		"You are Swiftfox, a helpful assistant.",
		"You are operating as and within the Acme CLI, a terminal-based agentic coding assistant built by OpenAI.",
		"Please resolve the user's task by editing the files.",
		"You are Codexter, a coding agent.",
		"You are a coding agent running in the Acme CLI.",
		"you are gpt-5.1 running in the codex cli, a terminal-based coding assistant.",
		"Act as a reviewer. " + wrappedOpenings[0],
	} {
		bodies[instructions] = `"instructions":` + strconv.Quote(instructions) + `,"input":[` + userInput(localText) + `]`
	}
	for _, opening := range wrappedOpenings { // official, but not at the top level
		developer := strings.Replace(userInput(opening), `"user"`, `"developer"`, 1)
		bodies["input: "+opening] = `"input":[` + developer + `,` + userInput(localText) + `]`
	}
	for name, fields := range bodies {
		for _, ws := range []bool{false, true} {
			got := shapeClientTurn(t, nativeProtocol(ws), ws, nil, `{"model":"gpt-6.2-astra","reasoning":{"summary":"auto"},`+fields+`}`)
			if countText(got.Get("input"), localText) != 1 || got.Get("stream_options").Exists() {
				t.Errorf("%q (ws=%v): sent %s", name, ws, got.Raw)
			}
		}
	}
}

// derivedValue matches the ids and times derived from the text or drawn at random.
var derivedValue = regexp.MustCompile(`\b[0-9]{10}(\.[0-9]+)?\b|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// The openings added for the official check must not move a request to another layout. At the top level every prompt has the
// same one; in a developer message only the openings the layout knows become base instructions.
func TestOfficialOpeningsKeepTheirLayout(t *testing.T) {
	const (
		custom = "Act as a reviewer."
		sentAs = `"role":"developer","content":[{"type":"input_text","text":TEXT}],"internal_chat_message_metadata_passthrough":{`
		base   = `"content_item_kinds":["model.base_instructions"]`
	)
	layout := func(ws bool, model, position, text string) string {
		quoted := strconv.Quote(text)
		fields := `"instructions":` + quoted + `,"input":[` + userInput("hi") + `]`
		if position == "input" {
			fields = `"input":[{"type":"message","role":"developer","content":` + quoted + `},` + userInput("hi") + `]`
		}
		got := shapeClientTurn(t, nativeProtocol(ws), ws, nil,
			`{"model":"`+model+`","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}],`+fields+`}`)
		return strings.ReplaceAll(derivedValue.ReplaceAllString(got.Raw, "DERIVED"), string(marshalJSONNoEscape(text)), "TEXT")
	}
	for _, model := range []string{"gpt-6.2-astra", "gpt-5.4"} {
		for _, ws := range []bool{false, true} {
			topLevel, developer := layout(ws, model, "instructions", custom), layout(ws, model, "input", custom)
			if !strings.Contains(topLevel, sentAs+base) || !strings.Contains(developer, sentAs) || strings.Contains(developer, base) {
				t.Errorf("%s (ws=%v): custom instructions sent as\n%s\n%s", model, ws, topLevel, developer)
			}
			for _, opening := range wrappedOpenings {
				if got := layout(ws, model, "input", opening); got != developer {
					t.Errorf("%s (ws=%v) %.60q in a developer message:\n got %s\nwant %s", model, ws, opening, got, developer)
				}
			}
			for _, opening := range trackOneOpenings {
				if got := layout(ws, model, "input", opening); !strings.Contains(got, sentAs+base) {
					t.Errorf("%s (ws=%v) %.60q in a developer message: sent %s", model, ws, opening, got)
				}
			}
			for _, opening := range append(append([]string{}, wrappedOpenings...), trackOneOpenings...) {
				if got := layout(ws, model, "instructions", opening); got != topLevel {
					t.Errorf("%s (ws=%v) %.60q at the top level:\n got %s\nwant %s", model, ws, opening, got, topLevel)
				}
			}
		}
	}
}
