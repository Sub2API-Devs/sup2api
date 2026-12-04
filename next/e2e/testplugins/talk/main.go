// Command talk is a test plugin of the e2e suite (design #25 §PA.5): the
// smallest plugin that is nothing but a protocol converter. It declares a
// platform of its own with one endpoint, POST /talk/v1/say, and provides
// both sides of the conversion between that endpoint's protocol, talk.say,
// and the IR. With it installed a client speaking talk.say is served by
// the accounts of any protocol that has a converter, and an account type
// declaring talk.say serves the clients of any such protocol.
//
// The protocol is made for the tests. A request:
//
//	{"model":"m","system":"Be brief.","turns":[{"who":"user","say":"hi"}],"stream":true,"limit":64}
//
// The reply that is one body, and the events of the reply that is a stream:
//
//	{"model":"m","say":"Hello.","end":"stop","used":{"in":3,"out":2}}
//
//	data: {"say":"Hel"}
//	data: {"say":"lo."}
//	data: {"end":"stop","used":{"in":3,"out":2}}
//
// An error is {"error":"…"}, as a body or as the last event. The protocol
// has text only: tools, images and reasoning are losses, which the
// converter reports.
package main

import (
	_ "embed"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
)

//go:embed manifest.json
var manifestJSON []byte

func main() {
	converter.Serve(Protocol, Inbound{}, Outbound{}, converter.WithManifest(manifestJSON))
}
