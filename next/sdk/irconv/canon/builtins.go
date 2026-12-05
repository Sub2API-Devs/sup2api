package canon

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
)

// builtinProtocol is a built-in protocol, both sides of it: its requests
// are parsed into and built from Request, its replies read into and
// written from IR (CONVERT-MATRIX §3). It implements Inbound and Outbound.
type builtinProtocol struct {
	name  string
	parse canonParse
	// endpoint: the model and streaming of a client request come from
	// the endpoint (the path's model, stream by protocol), not the body.
	endpoint, stream bool
	// normalize are the rules a conversation is reshaped by before build
	// (normalize.go).
	normalize []normalizeRule
	// audio: the protocol takes audio input (chat input_audio, Gemini
	// inline data).
	audio bool
	// names are the tool names the protocol takes (tool_names.go).
	names  toolNameRule
	build  canonBuild
	reader func(respOpts) eventReader
	writer func(respOpts) eventWriter
	// task, needs and offers are as in Protocol.
	task          Task
	needs, offers []string
	// api is the protocol's API when it is not its own or Gemini's (an
	// endpoint protocol's); inboundOnly: the protocol is never an upstream's.
	api         string
	inboundOnly bool
}

// geminiRules are the normalize rules of both Gemini protocols.
var geminiRules = rules(toolRules, leadingUser, trailingUser)

// apiGemini is the API of the two Gemini protocols: one API in two stream
// modes, with the same bodies.
const apiGemini = "gemini"

// builtinProtocols are the protocols converted through the IR.
var builtinProtocols = map[string]*builtinProtocol{
	ProtocolChat: {
		parse: parseChatRequest, normalize: rules(toolRules, shortCallIDs(chatCallIDLimit)), names: openAIToolNames, audio: true, build: buildChatRequest,
		reader: newChatReader, writer: newChatWriter,
	},
	ProtocolResponses: {
		parse: parseResponsesRequest, normalize: rules(toolRules, shortCallIDs(responsesCallIDLimit)), names: openAIToolNames, build: buildResponsesRequest,
		reader: newResponsesReader, writer: newResponsesWriter,
	},
	ProtocolAnthropic: {
		parse: parseAnthropicRequest, normalize: rules(toolRules, leadingUser), names: anthropicToolNames, build: buildAnthropicRequest,
		reader: newAnthropicReader, writer: newAnthropicWriter,
	},
	ProtocolGemini: {
		parse: parseGeminiRequest, endpoint: true, normalize: geminiRules, names: geminiToolNames, audio: true, build: buildGeminiRequest,
		reader: newGeminiReader, writer: newGeminiWriter, offers: []string{CapImageOutput},
	},
	ProtocolGeminiStream: {
		parse: parseGeminiRequest, endpoint: true, stream: true, normalize: geminiRules, names: geminiToolNames, audio: true, build: buildGeminiRequest,
		reader: newGeminiReader, writer: newGeminiWriter, offers: []string{CapImageOutput},
	},
	// The token counting protocols (req_count.go, reply_count.go).
	ProtocolAnthropicCount: {
		parse: parseAnthropicRequest, normalize: rules(toolRules, leadingUser), names: anthropicToolNames, build: buildAnthropicCount,
		reader: countReader(anthropicCountKey), writer: countWriter(anthropicCountKey), task: TaskCount,
	},
	ProtocolGeminiCount: {
		parse: parseGeminiCount, endpoint: true, normalize: geminiRules, names: geminiToolNames, audio: true, build: buildGeminiCount,
		reader: countReader(geminiCountKey), writer: countWriter(geminiCountKey), task: TaskCount,
	},
	// Embeddings (req_embed.go): a request to Gemini always goes to
	// batchEmbedContents.
	ProtocolEmbeddings: {
		parse: parseOpenAIEmbed, build: buildOpenAIEmbed, reader: newOpenAIEmbedReader, writer: newOpenAIEmbedWriter, task: TaskEmbed,
	},
	ProtocolGeminiEmbed: {
		parse: parseGeminiEmbed, endpoint: true, writer: newGeminiEmbedWriter, task: TaskEmbed, api: apiGeminiEmbed, inboundOnly: true,
	},
	ProtocolGeminiBatchEmbed: {
		parse: parseGeminiBatchEmbed, endpoint: true, build: buildGeminiBatchEmbed, reader: newGeminiBatchEmbedReader, writer: newGeminiBatchEmbedWriter,
		task: TaskEmbed, api: apiGeminiEmbed,
	},
	// Images (req_images.go): served by an upstream answering images.
	ProtocolImages: {
		parse: parseImagesRequest, writer: newImagesWriter, needs: []string{CapImageOutput}, inboundOnly: true,
	},
	ProtocolImagesEdit: {
		parse: parseImagesEditRequest, writer: newImagesEditWriter, needs: []string{CapImageOutput}, inboundOnly: true,
	},
}

func init() {
	for name, p := range builtinProtocols {
		p.name = name
	}
}

// Parse implements Inbound.
func (p *builtinProtocol) Parse(_ context.Context, in ParseInput) (*Request, []Loss, error) {
	var l losses
	c, err := p.parse(in, &l)
	if err != nil {
		return nil, nil, asRequestError(err)
	}
	c.Protocol, c.Task = p.name, p.task
	if p.endpoint {
		c.Model, c.Stream = in.PathParams[ParamModel], p.stream
	}
	unsign(c, in.Signature, &l)
	return c, l.sorted(), nil
}

// Build implements Outbound. Before the protocol's builder it takes out of
// the request what no built-in builder writes (leaveOut) and reshapes the
// conversation for the protocol (normalize), after it it takes what the
// builder did not: all losses of the build, not of the parse, and all on a
// copy, so the parsed request is whole for the next build.
func (p *builtinProtocol) Build(ctx context.Context, req *Request, opt BuildOptions) (*Built, error) {
	var l losses
	req = req.clone()
	leaveOut(req, &l)
	if !p.audio {
		dropAudio(req, &l)
	}
	normalize(req, p.normalize, &l)
	if !slices.ContainsFunc(req.Msgs, func(m Message) bool { return len(m.Parts) > 0 }) {
		// Everything the client said was left out: an empty conversation
		// means something else upstream (or is refused there).
		return nil, asRequestError(cfail("conversation", "nothing of the conversation can be converted"))
	}
	toolNames := renameTools(req, p.names)
	out, err := p.build(req, buildOpts{BuildOptions: opt, Ctx: ctx}, &l)
	if err != nil {
		return nil, asRequestError(err)
	}
	req.dropUntaken(&l)
	body, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &Built{Body: body, Losses: l.sorted(), customTools: req.customTools, toolNames: toolNames, binding: opt.SignatureBinding}, nil
}

// buildOpts are the options of a build as the builders take them.
type buildOpts struct {
	BuildOptions
	Ctx context.Context
}

// NewReader implements Outbound.
func (p *builtinProtocol) NewReader(open ReadOpen) (Reader, error) {
	built := open.Built
	if built == nil {
		built = &Built{}
	}
	return &replyReader{
		r: p.reader(respOpts{customTools: built.customTools}), stream: open.Stream, status: open.Status,
		signer: Signer{Family: PlatformOf(p.name), Binding: built.binding},
		custom: newCustomStream(built.customTools), toolNames: built.toolNames,
	}, nil
}

// NewWriter implements Inbound.
func (p *builtinProtocol) NewWriter(open WriteOpen) (Writer, error) {
	o := respOpts{signature: open.Signature, inputEstimate: open.InputEstimate}
	if req := open.Request; req != nil {
		o.model, o.includeUsage, o.legacyFunctions = req.Model, req.Reply.IncludeUsage, req.Reply.LegacyFunctions
		if req.Embed != nil {
			o.encoding = req.Embed.EncodingFormat
		}
		if req.Task == TaskEmbed {
			o.inputs = len(req.Msgs)
		}
	}
	return &replyWriter{w: p.writer(o), stream: open.Stream}, nil
}

// Protocol is a built-in protocol: its name and its two sides.
type Protocol struct {
	Name string
	// API names what the protocol is a protocol of when several are
	// (gemini.generate and gemini.stream_generate: one API in two stream
	// modes, with the same bodies); empty: the protocol itself.
	API      string
	Inbound  Inbound
	Outbound Outbound
	// Task is what the protocol's requests ask for: its inbound side only
	// pairs with an outbound side of the same task.
	Task Task
	// Needs are the capabilities (CapImageOutput, ...) the inbound side
	// needs of an outbound side; Offers those the outbound side offers. An
	// inbound side pairs with an outbound side offering all it needs.
	Needs, Offers []string
}

// Builtins returns the built-in protocols, by name.
func Builtins() []Protocol {
	out := make([]Protocol, 0, len(builtinProtocols))
	for _, name := range slices.Sorted(maps.Keys(builtinProtocols)) {
		out = append(out, builtinProtocols[name].protocol())
	}
	return out
}

// Builtin returns the built-in protocol of a name.
func Builtin(name string) (Protocol, bool) {
	p, ok := builtinProtocols[name]
	if !ok {
		return Protocol{}, false
	}
	return p.protocol(), true
}

func (p *builtinProtocol) protocol() Protocol {
	u := Protocol{Name: p.name, Inbound: p, Outbound: p, Task: p.task, Needs: p.needs, Offers: p.offers, API: p.api}
	if p.endpoint && u.API == "" {
		u.API = apiGemini
	}
	if p.inboundOnly {
		u.Outbound = nil
	}
	return u
}

// dropAudio takes the audio out of the messages, for a protocol without
// audio input: before the conversation is checked for being empty.
func dropAudio(c *Request, l *losses) {
	for i := range c.Msgs {
		m := &c.Msgs[i]
		if !slices.ContainsFunc(m.Parts, audioFile) {
			continue
		}
		m.Parts = slices.DeleteFunc(slices.Clone(m.Parts), func(p Part) bool {
			if audioFile(p) {
				l.add(LossOther, p.Path)
				return true
			}
			return false
		})
	}
}
