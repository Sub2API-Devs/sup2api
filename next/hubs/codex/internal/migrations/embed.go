// Package migrations embeds the SQL schema of codex-hub. Applied files are recorded by name, so neither a file name nor
// the content of an existing file may change.
package migrations

import "embed"

// FS holds the *.sql files; subhub/store applies them in filename order.
//
//go:embed *.sql
var FS embed.FS
