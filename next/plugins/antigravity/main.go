// Command antigravity is the sub2api-next Google Antigravity thin platform
// plugin adapter forwarding Gemini requests to antigravity-hub.
package main

import (
	_ "embed"
	"log"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/antigravity"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

//go:embed manifest.json
var manifestJSON []byte

func main() {
	p, err := antigravity.New(manifestJSON)
	if err != nil {
		log.Fatal(err)
	}
	pluginsdk.Serve(p, pluginsdk.WithManifest(manifestJSON))
}
