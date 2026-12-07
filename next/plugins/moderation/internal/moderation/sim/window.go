package sim

// Window is a range of normalized runes [Start, End) a query was signed
// over. Window 0 of a query is always the whole text.
type Window struct {
	Start, End int
}

// Windows lists the windows a query of n normalized runes is checked
// over: the whole text, and when n > LongText, for every window size, a
// sliding window with 50% overlap whose last position ends at the text's
// end, so that nothing in the middle is skipped. With more than MaxWindows
// positions for one size, MaxWindows of them are picked evenly, the first
// and the last always included.
func (c *Config) Windows(n int) []Window {
	if n <= 0 {
		return nil
	}
	out := []Window{{0, n}}
	if n <= c.LongText {
		return out
	}
	for _, size := range c.WindowSizes {
		if size >= n {
			continue
		}
		step := max(size/2, 1)
		var starts []int
		for s := 0; ; s += step {
			if s+size >= n {
				starts = append(starts, n-size)
				break
			}
			starts = append(starts, s)
		}
		if len(starts) > c.MaxWindows {
			starts = pickEven(starts, c.MaxWindows)
		}
		for _, s := range starts {
			out = append(out, Window{s, s + size})
		}
	}
	return out
}

// pickEven keeps k (>= 2) elements spread evenly, first and last included.
func pickEven(xs []int, k int) []int {
	out := make([]int, k)
	last := len(xs) - 1
	for i := range out {
		out[i] = xs[i*last/(k-1)]
	}
	return out
}
