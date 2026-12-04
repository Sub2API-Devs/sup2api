package bedrock

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
)

// converseBody turns a Messages body into the Converse request of model
// id. What Converse cannot carry for any account is the client's to fix
// (rejected): a tool the model does not run itself, an image or a document
// given by URL (the plugin fetches nothing: an address the client names is
// not one the core should call), a media type Converse has no format for.
func converseBody(ctx *irconv.Context, body []byte, id string) ([]byte, error) {
	req, losses, err := messages.Parse(ctx, body)
	if reject := (*irconv.Reject)(nil); errors.As(err, &reject) {
		return nil, rejected(reject.Reason)
	}
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	for _, loss := range losses {
		// A tool the parser has no place for is one of Anthropic's own.
		if loss.GetCategory() == irv1.Loss_CATEGORY_TOOL {
			return nil, rejected(fmt.Sprintf("%s: this model does not support the tool", loss.GetPath()))
		}
	}
	b := converseBuilder{model: converseModelOf(id)}
	out, err := b.request(req)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return raw, nil
}

// converseBuilder writes one Converse request from an IR request.
type converseBuilder struct {
	model converseModel
	// documents counts the documents named so far.
	documents int
}

func (b *converseBuilder) request(req *irv1.Request) (*converseRequest, error) {
	out := &converseRequest{}
	for _, part := range req.GetSystem() {
		out.System = b.appendText(out.System, part)
	}
	for _, m := range req.GetMessages() {
		if role := m.GetRole(); role == irv1.Message_ROLE_SYSTEM || role == irv1.Message_ROLE_DEVELOPER {
			for _, part := range m.GetParts() {
				out.System = b.appendText(out.System, part)
			}
			continue
		}
		blocks, err := b.blocks(m.GetParts())
		if err != nil {
			return nil, err
		}
		out.Messages = appendMessage(out.Messages, converseRole(m.GetRole()), blocks)
	}
	tools, err := converseToolConfig(req.GetTools(), req.GetToolChoice(), toolsCalled(out.Messages))
	if err != nil {
		return nil, err
	}
	out.ToolConfig = tools
	out.InferenceConfig = converseInferenceOf(req.GetSampling())
	out.OutputConfig = converseOutputOf(req.GetFormat())
	b.model.tune(out, req)
	return out, nil
}

// converseRole is the role a message has in Converse, which knows two: a
// tool's result is content of the user's turn.
func converseRole(role irv1.Message_Role) string {
	if role == irv1.Message_ROLE_ASSISTANT {
		return roleAssistant
	}
	return roleUser
}

// appendMessage adds blocks as the next message of role. Converse wants the
// roles to alternate, so consecutive messages of one role (a tool result
// and the user's text after it) become one. A message left without content
// is left out.
func appendMessage(msgs []converseMessage, role string, blocks []converseBlock) []converseMessage {
	switch n := len(msgs); {
	case len(blocks) == 0:
		return msgs
	case n > 0 && msgs[n-1].Role == role:
		msgs[n-1].Content = append(msgs[n-1].Content, blocks...)
		return msgs
	}
	return append(msgs, converseMessage{Role: role, Content: blocks})
}

// appendText adds a text part, and the cache point of a marked one for a
// model that caches. Converse refuses a blank text block; the mark of a
// blank part still ends the prefix before it.
func (b *converseBuilder) appendText(blocks []converseBlock, part *irv1.Part) []converseBlock {
	text := part.GetText().GetText()
	if part.GetRefusal() != nil {
		text = part.GetRefusal().GetText()
	}
	if strings.TrimSpace(text) != "" {
		blocks = append(blocks, textBlock(text))
	}
	return b.appendCachePoint(blocks, part)
}

func (b *converseBuilder) appendCachePoint(blocks []converseBlock, part *irv1.Part) []converseBlock {
	if part.GetCache() == nil || !b.model.cachePoints || len(blocks) == 0 || blocks[len(blocks)-1].CachePoint != nil {
		return blocks
	}
	return append(blocks, cachePoint())
}

// blocks are the content blocks of a message's parts. Reasoning history is
// left out: what a client sends back was signed for another model, and
// these models take a conversation without it.
func (b *converseBuilder) blocks(parts []*irv1.Part) ([]converseBlock, error) {
	var out []converseBlock
	for _, part := range parts {
		switch kind := part.GetKind().(type) {
		case *irv1.Part_Text, *irv1.Part_Refusal:
			out = b.appendText(out, part)
			continue
		case *irv1.Part_Thinking:
			continue
		case *irv1.Part_Image:
			image, err := converseImageOf(kind.Image, part.GetSrc())
			if err != nil {
				return nil, err
			}
			out = append(out, converseBlock{Image: image})
		case *irv1.Part_File:
			doc, err := b.document(kind.File, part.GetSrc())
			if err != nil {
				return nil, err
			}
			out = append(out, converseBlock{Document: doc})
		case *irv1.Part_ToolCall:
			out = append(out, converseBlock{ToolUse: &converseToolUse{
				ToolUseID: kind.ToolCall.GetCallId(), Name: kind.ToolCall.GetName(), Input: jsonObject(kind.ToolCall.GetArgs()),
			}})
		case *irv1.Part_ToolResult:
			content, err := b.blocks(kind.ToolResult.GetParts())
			if err != nil {
				return nil, err
			}
			result := &converseToolResult{ToolUseID: kind.ToolResult.GetCallId(), Content: resultContent(content)}
			if kind.ToolResult.GetIsError() && b.model.resultStatus {
				result.Status = "error"
			}
			out = append(out, converseBlock{ToolResult: result})
		}
		out = b.appendCachePoint(out, part)
	}
	return out, nil
}

// emptyResult stands for the content of a tool result that has none.
const emptyResult = "(no content)"

// resultContent is the content of a tool result, which has no cache point
// of its own. The member is required and Converse takes no blank text, so
// a result with nothing to say - none at all, or blank text alone - says
// emptyResult.
func resultContent(blocks []converseBlock) []converseBlock {
	out := make([]converseBlock, 0, len(blocks))
	for _, block := range blocks {
		if block.CachePoint == nil {
			out = append(out, block)
		}
	}
	if len(out) == 0 {
		out = append(out, textBlock(emptyResult))
	}
	return out
}

// toolsCalled are the names of the tools the conversation called, in
// order, each once.
func toolsCalled(msgs []converseMessage) []string {
	var names []string
	for _, m := range msgs {
		for _, block := range m.Content {
			if use := block.ToolUse; use != nil && !slices.Contains(names, use.Name) {
				names = append(names, use.Name)
			}
		}
	}
	return names
}

// jsonObject is the arguments of a tool call as a JSON value: an object
// without members when the call has none.
func jsonObject(args string) json.RawMessage {
	if !json.Valid([]byte(args)) {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(args)
}

// imageFormats and documentFormats are the formats of Converse by the media
// type a Messages request declares.
var (
	imageFormats = map[string]string{"image/png": "png", "image/jpeg": "jpeg", "image/gif": "gif", "image/webp": "webp"}

	documentFormats = map[string]string{
		"application/pdf": "pdf", "text/plain": "txt", "text/csv": "csv", "text/html": "html", "text/markdown": "md",
		"application/msword": "doc", "application/vnd.openxmlformats-officedocument.wordprocessingml.document": "docx",
		"application/vnd.ms-excel": "xls", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet": "xlsx",
	}
)

// base64Only refuses content the request does not carry itself.
func base64Only(src, what string) error {
	return rejected(fmt.Sprintf("%s: this model takes %s as base64 content only, not by URL or file id", src, what))
}

func converseImageOf(image *irv1.Image, src string) (*converseImage, error) {
	if len(image.GetData()) == 0 {
		return nil, base64Only(src, "an image")
	}
	format, ok := imageFormats[strings.ToLower(image.GetMediaType())]
	if !ok {
		return nil, rejected(fmt.Sprintf("%s: this model takes no image of type %q", src, image.GetMediaType()))
	}
	return &converseImage{Format: format, Source: converseSource{Bytes: image.GetData()}}, nil
}

// documentNameRefused matches what a document's name may not hold: Converse
// takes letters, digits, single spaces, hyphens, parentheses and square
// brackets.
var documentNameRefused = regexp.MustCompile(`[^A-Za-z0-9\-()\[\]]+`)

// document is a file as a Converse document. Converse requires a name; a
// file without one, or whose name holds nothing Converse takes, is named by
// its place in the request.
func (b *converseBuilder) document(file *irv1.File, src string) (*converseDocument, error) {
	if len(file.GetData()) == 0 {
		return nil, base64Only(src, "a document")
	}
	format, ok := documentFormats[strings.ToLower(file.GetMediaType())]
	if !ok {
		return nil, rejected(fmt.Sprintf("%s: this model takes no document of type %q", src, file.GetMediaType()))
	}
	b.documents++
	name := strings.TrimSpace(documentNameRefused.ReplaceAllString(file.GetFilename(), " "))
	if name == "" {
		name = fmt.Sprintf("document-%d", b.documents)
	}
	return &converseDocument{Format: format, Name: name, Source: converseSource{Bytes: file.GetData()}}, nil
}

// emptySchema is the input schema of a tool declared with none, or with
// one that says nothing.
var emptySchema = json.RawMessage(`{"type":"object"}`)

// converseToolConfig are the tools the model may call. Converse runs none
// itself, so only function tools pass. "auto" is its default and is left
// unsaid, since not every model takes the member.
//
// A choice of "none" sends no tools at all, the one way Converse has to
// say it - unless the conversation holds tool calls (called): Bedrock
// refuses toolUse and toolResult blocks in a request that defines no
// toolConfig. The tools are then sent without a choice, and the ones the
// client no longer declares are declared by name, taking any input. Such a
// request cannot tell the model to call none.
func converseToolConfig(tools []*irv1.Tool, choice *irv1.ToolChoice, called []string) (*converseTools, error) {
	none := choice.GetMode() == irv1.ToolChoice_MODE_NONE
	if len(called) == 0 && (len(tools) == 0 || none) {
		return nil, nil
	}
	out := &converseTools{}
	for _, name := range called {
		if !slices.ContainsFunc(tools, func(t *irv1.Tool) bool { return t.GetName() == name }) {
			out.Tools = append(out.Tools, converseTool{ToolSpec: &converseToolSpec{Name: name, InputSchema: converseSchema{JSON: emptySchema}}})
		}
	}
	for _, tool := range tools {
		if tool.GetKind() != irv1.ToolKind_TOOL_KIND_FUNCTION {
			return nil, rejected(fmt.Sprintf("%s: this model does not support the tool", tool.GetSrc()))
		}
		schema := json.RawMessage(tool.GetSchemaJson())
		if len(gjson.ParseBytes(schema).Map()) == 0 {
			schema = emptySchema
		}
		out.Tools = append(out.Tools, converseTool{ToolSpec: &converseToolSpec{
			Name: tool.GetName(), Description: tool.GetDescription(), InputSchema: converseSchema{JSON: schema},
		}})
	}
	if len(tools) == 0 {
		// Nothing the client offers now: there is no choice to make.
		return out, nil
	}
	switch choice.GetMode() {
	case irv1.ToolChoice_MODE_REQUIRED:
		out.ToolChoice = &converseToolChoice{Any: &struct{}{}}
	case irv1.ToolChoice_MODE_TOOL:
		out.ToolChoice = &converseToolChoice{Tool: &converseNamedTool{Name: choice.GetName()}}
	}
	return out, nil
}

// converseInferenceOf are the sampling parameters every model shares; nil
// when the client set none.
func converseInferenceOf(s *irv1.Sampling) *converseInference {
	if s == nil {
		return nil
	}
	out := converseInference{MaxTokens: s.MaxTokens, Temperature: s.Temperature, TopP: s.TopP, StopSequences: s.GetStop()}
	if out.MaxTokens == nil && out.Temperature == nil && out.TopP == nil && len(out.StopSequences) == 0 {
		return nil
	}
	return &out
}

// converseModel is what a model takes beyond the request every model
// shares. Converse passes a model's own parameters on in
// additionalModelRequestFields under the model's own names, so they go by
// vendor; what a model has no parameter for is left out.
type converseModel struct {
	// cachePoints: the model caches a prompt prefix at a cachePoint block
	// in system and messages (AWS user guide, "Prompt caching": the Nova
	// models, with the default TTL only).
	cachePoints bool
	// resultStatus: the model takes the status of a tool result (AWS API
	// reference, ToolResultBlock: Amazon Nova and Claude only).
	resultStatus bool
	// topK names the model's top-k parameter.
	topK func(k int64) map[string]any
	// effort: the model reasons on request, by an effort of low, medium
	// or high (Nova 2, reasoningConfig).
	effort bool
}

// Vendors of model ids (modelVendor).
const (
	vendorAmazon  = "amazon"
	vendorCohere  = "cohere"
	vendorMistral = "mistral"
)

// nova2 is in the id of every Nova 2 model ("amazon.nova-2-lite-v1:0").
const nova2 = "nova-2-"

func converseModelOf(id string) converseModel {
	switch modelVendor(id) {
	case vendorAmazon:
		// AWS Nova user guide, "Using the Converse API": topK goes inside
		// an inferenceConfig of the additional fields.
		return converseModel{cachePoints: true, resultStatus: true, effort: strings.Contains(id, nova2),
			topK: func(k int64) map[string]any { return map[string]any{"inferenceConfig": map[string]any{"topK": k}} }}
	case vendorCohere:
		return converseModel{topK: func(k int64) map[string]any { return map[string]any{"k": k} }}
	case vendorMistral:
		return converseModel{topK: func(k int64) map[string]any { return map[string]any{"top_k": k} }}
	}
	return converseModel{}
}

// novaEffort is the maxReasoningEffort of an effort the client asked for;
// "" asks for no reasoning.
func novaEffort(r *irv1.Reasoning) string {
	switch effort := r.GetEffort(); {
	case r == nil, r.GetOff(), effort == irv1.Reasoning_EFFORT_UNSPECIFIED, effort == irv1.Reasoning_EFFORT_NONE:
		return ""
	case effort <= irv1.Reasoning_EFFORT_LOW:
		return "low"
	case effort == irv1.Reasoning_EFFORT_MEDIUM:
		return "medium"
	}
	return "high"
}

// tune sets what the request has for the model alone: its top-k and its
// reasoning. Nova 2 refuses temperature, topP, topK and maxTokens next to
// the high effort (AWS Nova 2 user guide, "Extended thinking"), so they
// leave for it. Reasoning asked of a model that has no parameter for it is
// left out: the model answers without.
func (m converseModel) tune(out *converseRequest, req *irv1.Request) {
	effort := ""
	if m.effort {
		effort = novaEffort(req.GetReasoning())
	}
	high := effort == "high"
	if s := req.GetSampling(); s != nil && s.TopK != nil && m.topK != nil && !high {
		out.Additional = m.topK(*s.TopK)
	}
	if effort == "" {
		return
	}
	if out.Additional == nil {
		out.Additional = map[string]any{}
	}
	out.Additional["reasoningConfig"] = map[string]any{"type": "enabled", "maxReasoningEffort": effort}
	if high && out.InferenceConfig != nil {
		out.InferenceConfig = converseInferenceOf(&irv1.Sampling{Stop: out.InferenceConfig.StopSequences})
	}
}

// converseOutputOf asks for an answer that fits a JSON schema, the one
// output format Converse has; nil for any other.
func converseOutputOf(f *irv1.Format) *converseOutput {
	if f.GetType() != irv1.Format_TYPE_JSON_SCHEMA || len(f.GetSchemaJson()) == 0 {
		return nil
	}
	out := &converseOutput{}
	out.TextFormat.Type = "json_schema"
	out.TextFormat.Structure.JSONSchema = converseJSONSchema{Schema: string(f.GetSchemaJson()), Name: f.GetName(), Description: f.GetDescription()}
	return out
}
