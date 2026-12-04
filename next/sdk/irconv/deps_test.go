package irconv_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The conversion library depends on the standard library, gjson, sjson,
// protobuf and the generated code of this module, nothing else (doc.go):
// a plugin that links it links nothing of the plugin SDK or of AWS, and
// sdk/pluginsdk can depend on it. A new dependency is a decision, made
// here.
func TestDependencies(t *testing.T) {
	const module = "github.com/Sub2API-Devs/sup2api/next/sdk/"
	allowed := []string{
		module + "irconv",
		module + "gen/",
		"google.golang.org/protobuf/",
		"github.com/tidwall/", // gjson, sjson and what they are made of
	}
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./...").CombinedOutput()
	require.NoError(t, err, string(out))
	deps := strings.Fields(string(out))
	require.NotEmpty(t, deps)
	for _, dep := range deps {
		ok := false
		for _, prefix := range allowed {
			ok = ok || strings.HasPrefix(dep, prefix)
		}
		if !ok {
			t.Errorf("irconv depends on %s", dep)
		}
	}
}
