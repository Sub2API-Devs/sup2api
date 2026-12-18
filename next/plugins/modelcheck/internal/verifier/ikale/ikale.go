// Package ikale is the Ikale digital fingerprint verifier (Dubias, the
// lmfpd Go SDK): each round asks the account for three lists of numbers and
// the reference detector tells which of the models in its bank picks
// numbers that way. The reference data is built into the plugin (package
// refdata), one fixed version per plugin version.
package ikale

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier/ikale/refdata"
)

// ID is the verifier id.
const ID = "ikale"

// challengesPerRound is what one detector analysis takes; three valid
// answers give a calibrated ranking.
const challengesPerRound = 3

// Analyzer scores the answers of one round (*lmfpd.Detector).
type Analyzer interface {
	Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error)
}

// Data is the loaded reference data.
type Data struct {
	Analyzer Analyzer
	BuiltAt  string
}

// LoadFunc loads the reference data.
type LoadFunc func() (*Data, error)

// Verifier is the Ikale fingerprint verifier.
type Verifier struct {
	models []string
	data   func() (*Data, error)
	// retry and clock space the re-sends of a verification's challenges.
	retry verifier.Retry
	clock verifier.Clock
}

// New returns the verifier on the built-in reference data. The detector is
// decoded on first use, once.
func New() *Verifier {
	models, err := ParseBundleModels(bytes.NewReader(refdata.Bundle))
	if err != nil {
		panic("ikale: the built-in reference data: " + err.Error())
	}
	return newVerifier(models, LoadBuiltIn)
}

func newVerifier(models []string, load LoadFunc) *Verifier {
	return &Verifier{models: models, data: sync.OnceValues(load), retry: verifier.DefaultRetry, clock: verifier.SystemClock}
}

// LoadBuiltIn decodes the reference data built into the plugin.
func LoadBuiltIn() (*Data, error) {
	det, err := lmfpd.LoadBundle(refdata.Bundle, refdata.Detector)
	if err != nil {
		return nil, fmt.Errorf("ikale: the built-in reference data: %w", err)
	}
	return &Data{Analyzer: det, BuiltAt: det.BuiltAt()}, nil
}

func (v *Verifier) ID() string { return ID }

func (v *Verifier) Name() manifest.LocalizedText {
	return manifest.LocalizedText{"en": "Ikale Fingerprint (Dubias)", "zh": "Ikale 数字指纹（Dubias）"}
}

// Models are the models of the built-in reference bank.
func (v *Verifier) Models() []string { return slices.Clone(v.models) }

// Verify runs the rounds and judges them (verifier.Aggregate). Each round's
// re-sends have a budget of their own (verifier.Retry.Budget).
func (v *Verifier) Verify(ctx context.Context, claimedModel string, rounds int, probe verifier.ProbeFunc) (verifier.Verdict, error) {
	data, err := v.data()
	if err != nil {
		return verifier.Verdict{}, err
	}
	rounds = verifier.ClampRounds(rounds)
	all := make([]verifier.Round, 0, rounds)
	var problems []string
	judge := func() (verifier.Verdict, bool) {
		verdict, ok := verifier.Aggregate(claimedModel, all)
		verdict.ReferenceVersion = data.BuiltAt
		verdict.Message = strings.Join(problems, "; ")
		return verdict, ok
	}
	for i := range rounds {
		if err := ctx.Err(); err != nil {
			// The rounds run so far still go into the history.
			verdict, _ := judge()
			return verdict, err
		}
		r, err := v.round(ctx, data.Analyzer, probe)
		if err != nil {
			r.Trace.Error = err.Error()
			problems = append(problems, fmt.Sprintf("round %d: %v", i+1, err))
		}
		all = append(all, r)
	}
	verdict, ok := judge()
	if !ok {
		return verdict, errors.New(verdict.Message)
	}
	return verdict, nil
}

// challenge is one challenge of a round: the output the detector scores,
// the probe's error and the trace.
type challenge struct {
	prompt string
	output lmfpd.Output
	err    error
	ok     bool // the detector accepts the answer
	sample verifier.Sample
}

// send probes the challenge and records the attempt; an answer is checked
// by the detector alone (diagnose).
func (c *challenge) send(ctx context.Context, analyzer Analyzer, probe verifier.ProbeFunc) {
	ans, err := probe(ctx, c.prompt)
	att := verifier.NewAttempt(ans, err)
	c.output.Text, c.err, c.ok = "", err, false
	if err == nil {
		c.output.Text = ans.Text
		att.Diagnostic = diagnose(analyzer, c.output)
		c.ok = att.Diagnostic != nil && att.Diagnostic.Accepted
	}
	c.sample.Attempts = append(c.sample.Attempts, att)
}

// resend reports whether the challenge is worth sending again: its probe
// failed for a passing reason, or the detector does not accept its answer.
func (c *challenge) resend() bool {
	if c.err != nil {
		return verifier.Retryable(c.err)
	}
	return !c.ok
}

// round sends three challenges at once, then sends again, one challenge at
// a time, each that failed for a passing reason or got an answer the
// detector does not accept (within the round's own retry budget, which
// starts when the first sends ended), and ranks the answers. A round
// that ranks on fewer than three valid answers returns its ranking and why
// it is short. The round's trace is filled either way.
func (v *Verifier) round(ctx context.Context, analyzer Analyzer, probe verifier.ProbeFunc) (verifier.Round, error) {
	generated, err := lmfpd.GenerateChallenges(challengesPerRound)
	if err != nil {
		return verifier.Round{}, err
	}
	cs := make([]*challenge, len(generated))
	var wg sync.WaitGroup
	for i, g := range generated {
		cs[i] = &challenge{prompt: g.Prompt, output: lmfpd.Output{ExpectedCount: g.ExpectedCount}, sample: verifier.Sample{ExpectedCount: g.ExpectedCount}}
		wg.Go(func() { cs[i].send(ctx, analyzer, probe) })
	}
	wg.Wait()
	retry := v.retry.Start(v.clock)
	for _, c := range cs {
		for n := 1; c.resend() && retry.Wait(ctx, n); n++ {
			c.send(verifier.WithProbeLimit(ctx, retry.Left()), analyzer, probe)
		}
	}
	r := verifier.Round{Trace: verifier.RoundTrace{Samples: make([]verifier.Sample, len(cs))}}
	outputs := make([]lmfpd.Output, len(cs))
	errs := make([]error, len(cs))
	for i, c := range cs {
		r.Trace.Samples[i], outputs[i], errs[i] = c.sample, c.output, c.err
	}
	failed := errors.Join(errs...)
	if !slices.ContainsFunc(errs, func(e error) bool { return e == nil }) {
		return r, fmt.Errorf("no answer: %w", failed)
	}
	a, err := analyzer.Analyze(outputs, false)
	if err != nil {
		return r, err
	}
	r.Trace.Analysis = a.Decision
	for _, d := range a.Diagnostics {
		if d.Index >= 0 && d.Index < len(r.Trace.Samples) {
			r.Trace.Samples[d.Index].Diagnostic = diagnostic(d)
		}
	}
	ranked, err := Ranking(a)
	r.Ranking, r.ValidSamples = ranked.Ranking, ranked.ValidSamples
	r.Trace.ValidSamples = r.ValidSamples
	if err != nil || r.ValidSamples >= challengesPerRound {
		return r, err
	}
	short := fmt.Sprintf("%d/%d valid answers", r.ValidSamples, challengesPerRound)
	if failed != nil {
		return r, fmt.Errorf("%s: %w", short, failed)
	}
	return r, errors.New(short)
}

// diagnose is how the detector reads one answer alone: whether it accepts
// it as a sample (lmfpd's threshold, which the SDK does not export). nil
// when the detector cannot read it.
func diagnose(analyzer Analyzer, o lmfpd.Output) *verifier.Diagnostic {
	a, err := analyzer.Analyze([]lmfpd.Output{o}, false)
	if err != nil || len(a.Diagnostics) == 0 {
		return nil
	}
	return diagnostic(a.Diagnostics[0])
}

func diagnostic(d lmfpd.Diagnostic) *verifier.Diagnostic {
	return &verifier.Diagnostic{ParsedNumbers: d.ParsedNumbers, MinimumNumbers: d.MinimumNumbers, Accepted: d.Accepted,
		RawOutOfRangeCount: d.RawOutOfRangeCount}
}

// Ranking is the ranking of an analysis and its valid answers, or why
// there is no ranking.
func Ranking(a *lmfpd.Analysis) (verifier.Round, error) {
	if len(a.Results) == 0 {
		reason := a.Evidence.Reason
		if reason == "" {
			reason = a.Decision
		}
		return verifier.Round{}, fmt.Errorf("not ranked (%s): %s", a.Decision, reason)
	}
	out := verifier.Round{Ranking: make([]verifier.Ranked, len(a.Results)), ValidSamples: a.UsedOutputs}
	for i, r := range a.Results {
		out.Ranking[i] = verifier.Ranked{Model: r.Model, Score: r.Score, Probability: r.Probability}
	}
	return out, nil
}

// ParseBundleModels returns the model ids listed in a bundle.json.
func ParseBundleModels(r io.Reader) ([]string, error) {
	var b struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.NewDecoder(r).Decode(&b); err != nil {
		return nil, fmt.Errorf("bundle.json: %w", err)
	}
	out := make([]string, 0, len(b.Models))
	for _, m := range b.Models {
		if m.ID != "" {
			out = append(out, m.ID)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("bundle.json lists no model")
	}
	return out, nil
}
