package canon

import "encoding/json"

// Platforms of the built-in protocols: the family of a request's ext and of
// the signatures and sealed reasoning its client sent back.
const (
	PlatformOpenAI    = "openai"
	PlatformAnthropic = "anthropic"
	PlatformGemini    = "gemini"
)

// Request is a client request in the protocol-neutral form. Every element
// keeps its client path, so whichever side cannot express it records the
// Loss there.
type Request struct {
	// Platform is the platform of the client protocol, set by the parser.
	Platform string
	// Protocol is the client protocol ("anthropic.messages").
	Protocol string
	// Model is the model as the client named it.
	Model  string
	Stream bool
	// MaxTokens is the client's output limit (0: none) given at MaxPath.
	MaxTokens int64
	MaxPath   string
	// System is the system prompt outside the conversation (Anthropic
	// system, Responses instructions); system and developer messages in the
	// conversation stay in Msgs.
	System   []Part
	Msgs     []Message
	Sampling Sampling
	Service  Service
	// Ext are the scalar members IR v1 does not type, as the client gave
	// them, each under the client's platform.
	Ext       []Ext
	Format    *Format
	Reasoning *Reasoning
	// ReasoningSummary is the reasoning summary the client asked to see
	// (auto, concise, detailed), with or without an effort.
	ReasoningSummary *Param
	// ReasoningOff is the path where the client explicitly turned reasoning
	// off (Anthropic thinking.type disabled) without asking for an effort.
	ReasoningOff string
	Tools        []Tool
	Choice       *Choice
	// LastIsTurn says a conversation ending with an assistant message ends
	// with a finished turn (OpenAI), not with the start of the reply for
	// the model to continue (a prefill: Anthropic, Gemini).
	LastIsTurn bool
}

// Param is a scalar request member under its neutral name (the OpenAI one
// where both exist), with the client path it came from. Value stays as
// decoded (json.Number, bool, string, a list), so a builder writes a number
// as the client wrote it.
type Param struct {
	Name, Path string
	Value      any
}

// Sampling are the sampling parameters of IR v1, each nil when the client
// gave none. Stop is a list of strings.
type Sampling struct {
	Temperature, TopP, TopK           *Param
	Stop, Seed                        *Param
	PresencePenalty, FrequencyPenalty *Param
	ParallelToolCalls                 *Param
}

// Service are the service parameters of IR v1.
type Service struct {
	Tier, CacheKey, SafetyIdentifier *Param
}

// Names of the params with a field of their own in Request.
const (
	ParamTemperature       = "temperature"
	ParamTopP              = "top_p"
	ParamTopK              = "top_k"
	ParamStop              = "stop"
	ParamSeed              = "seed"
	ParamPresencePenalty   = "presence_penalty"
	ParamFrequencyPenalty  = "frequency_penalty"
	ParamParallelToolCalls = "parallel_tool_calls"
	ParamServiceTier       = "service_tier"
	ParamCacheKey          = "prompt_cache_key"
	ParamSafetyIdentifier  = "safety_identifier"
	ParamReasoningSummary  = "reasoning_summary"
)

// Ext is a member outside IR v1, kept under the platform whose client sent
// it. Its name is the client's member name. A typed param the client gave
// twice, or with a value its field cannot hold, is an Ext under the param's
// name.
type Ext struct {
	Platform string
	Param
}

// Message roles. System and developer keep the client's name; a RoleTool
// message holds exactly one tool result part.
const (
	RoleSystem    = "system"
	RoleDeveloper = "developer"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Message is one conversation message.
type Message struct {
	Role  string
	Path  string
	Parts []Part
	// UpstreamID is the upstream's id of the message (a Responses item id):
	// opaque, only for an upstream of the same platform.
	UpstreamID string
}

// PartKind is the kind of a Part.
type PartKind uint8

const (
	PartText PartKind = iota
	PartRefusal
	PartImage
	PartFile
	PartToolCall
	PartToolResult
	// PartThinking is reasoning history: the text the model showed (Text),
	// its signature (Signature) or reasoning only its upstream can read
	// (Sealed), any of them alone.
	PartThinking
)

// Part is one content part of a message. Only the fields of its kind are
// set.
type Part struct {
	Kind PartKind
	Path string
	// Text of a PartText, PartRefusal or PartThinking; a PartFile with a
	// text source.
	Text string
	// Cache is a cache mark on the part: Anthropic cache_control or OpenAI
	// prompt_cache_breakpoint, under that name.
	Cache *Param
	// URL is an image URL (http(s) or data URL) or a file URL.
	URL    string
	FileID string
	// Detail is an image detail other than auto.
	Detail *Param
	// Data is a file's content as a data URL; Filename its name.
	Data, Filename string
	// DeclaredType is the media type the client declared for a URL source;
	// a builder labelling the media falls back to it when the content does
	// not say.
	DeclaredType string
	Call         *Call
	Result       *Result
	// Signature is an upstream reasoning signature of an assistant text,
	// tool call or thinking part, as the upstream issued it.
	Signature string
	// SigPath is where the client gave Signature, when that is not Path; a
	// signature left out is a loss there.
	SigPath string
	// SignedBy is who issued Signature: the client's platform without a
	// binding for one the client sent back as it was, Gemini under the
	// issuing account's binding for one out of a gts1 value.
	SignedBy Signer
	// Sealed is the sealed reasoning of a PartThinking as the client sent
	// it back; SealedBy the platform that sealed it.
	Sealed   json.RawMessage
	SealedBy string
	// GTS1 is the gts1 value the client placed this part's signature in,
	// unchecked.
	GTS1 string
}

// Tool kinds of a Call, a Tool and a reply Block.
const (
	ToolFunction  = "function" // arguments are JSON
	ToolCustom    = "custom"   // arguments are the free-form input
	ToolWebSearch = "web_search"
)

// Call is a tool call: Args is JSON for a function, the free-form input for
// a custom tool.
type Call struct {
	ID, Name, Kind, Args string
}

// Result is a tool result: text, image and file parts.
type Result struct {
	ID      string
	Parts   []Part
	IsError bool
	// ErrorPath is where the client marked the result an error.
	ErrorPath string
	// Unanswering marks a Gemini functionResponse that answers no call of
	// the conversation.
	Unanswering bool
}

// Output format types.
const (
	FormatText       = "text"
	FormatJSONObject = "json_object"
	FormatJSONSchema = "json_schema"
)

// Format is the requested output format.
type Format struct {
	Path              string
	Type              string
	Name, Description string
	Schema            any
	// Strict is set when the client gave it.
	Strict *bool
}

// Reasoning is the requested reasoning.
type Reasoning struct {
	Path string
	// Effort is an OpenAI effort: none, minimal, low, medium, high, xhigh,
	// max.
	Effort string
	// Budget is the client's thinking budget in tokens; 0 when it gave an
	// effort instead.
	Budget int64
}

// Tool is a tool definition.
type Tool struct {
	Path              string
	Kind              string // ToolFunction | ToolCustom | ToolWebSearch
	Name, Description string
	Schema            any // function parameters
	// Details are definition details a target may not carry: strict,
	// cache_control, a custom tool's format, web search options
	// (search_context_size, allowed_domains, blocked_domains, max_uses).
	Details []Param
	// Location is a web search user location: city, country, region,
	// timezone.
	Location map[string]any
}

// Tool choice modes.
const (
	ChoiceAuto     = "auto"
	ChoiceNone     = "none"
	ChoiceRequired = "required"
	ChoiceTool     = "tool"
	ChoiceAllowed  = "allowed"
)

// Choice is a tool choice.
type Choice struct {
	Path string
	Mode string
	// Name of a ChoiceTool choice.
	Name string
	// Allowed names the tools of a ChoiceAllowed choice; AllowedMode is
	// ChoiceAuto or ChoiceRequired.
	Allowed     []string
	AllowedMode string
}
