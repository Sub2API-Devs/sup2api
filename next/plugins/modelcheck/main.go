// Command modelcheck is the sub2api-next model verification plugin
// (CONTRACTS §163).
package main

import (
	_ "embed"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/modelcheck"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

//go:embed manifest.json
var manifestJSON []byte

func main() {
	pluginsdk.Serve(modelcheck.New(), pluginsdk.WithManifest(manifestJSON))
}
