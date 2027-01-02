// Package canon is the in-process form of the conversion IR and the ten
// built-in protocols converted through it:
//
//   - conversation: OpenAI Chat Completions (openai.chat) and Responses
//     (openai.responses), Anthropic Messages (anthropic.messages), and
//     Gemini generateContent (gemini.generate, covering both whole-reply
//     and streaming endpoints);
//   - token counting: anthropic.count_tokens and gemini.count_tokens;
//   - embeddings: openai.embeddings, gemini.embed (inbound-only; outbound
//     Gemini requests route to batchEmbedContents), and gemini.batch_embed;
//   - image generation and editing: openai.images (inbound-only, served by
//     an upstream offering image output such as gemini.generate).
//
// A protocol converts through its two sides (unit.go). As a client's
// protocol it is an Inbound: a parser reads its request into a Request and
// a writer turns IR events (Delta) into its reply. As an upstream's it is
// an Outbound: a builder writes its request from a Request and a reader
// turns its reply into IR events. Builtins lists the ten built-in
// protocols (gemini.embed and openai.images are inbound-only; the other
// eight carry both sides); a registry (the core's) pairs the Inbound of
// one protocol with the Outbound of another.
//
// The files, by role:
//
//	req_canon.go, ir.go, names.go       the IR: Request and its parts; Msg, Block, Delta; canonical names
//	clone.go, format.go, json.go        deep-copy, data/media formatting, and JSON helpers
//	custom.go, prepared.go, wire.go     extension pass-through, prepared requests, and wire helpers
//	unit.go, endpoint.go                Inbound/Outbound interfaces and multi-endpoint helpers
//	req_openai.go, req_chat.go,         OpenAI Chat Completions and Responses parsers/builders
//	  req_responses.go
//	req_anthropic.go                    Anthropic Messages parser and builder
//	req_gemini.go, req_gemini_parse.go, Gemini generateContent/image request parsers, builders,
//	  req_gemini_image.go,                JSON Schema adaptation, and thinking budget mapping
//	  gemini_schema.go, gemini_thinking.go
//	req_count.go, reply_count.go,       token-counting parsers, builders, reply codecs, and helpers
//	  count.go
//	req_embed.go, reply_embed.go        embeddings parsers, builders, and reply codecs
//	req_images.go, write_images.go      openai.images inbound parser and reply/stream writer
//	normalize.go, tool_names.go         conversation reshaping rules and tool-name sanitizers
//	read.go, read_<protocol>.go         event readers for outbound replies
//	write.go, write_<protocol>.go       event writers for inbound replies
//	reply.go, error_body.go             Reader/Writer byte framing and upstream error shaping
//	builtins.go                         the ten built-in protocols as Inbound and Outbound
//	signature.go                        SignatureCodec: carrying signatures through a client
//
// This is the form the core's converters work on, without going through
// the wire format. It is not a stable API: it changes with the core, and a
// plugin that imports it breaks with any SDK release (the plugin packer
// warns). A plugin converter works on the wire format (sub2api.ir.v1,
// sdk/gen/irv1) through the stable API of sdk/irconv, which
// sdk/irconv/irwire maps to and from this form.
//
// The package depends on the standard library, sdk/manifest and
// sdk/platforms.
package canon
