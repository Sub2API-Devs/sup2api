package store

import (
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// UnixTime converts stored Unix seconds; an unknown time (zero or less) is nil.
func UnixTime(sec int64) *time.Time {
	if sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0).UTC()
	return &t
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// EscapeLike makes text match itself in LIKE and ILIKE patterns.
func EscapeLike(text string) string { return likeEscaper.Replace(text) }

// UniqueIDs returns the positive IDs without repetitions, in their first order.
func UniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// AccountOrder is the ORDER BY of an account list. Unknown names sort newest first.
func AccountOrder(name string) clause.OrderByColumn {
	column, desc := "id", true
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "id_asc":
		desc = false
	case "created_desc":
		column = "created_at"
	case "last_used_desc":
		column = "last_used_at"
	}
	return clause.OrderByColumn{Column: clause.Column{Name: column}, Desc: desc}
}

// Page selects a page of rows: Page and PageSize when PageSize is positive, else Limit and Offset. All zero selects
// everything.
type Page struct {
	Page     int
	PageSize int
	Limit    int
	Offset   int
}

// Apply adds the page to q.
func (p Page) Apply(q *gorm.DB) *gorm.DB {
	switch {
	case p.PageSize > 0:
		return q.Limit(p.PageSize).Offset((max(p.Page, 1) - 1) * p.PageSize)
	case p.Limit > 0:
		return q.Limit(p.Limit).Offset(max(p.Offset, 0))
	}
	return q
}
