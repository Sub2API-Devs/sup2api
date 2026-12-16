// Package ikale is the Ikale digital fingerprint verifier (Dubias, the
// lmfpd Go SDK): each round asks the account for three lists of numbers and
// the reference detector tells which of the models in its bank picks
// numbers that way.
package ikale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// ID is the verifier id.
const ID = "ikale"

const (
	// challengesPerRound is what one detector analysis takes; three valid
	// answers give a calibrated ranking.
	challengesPerRound = 3
	// refreshEvery is how long the reference data is used before it is
	// downloaded again (on the next use).
	refreshEvery = 24 * time.Hour
	// retryEvery spaces the attempts after a failed download.
	retryEvery = time.Minute
	// An answer is valid when it holds at least minValidNumbers numbers and
	// minValidShare of the count asked for: the threshold of lmfpd's
	// analysis (minimumNumbers in the SDK, which does not export it).
	minValidNumbers = 80
	minValidShare   = 0.55
)

// Analyzer scores the answers of one round (*lmfpd.Detector).
type Analyzer interface {
	Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error)
}

// Data is the loaded reference data.
type Data struct {
	Analyzer Analyzer
	// Models are the model ids of the reference bank.
	Models  []string
	BuiltAt string
}

// LoadFunc loads the reference data.
type LoadFunc func(ctx context.Context) (*Data, error)

// Verifier is the Ikale fingerprint verifier.
type Verifier struct {
	load LoadFunc
	now  func() time.Time
	// retry and clock space the re-sends of a verification's challenges.
	retry verifier.Retry
	clock verifier.Clock

	mu       sync.Mutex // serializes loads
	data     *Data
	loadedAt time.Time
	failedAt time.Time
}

// New returns the verifier; load nil downloads the published data
// (LoadPublished).
func New(load LoadFunc) *Verifier {
	if load == nil {
		load = LoadPublished
	}
	return &Verifier{load: load, now: time.Now, retry: verifier.DefaultRetry, clock: verifier.SystemClock}
}

func (v *Verifier) ID() string { return ID }

func (v *Verifier) Name() manifest.LocalizedText {
	return manifest.LocalizedText{"en": "Ikale Fingerprint (Dubias)", "zh": "Ikale 数字指纹（Dubias）"}
}

// Models are the models of the reference bank, empty until it is loaded.
func (v *Verifier) Models() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.data == nil {
		return []string{}
	}
	return append([]string(nil), v.data.Models...)
}

// Warm loads the reference data in the background when it is not loaded,
// so that Models soon lists the bank.
func (v *Verifier) Warm() {
	v.mu.Lock()
	loaded := v.data != nil
	v.mu.Unlock()
	if !loaded {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			_, _ = v.reference(ctx)
		}()
	}
}

// reference returns the reference data, downloading it when there is none
// or it is older than refreshEvery. A failed refresh keeps the data in use.
func (v *Verifier) reference(ctx context.Context) (*Data, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if v.data != nil && now.Sub(v.loadedAt) < refreshEvery {
		return v.data, nil
	}
	if !v.failedAt.IsZero() && now.Sub(v.failedAt) < retryEvery {
		if v.data != nil {
			return v.data, nil
		}
		return nil, errors.New("ikale: the reference data could not be downloaded a moment ago; retry later")
	}
	d, err := v.load(ctx)
	if err != nil {
		v.failedAt = now
		if v.data != nil {
			return v.data, nil
		}
		return nil, fmt.Errorf("ikale: load the reference data: %w", err)
	}
	v.data, v.loadedAt, v.failedAt = d, now, time.Time{}
	return d, nil
}

// Verify runs the rounds and aggregates their rankings. The re-sends of
// every round share one budget (verifier.Retry.Budget).
func (v *Verifier) Verify(ctx context.Context, claimedModel string, rounds int, probe verifier.ProbeFunc) (verifier.Verdict, error) {
	data, err := v.reference(ctx)
	if err != nil {
		return verifier.Verdict{}, err
	}
	rounds = verifier.ClampRounds(rounds)
	retry := v.retry.Start(v.clock)
	var ranked []verifier.Round
	var problems []string
	for i := range rounds {
		if err := ctx.Err(); err != nil {
			return verifier.Verdict{}, err
		}
		r, err := round(ctx, data.Analyzer, probe, retry)
		if err != nil {
			problems = append(problems, fmt.Sprintf("round %d: %v", i+1, err))
		}
		if len(r.Ranking) > 0 {
			ranked = append(ranked, r)
		}
	}
	verdict, ok := verifier.Aggregate(claimedModel, ranked)
	if !ok {
		return verifier.Verdict{}, errors.New(strings.Join(problems, "; "))
	}
	verdict.Message = strings.Join(problems, "; ")
	return verdict, nil
}

// round sends three challenges at once, then sends again, one challenge at
// a time, each that failed for a passing reason or got too few numbers
// (within retry), and ranks the answers. A round that ranks on fewer than
// three valid answers returns its ranking and why it is short.
func round(ctx context.Context, analyzer Analyzer, probe verifier.ProbeFunc, retry *verifier.Retrier) (verifier.Round, error) {
	challenges, err := lmfpd.GenerateChallenges(challengesPerRound)
	if err != nil {
		return verifier.Round{}, err
	}
	outputs := make([]lmfpd.Output, len(challenges))
	errs := make([]error, len(challenges))
	send := func(i int) { outputs[i].Text, errs[i] = probe(ctx, challenges[i].Prompt) }
	var wg sync.WaitGroup
	for i, c := range challenges {
		outputs[i].ExpectedCount = c.ExpectedCount
		wg.Go(func() { send(i) })
	}
	wg.Wait()
	for i := range challenges {
		for n := 1; resend(outputs[i], errs[i]) && retry.Wait(ctx, n); n++ {
			send(i)
		}
	}
	failed := errors.Join(errs...)
	if !slices.ContainsFunc(errs, func(e error) bool { return e == nil }) {
		return verifier.Round{}, fmt.Errorf("no answer: %w", failed)
	}
	a, err := analyzer.Analyze(outputs, false)
	if err != nil {
		return verifier.Round{}, err
	}
	r, err := Ranking(a)
	if err != nil || r.ValidSamples >= challengesPerRound {
		return r, err
	}
	short := fmt.Sprintf("%d/%d valid answers", r.ValidSamples, challengesPerRound)
	if failed != nil {
		return r, fmt.Errorf("%s: %w", short, failed)
	}
	return r, errors.New(short)
}

// resend reports whether a challenge is worth sending again: its probe
// failed for a passing reason, or it answered too few numbers.
func resend(o lmfpd.Output, err error) bool {
	if err != nil {
		return verifier.Retryable(err)
	}
	return !valid(o)
}

// valid reports whether the detector accepts the answer as a sample.
func valid(o lmfpd.Output) bool {
	minimum := max(minValidNumbers, int(math.Ceil(float64(o.ExpectedCount)*minValidShare)))
	return len(lmfpd.ParseNumbers(o.Text)) >= minimum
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

// noCache is a cache path that can be neither read nor created (its parent
// is a device), so lmfpd.Load always downloads to memory and never touches
// the disk: the plugin has no fs.data grant and Landlock refuses the
// default cache under the user's cache directory. The data is kept in the
// process instead (Verifier.reference).
var noCache = os.DevNull + "/lmfpd/data.bin"

// LoadPublished downloads the published reference data, trying each of
// lmfpd.DefaultDataURLs in turn, through the default HTTP transport (the
// host's egress tunnel).
func LoadPublished(ctx context.Context) (*Data, error) {
	var failures []error
	for _, source := range lmfpd.DefaultDataURLs {
		d, err := loadFrom(ctx, source)
		if err == nil {
			return d, nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", source, err))
	}
	return nil, errors.Join(failures...)
}

func loadFrom(ctx context.Context, source string) (*Data, error) {
	models, err := bankModels(ctx, source)
	if err != nil {
		return nil, err
	}
	det, err := lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: []string{source}, Cache: noCache})
	if err != nil {
		return nil, err
	}
	return &Data{Analyzer: det, Models: models, BuiltAt: det.BuiltAt()}, nil
}

// bankModels reads the model ids of the bank from bundle.json, which the
// detector does not expose.
func bankModels(ctx context.Context, source string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source+"bundle.json", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("bundle.json: HTTP %d", resp.StatusCode)
	}
	return ParseBundleModels(resp.Body)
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
