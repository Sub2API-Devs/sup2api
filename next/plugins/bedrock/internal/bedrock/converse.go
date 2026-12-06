package bedrock

import (
	"context"
	"encoding/json"
	"net/http"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The Converse branch: models that are not Claude (usesConverse) are
// reached through Converse and ConverseStream, whose request and answer are
// Bedrock's own, the same for every model. The account types still serve
// the messages protocol only, so the plugin rewrites both ways, through the
// conversion IR:
//
//	Messages request --messages.Parse--> IR request --converseBody--> Converse request
//	Converse answer  --converseReply---> IR events  --messages.NewWriter--> Messages answer
//
// The two ends are the SDK's built-in messages unit, the one the core
// converts with: nothing of the Messages protocol is written here, and the
// answer handed back is byte for byte what the core's own writer writes,
// which is what the core reads the usage from.
//
// The types below are the JSON of the Converse API (AWS API reference,
// bedrock-runtime Converse and ConverseStream); a []byte is a blob, base64
// in JSON.

// messages is the declared protocol as the client's: its parser and its
// answer writer.
var messages = func() irconv.Inbound {
	in, ok := irconv.BuiltinInbound(ProtocolMessages)
	if !ok {
		panic("bedrock: the SDK has no built-in " + ProtocolMessages)
	}
	return in
}()

// conversion is the context of a conversion call of the attempt in.
func conversion(ctx context.Context, in *pluginv1.ExecuteRequest) *irconv.Context {
	return &irconv.Context{Context: ctx, Protocol: ProtocolMessages, RequestID: in.GetMeta().GetRequestId()}
}

type converseRequest struct {
	Messages        []converseMessage  `json:"messages"`
	System          []converseBlock    `json:"system,omitempty"`
	InferenceConfig *converseInference `json:"inferenceConfig,omitempty"`
	ToolConfig      *converseTools     `json:"toolConfig,omitempty"`
	// Additional are the request fields of the model itself, which Converse
	// passes on (additionalModelRequestFields).
	Additional   map[string]any  `json:"additionalModelRequestFields,omitempty"`
	OutputConfig *converseOutput `json:"outputConfig,omitempty"`
}

// converseOutput is OutputConfig with a text format: the schema travels as
// a JSON string.
type converseOutput struct {
	TextFormat struct {
		Type      string `json:"type"`
		Structure struct {
			JSONSchema converseJSONSchema `json:"jsonSchema"`
		} `json:"structure"`
	} `json:"textFormat"`
}

type converseJSONSchema struct {
	Schema      string `json:"schema"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type converseMessage struct {
	Role    string          `json:"role"`
	Content []converseBlock `json:"content"`
}

// Roles of a Converse message.
const (
	roleUser      = "user"
	roleAssistant = "assistant"
)

// converseBlock is a ContentBlock (and a SystemContentBlock, a
// ToolResultContentBlock: the same union with fewer members): exactly one
// member is set.
type converseBlock struct {
	Text       *string             `json:"text,omitempty"`
	Image      *converseImage      `json:"image,omitempty"`
	Document   *converseDocument   `json:"document,omitempty"`
	ToolUse    *converseToolUse    `json:"toolUse,omitempty"`
	ToolResult *converseToolResult `json:"toolResult,omitempty"`
	Reasoning  *converseReasoning  `json:"reasoningContent,omitempty"`
	CachePoint *converseCachePoint `json:"cachePoint,omitempty"`
}

func textBlock(s string) converseBlock { return converseBlock{Text: &s} }

type converseSource struct {
	Bytes []byte `json:"bytes"`
}

type converseImage struct {
	Format string         `json:"format"`
	Source converseSource `json:"source"`
}

type converseDocument struct {
	Format string         `json:"format"`
	Name   string         `json:"name"`
	Source converseSource `json:"source"`
}

type converseToolUse struct {
	ToolUseID string          `json:"toolUseId"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

type converseToolResult struct {
	ToolUseID string          `json:"toolUseId"`
	Content   []converseBlock `json:"content"`
	// Status is "error" of a failed call, for a model that takes the
	// field (converseModel.resultStatus); a call that worked sends none.
	Status string `json:"status,omitempty"`
}

type converseReasoning struct {
	ReasoningText *converseReasoningText `json:"reasoningText,omitempty"`
}

type converseReasoningText struct {
	Text      string `json:"text"`
	Signature string `json:"signature,omitempty"`
}

type converseCachePoint struct {
	Type string `json:"type"`
}

// cachePoint marks the end of a cached prefix.
func cachePoint() converseBlock {
	return converseBlock{CachePoint: &converseCachePoint{Type: "default"}}
}

type converseInference struct {
	MaxTokens     *int64   `json:"maxTokens,omitempty"`
	Temperature   *float64 `json:"temperature,omitempty"`
	TopP          *float64 `json:"topP,omitempty"`
	StopSequences []string `json:"stopSequences,omitempty"`
}

type converseTools struct {
	Tools      []converseTool      `json:"tools"`
	ToolChoice *converseToolChoice `json:"toolChoice,omitempty"`
}

type converseTool struct {
	ToolSpec *converseToolSpec `json:"toolSpec,omitempty"`
}

type converseToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema converseSchema `json:"inputSchema"`
}

type converseSchema struct {
	JSON json.RawMessage `json:"json"`
}

// converseToolChoice is the ToolChoice union: auto, any, or one tool.
type converseToolChoice struct {
	Auto *struct{}          `json:"auto,omitempty"`
	Any  *struct{}          `json:"any,omitempty"`
	Tool *converseNamedTool `json:"tool,omitempty"`
}

type converseNamedTool struct {
	Name string `json:"name"`
}

// converseUsage is TokenUsage. InputTokens does not count the tokens read
// from or written to the cache, which have their own members (AWS user
// guide, "Prompt caching": "the inputTokens field represents only the
// non-cached input tokens"). CacheDetails splits the written ones by TTL.
type converseUsage struct {
	InputTokens           int64 `json:"inputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	CacheReadInputTokens  int64 `json:"cacheReadInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	CacheDetails          []struct {
		TTL         string `json:"ttl"`
		InputTokens int64  `json:"inputTokens"`
	} `json:"cacheDetails"`
}

// rejected is the end of an attempt whose request the Converse branch
// cannot send, whatever the account: the client's to fix, told as an
// invalid_request_error of the messages protocol.
func rejected(reason string) error {
	cls := &pluginv1.ClassifyErrorResponse{
		Action:       pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT,
		Reason:       "the request cannot be sent through Converse: " + reason,
		ClientStatus: http.StatusBadRequest, ClientErrorType: "invalid_request_error", ClientMessage: reason,
	}
	status, body, _ := canon.ErrorBody(ProtocolMessages, &canon.UpstreamError{Status: http.StatusBadRequest, Type: cls.GetClientErrorType(), Message: reason})
	return pluginsdk.ClassifiedWithAnswer(cls, status, body)
}
