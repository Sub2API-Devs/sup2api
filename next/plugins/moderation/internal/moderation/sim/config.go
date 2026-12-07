package sim

import (
	"errors"
	"fmt"
)

// DefaultK is the default shingle size in runes.
const DefaultK = 4

// Config holds every tunable of the similar layer. DefaultConfig gives the
// values of the approved plan (thread 33 plan §3.3–§3.4).
type Config struct {
	// K is the shingle size in normalized runes.
	K int
	// Bands × Rows must equal Slots: b=32, r=4 puts the LSH knee near
	// J≈0.42, P(candidate)=1-(1-J^4)^32: 0.56 at 0.4, 0.87 at 0.5, 0.99 at 0.6.
	Bands, Rows int

	// LongText: a query longer than this many normalized runes is also
	// queried by windows.
	LongText int
	// WindowSizes are the window lengths in normalized runes; each size
	// slides with 50% overlap and its last window ends at the text's end.
	// The plan's 256 alone misses entries much shorter or longer than a
	// window (an entry of ~100 runes inside a 256 window has J≈0.4, which
	// the LSH finds only half the time), so 128 and 1024 are added.
	WindowSizes []int
	// MaxWindows caps the windows of one size; above it windows are picked
	// evenly over the text, the first and the last always included.
	MaxWindows int
	// MaxCandidates caps the candidates per index reranked exactly (the best
	// by signature estimate first).
	MaxCandidates int

	// MinIndex: an entry with fewer residual shingles is not indexed.
	MinIndex int
	// MinBlock: an entry with fewer residual shingles can only produce a
	// review, never a block.
	MinBlock int

	// BlockJaccard blocks on an auditor entry.
	BlockJaccard float64
	// ConfirmedJaccard / ConfirmedContainment block on a confirmed entry.
	ConfirmedJaccard     float64
	ConfirmedContainment float64
	// ReviewJaccard / ReviewContainment put a request in the review band.
	ReviewJaccard     float64
	ReviewContainment float64
}

// DefaultConfig returns the plan's defaults.
func DefaultConfig() Config {
	return Config{
		K:                    DefaultK,
		Bands:                32,
		Rows:                 4,
		LongText:             512,
		WindowSizes:          []int{128, 256, 1024},
		MaxWindows:           1024,
		MaxCandidates:        32,
		MinIndex:             15,
		MinBlock:             30,
		BlockJaccard:         0.85,
		ConfirmedJaccard:     0.80,
		ConfirmedContainment: 0.95,
		ReviewJaccard:        0.5,
		ReviewContainment:    0.9,
	}
}

// Validate reports a configuration the package cannot run with.
func (c *Config) Validate() error {
	switch {
	case c.K < 1 || c.K > 255:
		return fmt.Errorf("sim: K=%d out of range 1..255", c.K)
	case c.Bands < 1 || c.Rows < 1 || c.Bands*c.Rows != Slots:
		return fmt.Errorf("sim: bands×rows = %d×%d, must be %d", c.Bands, c.Rows, Slots)
	case c.LongText < 1 || c.MaxWindows < 2 || c.MaxCandidates < 1:
		return errors.New("sim: LongText, MaxWindows (>=2) and MaxCandidates must be positive")
	case c.MinIndex < 1 || c.MinBlock < c.MinIndex:
		return errors.New("sim: need 1 <= MinIndex <= MinBlock")
	}
	for _, w := range c.WindowSizes {
		if w <= c.K {
			return fmt.Errorf("sim: window size %d must exceed K=%d", w, c.K)
		}
	}
	for _, t := range []float64{c.BlockJaccard, c.ConfirmedJaccard, c.ConfirmedContainment, c.ReviewJaccard, c.ReviewContainment} {
		if t <= 0 || t > 1 {
			return fmt.Errorf("sim: threshold %v out of (0,1]", t)
		}
	}
	if c.ReviewJaccard > c.BlockJaccard || c.ReviewJaccard > c.ConfirmedJaccard {
		return errors.New("sim: ReviewJaccard must not exceed the block thresholds")
	}
	return nil
}
