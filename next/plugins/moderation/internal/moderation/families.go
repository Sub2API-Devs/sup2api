package moderation

import (
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/providers/openai"
)

// Protocol families: which fields carry the client's content (CONTRACTS
// §72.4). The choice follows the client protocol of the request, and for
// openai.images its client endpoint (an edit carries input images, a
// generation only its prompt), never which fields happen to be present, so
// a Responses request with a decoy "messages" array is still read from
// input / instructions.
const (
	familyAnthropic  = "anthropic"
	familyChat       = "chat"
	familyResponses  = "responses"
	familyGemini     = "gemini"
	familyImages     = "images"
	familyImageEdits = "image_edits"
)

var protocolFamilies = map[string]string{
	"anthropic.messages":  familyAnthropic,
	"openai.chat":         familyChat,
	"openai.responses":    familyResponses,
	"openai.responses_ws": familyResponses,
	"gemini.generate":     familyGemini,
	"openai.images":       familyImages,
}

// ModeratedProtocols are the protocols whose content is moderated (the
// moderation hook's match.protocols).
var ModeratedProtocols = []string{
	"anthropic.messages", "openai.chat", "openai.responses", "openai.responses_ws", "gemini.generate", "openai.images",
}

// imageEditsPath is the client endpoint (meta.endpoint, its path pattern)
// of an image edit, the endpoint of openai.images whose body has input
// images (CONTRACTS §156).
var imageEditsPath = func() string {
	e, _ := platforms.Endpoint("openai", openai.EndpointImagesEdits)
	return e.Path
}()

// familyOf is the family of a request of protocol at the client endpoint.
func familyOf(protocol, endpoint string) string {
	if f := protocolFamilies[protocol]; f != familyImages || endpoint != imageEditsPath {
		return f
	}
	return familyImageEdits
}

// fieldReader reads a hook field (Field*) as JSON.
type fieldReader func(name string) gjson.Result

// familyReaders read the content of a request of each family.
var familyReaders = map[string]func(*extractor, fieldReader){
	familyAnthropic:  (*extractor).anthropic,
	familyChat:       (*extractor).chat,
	familyResponses:  (*extractor).responses,
	familyGemini:     (*extractor).gemini,
	familyImages:     (*extractor).imagePrompt,
	familyImageEdits: (*extractor).imageEdit,
}

// extractPieces reads every client-controllable text and image of a request
// of protocol at the client endpoint (CONTRACTS §72.4): messages of every
// role, the system prompt or instructions, tool calls and results,
// documents, tool definitions. moderated=false: the protocol carries
// nothing the plugin moderates.
func extractPieces(protocol, endpoint string, f map[string]string) (pieces []piece, moderated bool) {
	read, ok := familyReaders[familyOf(protocol, endpoint)]
	if !ok {
		return nil, false
	}
	var e extractor
	read(&e, func(name string) gjson.Result { return gjson.Parse(f[name]) })
	return e.pieces, true
}

func (e *extractor) anthropic(get fieldReader) {
	e.content(RoleSystem, get(FieldSystem))
	for _, m := range arr(get(FieldMessages)) {
		e.content(roleOf(m.Get("role").String()), m.Get("content"))
	}
	e.tools(get(FieldTools))
}

func (e *extractor) chat(get fieldReader) {
	for _, m := range arr(get(FieldMessages)) {
		e.content(roleOf(m.Get("role").String()), m.Get("content"))
		for _, tc := range arr(m.Get("tool_calls")) {
			e.jsonText(RoleAssistant, tc.Get("function.arguments"))
		}
		e.jsonText(RoleAssistant, m.Get("function_call.arguments"))
	}
	e.tools(get(FieldTools))
}

func (e *extractor) responses(get fieldReader) {
	e.responsesInput(RoleSystem, get(FieldInstructions))
	e.responsesInput(RoleUser, get(FieldInput))
	e.tools(get(FieldTools))
}

func (e *extractor) gemini(get fieldReader) {
	si := get(FieldSystemInstruction)
	if !si.Exists() {
		si = get(FieldSystemInstruction2)
	}
	if si.Type == gjson.String {
		e.text(RoleSystem, si.Str)
	} else {
		e.geminiParts(RoleSystem, si.Get("parts"))
	}
	for _, c := range arr(get(FieldContents)) {
		e.geminiParts(geminiRole(c.Get("role").String()), c.Get("parts"))
	}
	e.tools(get(FieldTools))
}

// imagePrompt reads an image generation: its prompt.
func (e *extractor) imagePrompt(get fieldReader) {
	e.content(RoleUser, get(FieldPrompt))
}

// imageEdit reads a JSON image edit: the prompt and the input images
// (images: [{image_url | file_id}]; a file_id is not readable).
func (e *extractor) imageEdit(get fieldReader) {
	e.imagePrompt(get)
	for _, img := range arr(get(FieldImages)) {
		e.image(RoleUser, imageFromURL(img.Get("image_url").String()))
	}
}
