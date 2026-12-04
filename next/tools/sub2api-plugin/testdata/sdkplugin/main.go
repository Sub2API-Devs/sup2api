// Command sdkplugin is a plugin main package that reaches the internal IR
// only through the SDK's stable packages (TestBuildWarnsOfCanonImports).
package main

import "github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"

var _ = irwire.EncodeLosses

func main() {}
