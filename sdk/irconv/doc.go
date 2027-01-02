// Package irconv is the conversion library the core and plugins share: the
// interfaces of a protocol converter on the wire format of the conversion
// IR (sub2api.ir.v1, sdk/gen/irv1), and the built-in protocols as such
// converters.
//
// A protocol converts through its two sides. As a client's protocol it is
// an Inbound: its requests are parsed into the IR and its replies written
// from IR events. As an upstream's protocol it is an Outbound: its requests
// are built from the IR and its replies read into IR events. Two protocols
// meet in the IR only, so an Inbound of one works with an Outbound of any
// other.
//
// Two kinds of plugins use the package:
//
//   - a plugin converting a protocol of its own implements Inbound, Outbound
//     or both (sdk/pluginsdk/converter serves them), and may borrow a
//     built-in side for a dialect of a built-in protocol;
//   - an account plugin that rewrites its declared protocol in its own
//     process (bedrock's Converse) parses with the built-in Inbound of the
//     declared protocol, writes its upstream's request from the IR itself,
//     and writes the reply with the same Inbound's Writer.
//
// The exported API of this package, of irwire and of irtest is stable: it
// only grows. sdk/irconv/canon, the in-process form the core's converters
// work on, is not: a plugin that imports it breaks with any SDK release.
//
// The package depends on the standard library, gjson, sjson, protobuf, the
// generated code of this module (sdk/gen) and the built-in platforms
// (sdk/platforms, with sdk/manifest: the endpoints of a protocol), nothing
// else: not on sdk/pluginsdk, so that pluginsdk can depend on it.
package irconv
