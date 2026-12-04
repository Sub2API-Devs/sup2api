// Package canon is the in-process form of the conversion IR and the
// built-in protocols converted through it: OpenAI Chat Completions and
// Responses, Anthropic Messages and Gemini generateContent (in its two
// stream modes).
//
// A protocol converts through its two sides (unit.go). As a client's
// protocol it is an Inbound: a parser reads its request into a Request and
// a writer turns IR events (Delta) into its reply. As an upstream's it is
// an Outbound: a builder writes its request from a Request and a reader
// turns its reply into IR events. Builtins lists the built-in protocols,
// each with both sides; a registry (the core's) pairs the Inbound of one
// protocol with the Outbound of another.
//
// The files, by side:
//
//	req_canon.go, ir.go           the IR: Request and its parts; Msg, Block, Delta
//	req_<protocol>.go             parser and builder of a protocol
//	normalize.go                  the rules a conversation is reshaped by before a build
//	read.go, read_<protocol>.go   event reader of a protocol
//	write.go, write_<protocol>.go event writer of a protocol
//	reply.go                      Reader and Writer: the bytes of a reply to and from events
//	builtins.go                   the built-in protocols as Inbound and Outbound
//	signature.go                  SignatureCodec: what carries signatures through a client
//
// This is the form the core's converters work on, without going through
// the wire format. It is not a stable API: it changes with the core, and a
// plugin that imports it breaks with any SDK release (the plugin packer
// warns). A plugin converter works on the wire format (sub2api.ir.v1,
// sdk/gen/irv1) through the stable API of sdk/irconv, which
// sdk/irconv/irwire maps to and from this form.
//
// The package depends on the standard library only.
package canon
