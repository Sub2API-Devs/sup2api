package manifest

import (
	"regexp"
	"strings"
)

// UsageFilterSum is the one array query a usage path may use: sum a numeric
// field over the elements of an array whose key field equals a literal,
//
//	<Array>.#(<Key>=="<Value>")#.<Field>
//
// e.g. usageMetadata.candidatesTokensDetails.#(modality=="IMAGE")#.tokenCount,
// Gemini's image output tokens (a per-modality breakdown). The spelling is
// gjson's "all matches" query, so the path reads the same in gjson; but the
// host evaluates it itself (usagerules.Path), and the manifest check admits
// nothing else of gjson's query language.
type UsageFilterSum struct {
	Array string // plain key path of the array
	Key   string // element field compared with Value
	Value string // literal the element's Key must equal (as a string)
	Field string // plain key path, inside the element, of the number summed
}

// usageFilterSumRe matches the filter-sum form. The key is one identifier;
// the literal is letters, digits, '_', '-', '.', ':' and spaces - enough for
// enum values such as "IMAGE", and nothing that would need escaping or that
// clashes with the "+" of a sum. The array and field paths are checked by the
// caller as plain paths.
var usageFilterSumRe = regexp.MustCompile(`^(.+)\.#\(([A-Za-z_][A-Za-z0-9_]*)=="([A-Za-z0-9_.: -]*)"\)#\.(.+)$`)

// ParseUsageFilterSum reports whether p is spelt as a filter-sum path and
// splits it. It checks only the shape: the array and field parts still have
// to be valid plain paths (ValidUsagePath in manifest/check), and neither may
// contain another query.
func ParseUsageFilterSum(p string) (UsageFilterSum, bool) {
	m := usageFilterSumRe.FindStringSubmatch(p)
	if m == nil || strings.ContainsAny(m[1], "#()") || strings.ContainsAny(m[4], "#()") {
		return UsageFilterSum{}, false
	}
	return UsageFilterSum{Array: m[1], Key: m[2], Value: m[3], Field: m[4]}, true
}
