// Command answerlines is a test plugin of the e2e suite (design #25 §PA.5):
// the smallest account plugin that answers for its routes. Its upstream
// does not speak the protocol of the endpoint the account type declares,
// OpenAI Chat Completions; it answers in lines of JSON, a framing of its
// own:
//
//	{"text":"Hel"}                      a piece of the answer's text
//	{"done":true,"in":12,"out":7}       the end, with the tokens used
//	{"error":"overloaded"}              the upstream failed
//
// and a non-2xx answer is {"message":"…"}. So the manifest says answer
// "plugin" and the plugin implements pluginsdk.Answerer: the core sends the
// request BuildUpstream builds and hands the upstream's bytes to Answer,
// which writes the Chat Completions answer the client gets and the core
// reads the usage from.
package main

import (
	_ "embed"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

//go:embed manifest.json
var manifestJSON []byte

func main() {
	pluginsdk.Serve(Plugin{}, pluginsdk.WithManifest(manifestJSON))
}
