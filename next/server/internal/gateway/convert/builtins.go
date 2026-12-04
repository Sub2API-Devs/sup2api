package convert

import (
	"context"
	"encoding/json"
)

// builtinProtocol is a built-in protocol, both sides of it: its requests
// are parsed into and built from canonReq, its replies read into and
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
	build     canonBuild
	reader    func(respOpts) eventReader
	writer    func(respOpts) eventWriter
}

// apiGemini is the API of the two Gemini protocols: one API in two stream
// modes, with the same bodies.
const apiGemini = "gemini"

// geminiRules are the normalize rules of both Gemini protocols.
var geminiRules = rules(toolRules, leadingUser, trailingUser)

// builtinProtocols are the protocols converted through the IR.
var builtinProtocols = map[string]*builtinProtocol{
	protocolChat: {
		parse: parseChatRequest, normalize: rules(toolRules, shortCallIDs(chatCallIDLimit)), build: buildChatRequest,
		reader: newChatReader, writer: newChatWriter,
	},
	protocolResponses: {
		parse: parseResponsesRequest, normalize: rules(toolRules, shortCallIDs(responsesCallIDLimit)), build: buildResponsesRequest,
		reader: newResponsesReader, writer: newResponsesWriter,
	},
	protocolAnthropic: {
		parse: parseAnthropicRequest, normalize: rules(toolRules, leadingUser), build: buildAnthropicRequest,
		reader: newAnthropicReader, writer: newAnthropicWriter,
	},
	protocolGemini: {
		parse: parseGeminiRequest, endpoint: true, normalize: geminiRules, build: buildGeminiRequest,
		reader: newGeminiReader, writer: newGeminiWriter,
	},
	protocolGeminiStream: {
		parse: parseGeminiRequest, endpoint: true, stream: true, normalize: geminiRules, build: buildGeminiRequest,
		reader: newGeminiReader, writer: newGeminiWriter,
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
	c, err := p.parse(in.Body, &l)
	if err != nil {
		return nil, nil, asRequestError(err)
	}
	c.protocol = p.name
	if p.endpoint {
		c.model, c.stream = in.PathParams[ParamModel], p.stream
	}
	c.resp.model = c.model
	unsign(c)
	return c, l.sorted(), nil
}

// Build implements Outbound. Before the protocol's builder it takes out of
// the request what no built-in builder writes (leaveOut) and reshapes the
// conversation as the protocol takes it (normalize), after it what the
// builder did not take: all losses of the build, not of the parse, so the
// parsed request is whole for a builder that writes more.
func (p *builtinProtocol) Build(ctx context.Context, req *Request, opt BuildOptions) (*Built, error) {
	var l losses
	leaveOut(req, &l)
	normalize(req, p.normalize, &l)
	out, err := p.build(req, opt.options(ctx, req), &l)
	if err != nil {
		return nil, asRequestError(err)
	}
	req.dropUntaken(&l)
	body, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &Built{Body: body, Losses: l.sorted(), customTools: req.resp.customTools, binding: opt.SignatureBinding}, nil
}

// options are opt as the builders take them.
func (opt BuildOptions) options(ctx context.Context, req *Request) Options {
	return Options{
		Ctx: ctx, Model: req.model, UpstreamModel: opt.UpstreamModel, Stream: req.stream, Fetch: opt.Fetch,
		ClaudeDefaultMaxTokens: opt.ClaudeDefaultMaxTokens,
		SignatureBinding:       opt.SignatureBinding, NoSignatureReplay: opt.NoSignatureReplay,
	}
}

// NewReader implements Outbound.
func (p *builtinProtocol) NewReader(open ReadOpen) (Reader, error) {
	built := open.Built
	if built == nil {
		built = &Built{}
	}
	return &replyReader{
		r: p.reader(respOpts{customTools: built.customTools}), stream: open.Stream, status: open.Status,
		signer: Signer{Family: platformOf(p.name), Binding: built.binding},
		custom: newCustomStream(built.customTools),
	}, nil
}

// NewWriter implements Inbound.
func (p *builtinProtocol) NewWriter(open WriteOpen) (Writer, error) {
	var o respOpts
	if open.Request != nil {
		o = open.Request.resp
	}
	return &replyWriter{w: p.writer(o), stream: open.Stream}, nil
}

// builtinUnits returns the units of the default registry: the built-in
// protocols, and the transition converters of the pairs that do not go
// through the IR yet: chat -> responses (CONVERT-MATRIX §0) and the image
// pairs (CONTRACTS §121).
func builtinUnits() []Unit {
	out := []Unit{
		{Legacy: &chatResponses{}},
		{Legacy: newImagesResponses(protocolImages)}, {Legacy: newImagesResponses(protocolImagesEdit)},
	}
	for name, p := range builtinProtocols {
		u := Unit{Protocol: name, Inbound: p, Outbound: p}
		if p.endpoint {
			u.API = apiGemini
		}
		out = append(out, u)
	}
	return out
}
