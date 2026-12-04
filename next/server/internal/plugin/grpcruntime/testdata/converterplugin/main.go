// Command converterplugin runs a protocol converter as a plugin process,
// for the runtime tests of the plugin converter path (ConverterService).
// Its protocol is a dialect of openai.chat: both sides are the SDK's
// built-in ones. It is a test fixture, never packaged or published.
package main

import (
	"os"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// main takes its identity from the host, like testplugin: the test
// packages get random keys, and the protocol is the one of the test
// platform "p_<key>".
func main() {
	_, key, _ := manifest.ParsePluginID(os.Getenv(protocol.EnvPluginKey))
	in, _ := irconv.BuiltinInbound("openai.chat")
	out, _ := irconv.BuiltinOutbound("openai.chat")
	pluginsdk.Serve(converter.Plugin{}, pluginsdk.WithInfo(key, os.Getenv(protocol.EnvPluginVersion)),
		pluginsdk.WithConverter("p_"+key+".test", in, out))
}
