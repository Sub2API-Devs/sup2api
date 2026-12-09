package sim

// overlap counts the common elements of two sorted sets.
func overlap(a, b []uint64) int {
	n, i, j := 0, 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			n++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return n
}

// Jaccard is |a∩b| / |a∪b| of two sorted sets without duplicates (as
// SetOf returns). Two empty sets have similarity 0.
func Jaccard(a, b []uint64) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	n := overlap(a, b)
	return float64(n) / float64(len(a)+len(b)-n)
}

// Containment is |entry∩query| / |entry|: how much of an indexed entry's
// residual appears in the query (1 when the entry is embedded verbatim in a
// longer text). An empty entry has containment 0.
func Containment(entry, query []uint64) float64 {
	if len(entry) == 0 {
		return 0
	}
	return float64(overlap(entry, query)) / float64(len(entry))
}
