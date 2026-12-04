// Command canonplugin is a plugin main package that reaches the internal IR
// directly and through a package of its own (TestBuildWarnsOfCanonImports).
package main

import (
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/tools/sub2api-plugin/testdata/canonplugin/inner"
)

var _ = irwire.EncodeLosses

func main() { _ = inner.Request }
