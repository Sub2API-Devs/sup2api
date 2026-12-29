// Command grok-build is the sub2api-next grok-build plugin: Grok Build account
// types (OAuth PKCE, Device Code, Web SSO) serving OpenAI-compatible text and
// image endpoints plus Grok Imagine video and voice endpoints, all through a
// grok-hub.
package main

import (
	_ "embed"
	"log"

	"github.com/Sub2API-Devs/sup2api/next/plugins/grok-build/internal/grokbuild"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

//go:embed manifest.json
var manifestJSON []byte

func main() {
	p, err := grokbuild.New(manifestJSON)
	if err != nil {
		log.Fatal(err)
	}
	pluginsdk.Serve(p, pluginsdk.WithManifest(manifestJSON))
}
