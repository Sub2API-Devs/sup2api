// Command grok-build is the sub2api-next grok-build plugin: official xAI Grok
// Build (OAuth PKCE, Device Code, Web SSO conversion) and xAI API Key account
// types serving OpenAI-compatible text/image endpoints plus Grok Imagine video
// and Voice audio endpoints.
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
