//go:build embedcli && (!linux || !amd64)

package clibin

const embedEnabled = true

// The undefined identifier fails the build on purpose: only linux/amd64 ships an embedded CLI.
var embeddedBinary []byte = embedcli_is_only_supported_on_linux_amd64
