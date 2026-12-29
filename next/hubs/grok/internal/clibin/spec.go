// Package clibin embeds the Rust transport helper sub2api-grok-cli into the grok-hub binary
// (-tags embedcli, linux/amd64). Extraction and verification are subhub/clibin's.
package clibin

import (
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	subhubclibin "github.com/Sub2API-Devs/sup2api/next/subhub/clibin"
)

// Spec describes the helper this build carries.
func Spec() subhubclibin.Spec {
	id := identity.GrokIdentity
	return subhubclibin.Spec{
		BinaryName:  id.CLIBinaryName,
		AppDirName:  id.ServiceName,
		StateDirEnv: id.Env("STATE_DIR"),
		Embedded:    embeddedBinary,
		Enabled:     embedEnabled,
	}
}
