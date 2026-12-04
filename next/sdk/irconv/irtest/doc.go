// Package irtest is the conformance kit of a protocol converter: the checks
// the core's own protocol units pass, for a plugin's converters to pass in
// the plugin's tests.
//
//	func TestInbound(t *testing.T) {
//	    irtest.RunInbound(t, myInbound{}, irtest.InboundCases{
//	        Protocol: "acme.chat",
//	        Requests: irtest.Samples(t, "testdata/requests/*.json"),
//	        Peer:     myOutbound{},
//	        Golden:   "testdata/golden",
//	    })
//	}
//
// RunInbound checks the side a client talks to (it parses requests and
// writes replies), RunOutbound the side an upstream answers (it builds
// requests and reads replies). Each rule is a named subtest:
//
//   - a request parses the same twice, a build leaves its request as it
//     was and builds the same twice;
//   - a reply read in one piece, byte by byte and cut at random gives the
//     same events, and the events keep the invariants of a reply
//     (irconv.EventChecker: seq without a gap, one open block, one finish
//     or error);
//   - a reply written event by event and in batches reads back the same;
//   - what a side cannot carry it reports: with the other side of the
//     protocol as Peer, a request or a reply that does not come back as it
//     went (Digest) without a reported loss fails;
//   - an upstream error reaches the client: in the stream as the
//     protocol's error event, of a reply that is one body as the error the
//     writer returns for the caller to render;
//   - with Golden, the IR a request parses to, the body a request builds
//     to, the events a reply reads to and the bytes a reply writes to are
//     compared with files, written when IRTEST_UPDATE=1.
//
// The kit ships the requests and replies in the IR every converter is
// asked to carry (Requests, Replies); a converter adds its own protocol's
// samples. CheckStream reads the bytes of a reply in a built-in protocol,
// for a test that only has those.
package irtest
