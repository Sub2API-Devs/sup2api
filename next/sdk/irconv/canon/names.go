package canon

// Names the IR gives to what a request holds; the wire mapping
// (sdk/irconv/irwire) knows them by these.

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

// Output format types.
const (
	FormatText       = "text"
	FormatJSONObject = "json_object"
	FormatJSONSchema = "json_schema"
)

// Tool choice modes.
const (
	ChoiceAuto     = "auto"
	ChoiceNone     = "none"
	ChoiceRequired = "required"
	ChoiceTool     = "tool"
	ChoiceAllowed  = "allowed"
)
