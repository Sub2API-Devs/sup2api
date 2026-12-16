package verifier

import (
	"errors"
	"unicode/utf8"
)

// MaxStoredText bounds the text of one answer kept in the history (64 KiB):
// a normal answer is a few KiB, one that would not stop may run to the
// core's limit; the start shows what went wrong.
const MaxStoredText = 64 << 10

// RoundTrace is what one round sent and got, kept in the history.
type RoundTrace struct {
	Samples []Sample `json:"samples"`
	// Analysis is the verifier's word on the round (Ikale: the SDK's
	// decision, scored, partial, unscorable or not_model), empty when it
	// was not analyzed.
	Analysis string `json:"analysis,omitempty"`
	// Vote is the round's decision (Round.Vote).
	Vote           string   `json:"vote"`
	TopModel       string   `json:"top_model,omitempty"`
	TopProbability *float64 `json:"top_probability,omitempty"`
	ValidSamples   int      `json:"valid_samples"`
	// Error is why the round is short or failed.
	Error string `json:"error,omitempty"`
}

// Sample is one challenge of a round and every time it was sent.
type Sample struct {
	ExpectedCount int       `json:"expected_count"`
	Attempts      []Attempt `json:"attempts"`
	// Diagnostic is how the round's analysis read the last answer.
	Diagnostic *Diagnostic `json:"diagnostic,omitempty"`
}

// Diagnostic is how the detector read one answer (lmfpd.Diagnostic).
type Diagnostic struct {
	ParsedNumbers      int  `json:"parsed_numbers"`
	MinimumNumbers     int  `json:"minimum_numbers"`
	Accepted           bool `json:"accepted"`
	RawOutOfRangeCount int  `json:"raw_out_of_range_count"`
}

// Attempt is one send of a challenge.
type Attempt struct {
	// Status, ErrorCode and Error describe a failed probe.
	Status       int    `json:"status,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	Error        string `json:"error,omitempty"`
	FinishReason string `json:"finish_reason,omitempty"`
	InputTokens  int64  `json:"input_tokens,omitempty"`
	OutputTokens int64  `json:"output_tokens,omitempty"`
	// Text is the answer, cut to MaxStoredText; TextBytes is its length.
	Text      string `json:"text"`
	TextBytes int    `json:"text_bytes"`
	// Diagnostic is how the detector read this answer alone (none for a
	// failed probe).
	Diagnostic *Diagnostic `json:"diagnostic,omitempty"`
}

// NewAttempt records a probe's outcome.
func NewAttempt(a Answer, err error) Attempt {
	out := Attempt{FinishReason: a.FinishReason, InputTokens: a.InputTokens, OutputTokens: a.OutputTokens,
		Text: Clip(a.Text, MaxStoredText), TextBytes: len(a.Text)}
	var pe *ProbeError
	switch {
	case errors.As(err, &pe):
		out.Status, out.ErrorCode, out.Error = pe.StatusCode, pe.Code, pe.Message
	case err != nil:
		out.Error = err.Error()
	}
	return out
}

// Clip cuts s to at most n bytes, on a rune boundary.
func Clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
