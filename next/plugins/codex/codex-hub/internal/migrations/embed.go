package migrations

import (
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// FS embeds all SQL migration files for the codex_hub schema.
//
//go:embed *.sql
var FS embed.FS

// File represents one versioned SQL migration script.
type File struct {
	Version string
	SQL     string
}

// List returns all embedded *.sql migrations ordered lexicographically by filename.
func List() ([]File, error) {
	entries, err := fs.ReadDir(FS, ".")
	if err != nil {
		return nil, fmt.Errorf("migrations: read embedded dir: %w", err)
	}
	var out []File
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		raw, err := FS.ReadFile(entry.Name())
		if err != nil {
			return nil, fmt.Errorf("migrations: read %s: %w", entry.Name(), err)
		}
		out = append(out, File{
			Version: entry.Name(),
			SQL:     string(raw),
		})
	}
	slices.SortFunc(out, func(a, b File) int {
		return strings.Compare(a.Version, b.Version)
	})
	return out, nil
}
