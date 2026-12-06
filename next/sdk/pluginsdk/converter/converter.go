// Package converter is what a plugin providing a protocol converter
// implements and serves (ConverterService, capability
// platform.converter.v1): the conversion between a protocol the plugin's
// manifest declares a converter for and the IR (sub2api.ir.v1).
//
// A converter has two sides, either of which a plugin may leave out. The
// Inbound side serves clients speaking the protocol: it parses their
// requests into the IR and writes replies from IR events. The Outbound
// side serves accounts declaring the protocol: it builds their requests
// from the IR and reads their replies into IR events. The interfaces are
// those of sdk/irconv, where the built-in protocols implement them too
// (irconv.BuiltinInbound, irconv.BuiltinOutbound): a converter of a dialect
// of a built-in protocol wraps the built-in side.
//
//	func main() {
//		converter.Serve("acme.chat", acme.Inbound{}, nil, converter.WithManifest(manifestJSON))
//	}
//
// A plugin that also has account types, or converters of several
// protocols, serves them with pluginsdk.WithConverter:
// pluginsdk.Serve(p, pluginsdk.WithConverter("acme.chat", in, out)).
//
// What the SDK does around the two sides:
//
//   - a request the converter rejects (*Reject) is answered as the client's
//     error when parsing and skips the account when building;
//   - a reply's error (*UpstreamError returned by Feed or Close) leaves as
//     the reply's error event, and a reply cut by a transport failure that
//     the reader did not end is ended with one;
//   - the events a reader gives are checked against the invariants of a
//     reply (irconv.EventChecker) before they leave: a reader breaking one
//     fails the call with the event and the rule;
//   - every event leaves in a frame of its own unless WithBatching is
//     given; either way the host sees the same events;
//   - every input frame of a reply is acknowledged once it is handled
//     (ConvertAck), after what it gave: the host hands the client the bytes
//     of an event without waiting for the next one;
//   - a writer's head (Head) is read when its first bytes leave, so an
//     error event that comes before any content decides the status;
//   - what a Reader or Writer lost (LossReporter) is reported when the
//     reply ends.
//
// A converter sees no account and has no network: BuildOptions.Fetch is
// nil, ReadOpen.Built is nil (the reader runs apart from the build) and
// WriteOpen.Request is nil (the writer gets ClientModel, and the tokens that
// carry signatures through the client with the events that bring them).
// The ext key "reasoning_effort" and the keys starting with "reply." of an
// IR request belong to the built-in protocols: a converter neither writes
// them when parsing nor reports them as unknown when building.
//
// The exported API of this package is stable: it only grows.
package converter

import (
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The two sides of a converter and what they work with, as sdk/irconv
// defines them.
type (
	Inbound  = irconv.Inbound
	Outbound = irconv.Outbound
	Reader   = irconv.Reader
	Writer   = irconv.Writer

	Context      = irconv.Context
	WriteOpen    = irconv.WriteOpen
	WriteHead    = irconv.WriteHead
	ReadOpen     = irconv.ReadOpen
	BuildOptions = irconv.BuildOptions
	Built        = irconv.Built

	// Reject is the error of a request that is not valid in the protocol
	// (Parse) or that the protocol cannot express (Build).
	Reject = irconv.Reject
	// UpstreamError is the error of a reply that is the upstream's error.
	UpstreamError = irconv.UpstreamError
	// LossReporter is implemented by a Reader or a Writer that could not
	// carry all of a reply.
	LossReporter = irconv.LossReporter
)

// Option configures Serve: the options of pluginsdk.Serve.
type Option = pluginsdk.Option

// WithManifest supplies manifest.json (usually via go:embed).
func WithManifest(raw []byte) Option { return pluginsdk.WithManifest(raw) }

// WithBatching lets the events an Outbound reads share frames: a frame
// leaves at maxEvents events, at maxBytes bytes of them or maxDelay after
// its first event, 0 being no limit of that kind. It is an optimisation for
// replies of many small events; the events the host sees are the same.
func WithBatching(maxEvents, maxBytes int, maxDelay time.Duration) Option {
	return pluginsdk.WithConverterBatching(maxEvents, maxBytes, maxDelay)
}

// Serve runs a plugin that is the converter of protocol and never returns.
// in or out may be nil: the plugin provides one side only. It exits the
// process with status 1 when the converter does not agree with the manifest.
func Serve(protocol string, in Inbound, out Outbound, opts ...Option) {
	pluginsdk.Serve(Plugin{}, append([]Option{pluginsdk.WithConverter(protocol, in, out)}, opts...)...)
}

// Plugin is the plugin of Serve: it implements nothing itself, its
// converters come as options. Tests serve it with pluginsdktest.Start.
type Plugin struct{}
