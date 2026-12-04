// Command canonplugin is a plugin main package that reaches the internal IR
// directly, through a package of its own on every platform (inner) and
// through one on windows only (onwindows): TestBuildWarnsOfCanonImports.
package main

import (
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/tools/sub2api-plugin/testdata/canonplugin/inner"
	"github.com/Sub2API-Devs/sup2api/next/tools/sub2api-plugin/testdata/canonplugin/onwindows"
)

var _ = irwire.EncodeLosses

func main() { _, _ = inner.Request, onwindows.Name }
