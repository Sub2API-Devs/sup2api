package convert

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// The request conversions between OpenAI chat, OpenAI responses and
// Anthropic messages (CONVERT-MATRIX §9) share one protocol-neutral request
// form: a parser per client protocol reads the body into a canonReq, a
// builder per upstream protocol writes it out. Every element keeps its
// client path, so whichever side cannot express it records the Loss there.
//
//   - A parser only reads: it maps what the request form can hold, records
//     a Loss for what it cannot (unknown members, hosted tools, ...), and
//     fails with RequestError when the request cannot be expressed at all.
//     Reasoning history is read too (partThinking); what becomes of it is
//     not the parser's to decide.
//   - leaveOut then takes out what no built-in builder writes yet, at the
//     client's path.
//   - A builder takes what its protocol expresses. Scalar parameters are
//     recorded with param: the ones of IR v1 in the typed fields of
//     canonReq (sampling, service, reasoningSummary), the rest in ext
//     under the client's platform. A builder takes the ones it knows and
//     every param left over is an "other" loss.
//
// The form follows IR v1 (the Request of sub2api.ir.v1): what the wire
// format types, this form names.

// canonReq is a client request in the protocol-neutral form.
type canonReq struct {
	// platform is the platform of the client protocol (platformOpenAI,
	// ...), set by the parser: the family of ext and of the signatures and
	// sealed reasoning the client sent back.
	platform string
	// protocol is the client protocol, e.g. "anthropic.messages"
	// (canonRequest sets it: two protocols may share a parser).
	protocol string
	model    string
	stream   bool
	// maxTokens is the client's output limit (0: none) given at maxPath.
	maxTokens int64
	maxPath   string
	// system is the system prompt outside the conversation (Anthropic
	// system, Responses instructions); system and developer messages in the
	// conversation stay in msgs.
	system   []canonPart
	msgs     []canonMsg
	sampling canonSampling
	service  canonService
	// ext are the scalar members IR v1 does not type, as the client gave
	// them, each under the client's platform.
	ext       []canonExt
	format    *canonFormat
	reasoning *canonReasoning
	// reasoningSummary is the reasoning summary the client asked to see
	// (auto, concise, detailed), with or without an effort.
	reasoningSummary *canonParam
	// reasoningOff is the path where the client explicitly turned reasoning
	// off (Anthropic thinking.type disabled) without asking for an effort;
	// only a builder that can switch thinking off (Gemini) reads it.
	reasoningOff string
	tools        []canonTool
	choice       *canonChoice
	// resp carries what the response side needs (includeUsage,
	// legacyFunctions); builders add theirs.
	resp respOpts
}

// canonParam is a scalar request member under its neutral name (the OpenAI
// one where both exist), with the client path it came from.
type canonParam struct {
	name, path string
	value      any
	taken      bool
}

// canonSampling are the sampling parameters of IR v1, each nil when the
// client gave none. Values stay as decoded (json.Number, bool, a list of
// strings for stop), so a builder writes a number as the client wrote it.
type canonSampling struct {
	temperature, topP, topK           *canonParam
	stop, seed                        *canonParam
	presencePenalty, frequencyPenalty *canonParam
	parallelToolCalls                 *canonParam
}

// canonService are the service parameters of IR v1.
type canonService struct {
	tier, cacheKey, safetyIdentifier *canonParam
}

// canonExt is a member outside IR v1, kept under the platform whose client
// sent it. Its name is the client's member name.
type canonExt struct {
	platform string
	canonParam
}

// typedParams are the names of the params with a field of their own.
var typedParams = []string{"temperature", "top_p", "top_k", "stop", "seed", "presence_penalty", "frequency_penalty",
	"parallel_tool_calls", "service_tier", "prompt_cache_key", "safety_identifier", "reasoning_summary"}

// typed returns the field of the param called name, nil for an ext.
func (c *canonReq) typed(name string) **canonParam {
	switch name {
	case "temperature":
		return &c.sampling.temperature
	case "top_p":
		return &c.sampling.topP
	case "top_k":
		return &c.sampling.topK
	case "stop":
		return &c.sampling.stop
	case "seed":
		return &c.sampling.seed
	case "presence_penalty":
		return &c.sampling.presencePenalty
	case "frequency_penalty":
		return &c.sampling.frequencyPenalty
	case "parallel_tool_calls":
		return &c.sampling.parallelToolCalls
	case "service_tier":
		return &c.service.tier
	case "prompt_cache_key":
		return &c.service.cacheKey
	case "safety_identifier":
		return &c.service.safetyIdentifier
	case "reasoning_summary":
		return &c.reasoningSummary
	}
	return nil
}

// param records a scalar member for the builders under its neutral name: in
// its typed field, or in ext when it has none or the client gave it twice.
func (c *canonReq) param(name, path string, v any) {
	p := canonParam{name: name, path: path, value: v}
	if f := c.typed(name); f != nil && *f == nil {
		*f = &p
		return
	}
	c.ext = append(c.ext, canonExt{platform: c.platform, canonParam: p})
}

// take hands a param to the builder that expresses it.
func (c *canonReq) take(name string) (canonParam, bool) {
	if f := c.typed(name); f != nil && *f != nil && !(*f).taken {
		(*f).taken = true
		return **f, true
	}
	for i := range c.ext {
		if p := &c.ext[i].canonParam; p.name == name && !p.taken {
			p.taken = true
			return *p, true
		}
	}
	return canonParam{}, false
}

// dropUntaken records every param no builder took as an "other" loss.
func (c *canonReq) dropUntaken(l *losses) {
	for _, name := range typedParams {
		if p := *c.typed(name); p != nil && !p.taken {
			l.add(LossOther, p.path)
		}
	}
	for _, e := range c.ext {
		if !e.taken {
			l.add(LossOther, e.path)
		}
	}
}

// lastIsTurn reports a conversation that ends with an assistant message the
// client means as a finished turn (OpenAI), not as the start of the reply
// for the model to continue (a prefill: Anthropic, Gemini).
func (c *canonReq) lastIsTurn() bool {
	n := len(c.msgs)
	return n > 0 && c.msgs[n-1].role == roleAssistant && c.platform == platformOpenAI
}

// Message roles of a canonMsg. System and developer keep the client's
// name; a roleTool message holds exactly one tool result part.
const (
	roleSystem    = "system"
	roleDeveloper = "developer"
	roleUser      = "user"
	roleAssistant = "assistant"
	roleTool      = "tool"
)

// canonMsg is one conversation message.
type canonMsg struct {
	role  string
	path  string
	parts []canonPart
}

func (m canonMsg) isSystem() bool { return m.role == roleSystem || m.role == roleDeveloper }

// partKind is the kind of a canonPart.
type partKind uint8

const (
	partText partKind = iota
	partRefusal
	partImage
	partFile
	partToolCall
	partToolResult
	// partThinking is reasoning history: the text the model showed (text),
	// its signature (signature) or reasoning only its upstream can read
	// (sealed), any of them alone.
	partThinking
)

// canonPart is one content part of a message. Only the fields of its kind
// are set.
type canonPart struct {
	kind partKind
	path string
	// text of a partText or partRefusal; a partFile with a text source.
	text string
	// cache is a cache mark on the part: Anthropic cache_control or OpenAI
	// prompt_cache_breakpoint, under that name (CONVERT-MATRIX D7).
	cache *canonParam
	// url is an image URL (http(s) or data URL) or a file URL.
	url    string
	fileID string
	// detail is an image detail other than auto.
	detail *canonParam
	// data is a file's content as a data URL; filename its name.
	data, filename string
	// declaredType is the media type the client declared for a URL source
	// (an Anthropic document URL is a PDF); a builder labelling the media
	// falls back to it when the content does not say.
	declaredType string
	call         *canonCall
	result       *canonResult
	// signature is an upstream reasoning signature of an assistant text,
	// tool call or thinking part, as the upstream issued it (a Gemini
	// thoughtSignature, an Anthropic thinking signature): the one the
	// client sent back (with sigPath), or one a gts1 value gave back
	// (unsign). A builder that carries signatures writes it on the part
	// instead of a bypass.
	signature string
	// signedBy is who issued signature (IR v1 signed_by): the client's
	// platform without a binding for one the client sent back as it was,
	// Gemini under the issuing account's binding for one out of a gts1
	// value.
	signedBy Signer
	// sigPath is where the client gave signature, when that is not path
	// (a Gemini part's thoughtSignature); a signature left out is a loss
	// there.
	sigPath string
	// sealed is the sealed reasoning of a partThinking as the client sent
	// it back (an Anthropic redacted_thinking block, a Responses reasoning
	// item); sealedBy the platform that sealed it.
	sealed   json.RawMessage
	sealedBy string
	// gts1 is the gts1 signature of the Anthropic thinking block the
	// client placed this part's signature in (CONVERT-MATRIX §9.10),
	// as the client sent it; unsign reads it.
	gts1 string
}

// canonCall is a tool call: Args is JSON for a function, the free-form
// input for a custom tool.
type canonCall struct {
	id, name, kind, args string
}

// canonResult is a tool result: text, image and file parts.
type canonResult struct {
	id      string
	parts   []canonPart
	isError bool
	// errorPath is where the client marked the result an error.
	errorPath string
	// unanswering marks a Gemini functionResponse that answers no call of
	// the conversation: Gemini pairs responses with calls by name and
	// order, so such a result has no call id to stand on. It becomes user
	// content like any result without its call (pairTools).
	unanswering bool
}

// canonFormat is the requested output format.
type canonFormat struct {
	path              string
	typ               string // text | json_object | json_schema
	name, description string
	schema            any
	// strict is set when the client gave it.
	strict *bool
}

// canonReasoning is the requested reasoning.
type canonReasoning struct {
	path string
	// effort is an OpenAI effort: none, minimal, low, medium, high, xhigh.
	effort string
	// budget is the client's thinking budget in tokens (Anthropic
	// thinking.budget_tokens); 0 when it gave an effort instead. A builder
	// taking a token budget uses it rather than the effort's.
	budget int64
}

// canonTool is a tool definition.
type canonTool struct {
	path              string
	kind              string // function | custom | web_search
	name, description string
	schema            any // function parameters
	// details are definition details a target may not carry: strict,
	// cache_control, a custom tool's format, web search options
	// (search_context_size, allowed_domains, blocked_domains, max_uses).
	details []canonParam
	// location is a web search user location: city, country, region,
	// timezone.
	location map[string]any
}

// canonChoice is a tool choice.
type canonChoice struct {
	path string
	mode string // auto | none | required | tool | allowed
	// name of a mode tool choice.
	name string
	// allowed names the tools of a mode allowed choice; allowedMode is
	// auto or required.
	allowed     []string
	allowedMode string
}

// toolKind returns the kind of the declared tool name ("function" when
// undeclared).
func (c *canonReq) toolKind(name string) string {
	for _, t := range c.tools {
		if t.name == name {
			return t.kind
		}
	}
	return ToolFunction
}

// Location fields of a web search tool, the same in all three protocols.
var searchLocationFields = []string{"city", "country", "region", "timezone"}

// effortBudget maps an OpenAI reasoning effort to an Anthropic thinking
// budget (CONVERT-MATRIX §9.4).
var effortBudget = map[string]int64{"minimal": 2048, "low": 2048, "medium": 8192, "high": 24576, "xhigh": 32768}

// budgetEffort maps an Anthropic thinking budget to an OpenAI effort.
func budgetEffort(budget int64) string {
	switch {
	case budget <= 2048:
		return "low"
	case budget <= 8192:
		return "medium"
	}
	return "high"
}

// canonParse reads a client request; canonBuild writes an upstream request.
type (
	canonParse func(body []byte, l *losses) (*canonReq, error)
	canonBuild func(c *canonReq, opt Options, l *losses) (any, error)
)

// canonRequest is the requestFunc of a pair converted through canonReq:
// a request of the client's protocol from, parsed by its sides, then
// reshaped and built by the upstream's.
func canonRequest(from string, client, upstream *protocolSides) requestFunc {
	return func(body []byte, opt Options, l *losses) ([]byte, respOpts, error) {
		c, err := client.parse(body, l)
		var out any
		if err == nil {
			c.protocol = from
			if client.endpointModel {
				c.model, c.stream = opt.Model, opt.Stream
			}
			unsign(c)
			leaveOut(c, l)
			normalize(c, upstream.normalize, l)
			out, err = upstream.build(c, opt, l)
		}
		if err != nil {
			return nil, respOpts{}, asRequestError(err)
		}
		c.dropUntaken(l)
		b, err := json.Marshal(out)
		if err != nil {
			return nil, respOpts{}, err
		}
		c.resp.model = c.model
		c.resp.signatureBinding = opt.SignatureBinding
		return b, c.resp, nil
	}
}

// leaveOut takes out of a parsed request what no built-in builder writes,
// each as the loss it is at the client's path:
//
//   - reasoning history (thinking parts, and the signatures the client sent
//     back on other parts): reasoning state does not cross platforms
//     (CONVERT-MATRIX §3.2), and no built-in pair stays within one with an
//     upstream that takes it back. A message that was reasoning only goes
//     with it. A signature a gts1 value gave back (unsign) stays: the
//     builder of its family decides.
//
// The parsed request itself, before this, is the whole of what the client
// sent: that is what goes out on the wire format.
func leaveOut(c *canonReq, l *losses) {
	msgs := make([]canonMsg, 0, len(c.msgs))
	for _, m := range c.msgs {
		kept := make([]canonPart, 0, len(m.parts))
		for _, p := range m.parts {
			if p.sigPath != "" {
				l.add(LossReasoning, p.sigPath)
				p.signature, p.sigPath = "", ""
			}
			if p.kind == partThinking {
				l.add(LossReasoning, p.path)
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) == 0 && len(m.parts) > 0 {
			continue
		}
		m.parts = kept
		msgs = append(msgs, m)
	}
	c.msgs = msgs
}

// thinkingPart is a part of reasoning history at path.
func thinkingPart(path, text, signature string) canonPart {
	return canonPart{kind: partThinking, path: path, text: text, signature: signature}
}

// asRequestError wraps a conversion failure as RequestError.
func asRequestError(err error) error {
	if _, ok := err.(*RequestError); ok {
		return err
	}
	return &RequestError{Cause: err}
}

// ---------------------------------------------------------------- JSON

// members drops the null members of o (null means "not set") and returns
// the others' names, sorted so failures are deterministic.
func members(o jobject) []string {
	names := make([]string, 0, len(o))
	for k, v := range o {
		if v == nil {
			delete(o, k)
			continue
		}
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// dropUnknown removes the null members of o and the members not listed,
// reporting each removed non-null member's path to drop.
func dropUnknown(o jobject, path string, drop func(path string), names ...string) {
	for _, k := range members(o) {
		if !slices.Contains(names, k) {
			delete(o, k)
			drop(path + "." + k)
		}
	}
}

// keepOther is dropUnknown recording "other" losses.
func keepOther(o jobject, path string, l *losses, names ...string) {
	dropUnknown(o, path, func(p string) { l.add(LossOther, p) }, names...)
}

// textOrParts reads a content that is a string or an array of parts.
func textOrParts(v any, path string) (string, []any, bool, error) {
	if s, ok := v.(string); ok {
		return s, nil, true, nil
	}
	parts, err := jlist(v, path)
	if err != nil {
		return "", nil, false, cfail(path, "expected string or content parts")
	}
	return "", parts, false, nil
}

// optStrings reads the optional string members of o named by dst.
func optStrings(o jobject, path string, dst map[string]*string) error {
	for _, k := range slices.Sorted(maps.Keys(dst)) {
		if x, ok := o[k]; ok {
			s, err := jstr(x, path+"."+k)
			if err != nil {
				return err
			}
			*dst[k] = s
		}
	}
	return nil
}

// numberParam records a numeric member.
func (c *canonReq) numberParam(name, path string, v any) error {
	if _, err := jnumber(v, path); err != nil {
		return err
	}
	c.param(name, path, v)
	return nil
}

// stringParam records a string member.
func (c *canonReq) stringParam(name, path string, v any) error {
	s, err := jstr(v, path)
	if err != nil {
		return err
	}
	c.param(name, path, s)
	return nil
}

// boolParam records a boolean member.
func (c *canonReq) boolParam(name, path string, v any) error {
	b, err := jbool(v, path)
	if err != nil {
		return err
	}
	c.param(name, path, b)
	return nil
}

// stopParam records stop sequences given as a string or a string array; an
// empty value means none.
func (c *canonReq) stopParam(path string, v any) error {
	list := []any{v}
	if _, isStr := v.(string); !isStr {
		var err error
		if list, err = jlist(v, path); err != nil {
			return cfail(path, "expected string or string array")
		}
	}
	stops := make([]any, 0, len(list))
	for i, s := range list {
		str, err := jstr(s, jpos(path, i))
		if err != nil {
			return err
		}
		if str != "" {
			stops = append(stops, str)
		}
	}
	if len(stops) > 0 {
		c.param("stop", path, stops)
	}
	return nil
}

// maxTokensParam records the output limit at path.
func (c *canonReq) maxTokensParam(path string, v any) error {
	n, err := jint(v, path, 1, 1<<31-1)
	if err != nil {
		return err
	}
	c.maxTokens, c.maxPath = n, path
	return nil
}

// isMedia reports an image or a file part.
func (p canonPart) isMedia() bool { return p.kind == partImage || p.kind == partFile }

// isHTTPURL reports whether a media reference is an http(s) URL.
func isHTTPURL(url string) bool {
	return strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://")
}

// dataURL is "data:<mime>;base64,<data>".
func dataURL(mime, data string) string { return "data:" + mime + ";base64," + data }

// parseDataURL splits "data:<mime>;base64,<data>".
func parseDataURL(url string) (mime, data string, ok bool) {
	meta, data, found := strings.Cut(url, ",")
	if !found || !strings.HasPrefix(meta, "data:") || !strings.HasSuffix(meta, ";base64") {
		return "", "", false
	}
	return strings.TrimSuffix(strings.TrimPrefix(meta, "data:"), ";base64"), data, true
}

// textPart is a text part.
func textPart(text, path string) canonPart { return canonPart{kind: partText, text: text, path: path} }

// texts joins the text of parts.
func texts(parts []canonPart, sep string) string {
	list := make([]string, len(parts))
	for i, p := range parts {
		list[i] = p.text
	}
	return strings.Join(list, sep)
}

// onlyText reports whether parts are all plain text without cache marks.
func onlyText(parts []canonPart) bool {
	for _, p := range parts {
		if p.kind != partText || p.cache != nil {
			return false
		}
	}
	return true
}

// unsign reads the gts1 values a client sent back (CONVERT-MATRIX §9.10,
// IR v1 signed_by): a tool call and its result get their original id back,
// and the Gemini signature a value carries goes on its part under the
// binding it was issued with. A signature the client sent back as the
// upstream wrote it is signed by the client's platform, account unknown. A
// value that does not decode (cut short, another deployment's format) gives
// nothing back.
func unsign(c *canonReq) {
	for _, m := range c.msgs {
		for i := range m.parts {
			unsignPart(&m.parts[i], c.platform)
		}
	}
}

func unsignPart(p *canonPart, platform string) {
	if p.signature != "" {
		p.signedBy = Signer{Family: platform}
	}
	switch p.kind {
	case partToolCall:
		if s, ok := gts1.DecodeToolID(p.call.id); ok {
			call := *p.call
			call.id = s.ID
			p.call = &call
			p.restore(s)
		}
	case partToolResult:
		if id := gts1.RestoreToolID(p.result.id); id != p.result.id {
			result := *p.result
			result.id = id
			p.result = &result
		}
	}
	if s, ok := gts1.DecodeThinkingSignature(p.gts1); ok {
		p.restore(s)
	}
}

// restore puts the signature of a decoded gts1 value on the part, unless
// the part has one of its own.
func (p *canonPart) restore(s gts1.Signed) {
	if p.signature == "" && s.Signature != "" {
		p.signature, p.signedBy = s.Signature, Signer{Family: platformGemini, Binding: s.Binding}
	}
}
