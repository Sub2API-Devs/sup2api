package convert

import (
	"maps"
	"slices"
)

// protocolSides are the four sides of a built-in protocol: as the client's
// protocol its requests are parsed into canonReq and its replies written
// from IR; as the upstream's its requests are built from canonReq and its
// replies read into IR (CONVERT-MATRIX §3).
type protocolSides struct {
	parse canonParse
	// endpointModel: the model and streaming of a client request come
	// from the endpoint (Options), not the body.
	endpointModel bool
	// normalize are the rules a conversation is reshaped by before build
	// (normalize.go).
	normalize []normalizeRule
	build     canonBuild
	reader    func(respOpts) Reader
	writer    func(respOpts) Writer
}

// gemini is one API under two protocols, the stream mode apart: they take
// and give the same bodies.
var gemini = &protocolSides{
	parse: parseGeminiRequest, endpointModel: true,
	normalize: rules(toolRules, leadingUser, trailingUser), build: buildGeminiRequest,
	reader: newGeminiReader, writer: newGeminiWriter,
}

// builtinProtocols are the protocols converted through the IR. Every two
// of them are a pair (assembled), no list of pairs is kept.
var builtinProtocols = map[string]*protocolSides{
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
	protocolGemini:       gemini,
	protocolGeminiStream: gemini,
}

// assembled returns the pair from -> to of two built-in protocols. Two
// protocols of one API are no conversion, so no pair. The grade is good
// within a platform and fair across two (CONVERT-MATRIX §5.2).
func assembled(from, to string) (*pairConverter, bool) {
	client, upstream := builtinProtocols[from], builtinProtocols[to]
	if client == nil || upstream == nil || client == upstream {
		return nil, false
	}
	grade := GradeFair
	if platformOf(from) == platformOf(to) {
		grade = GradeGood
	}
	return newPair(from, to, grade, canonRequest(from, client, upstream)), true
}

// handwritten are the built-in converters that do not go through canonReq:
// chat -> responses (CONVERT-MATRIX §0), which takes the place of the
// assembled pair, and the image pairs (CONTRACTS §121).
func handwritten() []Converter {
	return []Converter{&chatResponses{}, newImagesResponses(protocolImages), newImagesResponses(protocolImagesEdit)}
}

// builtinConverters returns new instances of the built-in converters: the
// handwritten ones, and the assembled pair of every two built-in protocols
// without one.
func builtinConverters() []Converter {
	out := handwritten()
	taken := map[pair]bool{}
	for _, c := range out {
		taken[pair{c.From(), c.To()}] = true
	}
	names := slices.Sorted(maps.Keys(builtinProtocols))
	for _, from := range names {
		for _, to := range names {
			if p, ok := assembled(from, to); ok && !taken[pair{from, to}] {
				out = append(out, p)
			}
		}
	}
	return out
}
