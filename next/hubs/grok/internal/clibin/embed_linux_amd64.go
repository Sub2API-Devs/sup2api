//go:build embedcli && linux && amd64

package clibin

import _ "embed"

const embedEnabled = true

//go:embed bin/linux-amd64/sub2api-grok-cli
var embeddedBinary []byte
