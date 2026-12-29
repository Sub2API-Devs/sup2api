// Package migrations embeds the SQL schema migrations of antigravity-hub.
package migrations

import "embed"

// FS holds the ordered SQL migration scripts executed by subhub/store.
//
//go:embed *.sql
var FS embed.FS
