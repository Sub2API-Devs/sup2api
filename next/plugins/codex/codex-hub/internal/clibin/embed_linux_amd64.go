//go:build embedcli && linux && amd64

package clibin

import _ "embed"

const embedEnabled = true

// embeddedBinary is a string so the payload stays in read-only .rodata pages instead of the Go heap.
//
//go:embed bin/linux-amd64/sub2api-codex-cli
var embeddedBinary string
