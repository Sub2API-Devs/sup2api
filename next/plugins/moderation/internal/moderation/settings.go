package moderation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/moderation/sim"
)

// Legacy modes: the retired settings key mode (up to 0.15.x the master
// switch and the default level in one). 0.16.0 reads it only while enabled
// is absent (retiredKeys) and once to fill the binding modes (upgrade.go);
// the console keeps it as stored so that 0.15.x nodes of a rolling upgrade,
// or after a rollback, go on as before. Remove with retiredKeys.
const (
	ModeOff     = "off"
	ModeObserve = "observe"
	ModeEnforce = "enforce"
)

// Binding modes (flow_groups.mode, flow_accounts.mode; CONTRACTS §72.18):
// how the requests a binding covers are moderated.
const (
	BindingPost = "post" // in the background; the request is sent at once
	BindingPre  = "pre"  // first; a hit refuses the request
)

// Similarity block modes of a binding (sim_mode, simblock.go).
const (
	SimOff     = "off"
	SimShadow  = "shadow"
	SimEnforce = "enforce"
)

// Verdicts and actions of the 0.1 columns events.verdict / events.action, and
// the LLM verdicts of submit_verdict.
const (
	VerdictPass  = "pass"
	VerdictFlag  = "flag"
	VerdictBlock = "block"
	VerdictError = "error"

	ActionAllow = "allow"
	ActionDeny  = "deny"
)

// Record results (events.result).
const (
	ResultBlock      = "block"
	ResultHit        = "hit"
	ResultOverturned = "overturned"
	ResultError      = "error"
	ResultPass       = "pass"
)

// Category is one moderation category offered to the LLM.
type Category struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

// Settings is the plugin configuration (CONTRACTS §72.10; the keys and
// limits CheckSettings accepts). Of the keys retired in 0.11.0 only those of
// retiredKeys are read, from settings not saved since (transitional).
type Settings struct {
	// Enabled is the master switch (0.16.0; it replaced mode): off, no
	// binding applies.
	Enabled bool `json:"enabled"`

	InputMaxChars int `json:"input_max_chars"`
	MinChars      int `json:"min_chars"`
	// VerdictCacheDays is how long a cached verdict lives; 0 = no cache.
	VerdictCacheDays int `json:"verdict_cache_days"`
	MaxConcurrency   int `json:"max_concurrency"`
	QueueSize        int `json:"queue_size"`
	TTFTTimeoutMs    int `json:"ttft_timeout_ms"`

	// Chunking and admission (CONTRACTS §72.4, §72.5; 0.6.0). A request with
	// more chunks than input_max_chunks is sampled (0.16.0: always).
	InputMaxChunks int `json:"input_max_chunks"`
	InputMaxImages int `json:"input_max_images"`
	MaxInflightMB  int `json:"max_inflight_mb"`

	BlockStatus  int    `json:"block_status"`
	BlockMessage string `json:"block_message"`
	// FailPolicy (CONTRACTS §72.5, 0.10.0): what a pre request whose
	// moderation failed gets.
	FailPolicy string `json:"fail_policy"`

	RecordPass bool `json:"record_pass"`
	// StoreText keeps the moderated text and the raw messages of the
	// records (0.16.0: record_pass_input_message folded in).
	StoreText bool `json:"store_text"`

	HitRetentionDays int `json:"hit_retention_days"`
	// OtherRetentionDays keeps the overturned and the error records (0.16.0:
	// overturned_retention_days and error_retention_days in one).
	OtherRetentionDays int `json:"other_retention_days"`

	AutoWatch bool `json:"auto_watch"`
	WatchDays int  `json:"watch_days"`

	// Statistics, alerts and notifications (CONTRACTS §72.14).
	ErrorRateAlertPercent int    `json:"error_rate_alert_percent"`
	StatsRetentionDays    int    `json:"stats_retention_days"`
	NotifyWebhookURL      string `json:"notify_webhook_url"`
	NotifyWebhookSecret   string `json:"notify_webhook_secret"`

	// The similarity block (CONTRACTS §72.19, simblock.go).
	SimEnabled            bool    `json:"sim_enabled"`
	SimBlockThreshold     float64 `json:"sim_block_threshold"`
	SimReviewThreshold    float64 `json:"sim_review_threshold"`
	SimContainment        float64 `json:"sim_containment"`
	SimConfirmedThreshold float64 `json:"sim_confirmed_threshold"`
	SimMinShingles        int     `json:"sim_min_shingles"`

	// legacyMode and legacyJevSet are the retired keys mode and
	// jev_default_set as stored ("" and nil: absent), for the one-time
	// conversions of upgrade.go; legacyJevSet is also the default question
	// set until the settings drop it.
	legacyMode   string
	legacyJevSet *JevQuestions
}

// DefaultBlockMessage is the default deny message of a hit.
const DefaultBlockMessage = "Your request was blocked by content moderation. Please revise your input and try again."

// Settings fixed since 0.16.0 (CONTRACTS §72.10): what they were by default.
const (
	// cacheEntries caps the verdict cache of a node (cache_entries).
	cacheEntries = 100000
	// errorTextMaxChars is the text an error record keeps
	// (error_text_max_chars).
	errorTextMaxChars = 2000
	// passRetentionDays keeps the pass records (pass_retention_days).
	passRetentionDays = 3
)

// fail_policy: what a request whose moderation failed gets (failResponse).
const (
	FailOpen     = "open"      // it passes, recorded as an error
	FailClosePre = "close_pre" // a pre request is refused with 503
)

// MsgHistoryHit follows the deny message of a replayed hit: the hit is in content the request sent again - the history
// of a conversation, mostly - so rewording the new message does not help.
const MsgHistoryHit = "The conversation history contains content that was already flagged; please clear the context and try again."

// DefaultSettings returns the defaults of every setting.
func DefaultSettings() Settings {
	return Settings{
		InputMaxChars: 12000, MinChars: 2,
		VerdictCacheDays: 7,
		MaxConcurrency:   16, QueueSize: 1000, TTFTTimeoutMs: 10000,
		InputMaxChunks: 8, InputMaxImages: 8, MaxInflightMB: 128,
		BlockStatus: 403, BlockMessage: DefaultBlockMessage, FailPolicy: FailOpen,
		StoreText:        true,
		HitRetentionDays: 180, OtherRetentionDays: 30,
		AutoWatch: true, WatchDays: 30,
		ErrorRateAlertPercent: 5, StatsRetentionDays: 90,
		SimBlockThreshold: 0.85, SimReviewThreshold: 0.5, SimContainment: 0.9, SimConfirmedThreshold: 0.8, SimMinShingles: 30,
	}
}

var (
	categoryIDRe = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	baseURLRe    = regexp.MustCompile(`^https?://\S+$`)
)

// DecodeSettings is lenient: unknown keys and values of the wrong type are
// ignored, numbers are clamped into range. Only a non-object is an error.
func DecodeSettings(raw []byte) (Settings, error) {
	s := DefaultSettings()
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return s, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return s, err
	}
	d := decoder{m: m}
	d.general(&s)
	d.storage(&s)
	d.watch(&s)
	d.notify(&s)
	d.sim(&s)
	d.retired(&s)
	return s, nil
}

// decoder reads one raw settings document into a Settings.
type decoder struct {
	m map[string]json.RawMessage
}

func (d decoder) str(k string, dst *string) {
	if v, ok := d.m[k]; ok {
		var x string
		if json.Unmarshal(v, &x) == nil {
			*dst = x
		}
	}
}

func (d decoder) num(k string, dst *float64) bool {
	if v, ok := d.m[k]; ok {
		var x float64
		if json.Unmarshal(v, &x) == nil && !math.IsNaN(x) && !math.IsInf(x, 0) {
			*dst = x
			return true
		}
	}
	return false
}

func (d decoder) integer(k string, dst *int, lo, hi int) {
	var f float64
	if d.num(k, &f) {
		*dst = clampInt(int(math.Round(math.Max(math.Min(f, 1e12), -1e12))), lo, hi)
	} else {
		*dst = clampInt(*dst, lo, hi)
	}
}

func (d decoder) boolean(k string, dst *bool) {
	if v, ok := d.m[k]; ok {
		var x bool
		if json.Unmarshal(v, &x) == nil {
			*dst = x
		}
	}
}

// has: the key holds a value (null counts as absent).
func (d decoder) has(k string) bool {
	v, ok := d.m[k]
	return ok && string(v) != "null"
}

// retiredKey is a removed key that is still read while its successor is
// absent. The core keeps the stored values until the settings are saved
// again, and the console folds them into their successors when it saves
// (settingsForm.ts RETIRED), so only settings not saved since hold them
// (CONTRACTS §72.10). The keys 0.16.0 retired without a successor
// (escalate_*, ban_*, hit_replay, input_overflow, cache_entries,
// record_overturned, record_errors, record_pass_input_message,
// error_text_max_chars, pass_retention_days, api_key) are not read at all.
//
// Transitional: remove them, and RETIRED, in the first release after every
// deployment has saved its moderation settings once under 0.16.0 (its GET
// /plugins/moderation/settings holds none of these keys but mode, which the
// console keeps for 0.15.x nodes; 0.17.0 drops it).
type retiredKey struct {
	key, successor string
	read           func(d decoder, s *Settings)
}

// retiredKeys are the only retired keys read; nothing else of them is.
var retiredKeys = []retiredKey{
	// 0 keeps the verdict cache off, anything else is rounded up to whole
	// days (at most 7, the old maximum of 604800 seconds).
	{"cache_ttl_seconds", "verdict_cache_days", func(d decoder, s *Settings) {
		var ttl float64
		if d.num("cache_ttl_seconds", &ttl) {
			s.VerdictCacheDays = clampInt(int(math.Ceil(min(ttl, 604800)/86400)), 0, 7)
		}
	}},
	// 0.1 kept every record retention_days: settings without
	// hit_retention_days keep the hits at least as long (as 0.10.0 did).
	{"retention_days", "hit_retention_days", func(d decoder, s *Settings) {
		days := 0
		d.integer("retention_days", &days, 1, 3650)
		s.HitRetentionDays = max(s.HitRetentionDays, days)
	}},
	// mode off was the master switch off.
	{"mode", "enabled", func(d decoder, s *Settings) { s.Enabled = s.legacyMode != "" && s.legacyMode != ModeOff }},
	// The overturned and the error records are kept as long as the longer
	// of the two retentions was.
	{"overturned_retention_days", "other_retention_days", foldOtherRetention},
	{"error_retention_days", "other_retention_days", foldOtherRetention},
}

// foldOtherRetention reads overturned_retention_days and
// error_retention_days into other_retention_days: the longer one (each
// absent one counts as its old default, 30 and 7).
func foldOtherRetention(d decoder, s *Settings) {
	overturned, errs := 30, 7
	d.integer("overturned_retention_days", &overturned, 1, 3650)
	d.integer("error_retention_days", &errs, 1, 3650)
	s.OtherRetentionDays = max(overturned, errs)
}

// retired applies retiredKeys.
func (d decoder) retired(s *Settings) {
	for _, r := range retiredKeys {
		if d.has(r.key) && !d.has(r.successor) {
			r.read(d, s)
		}
	}
}

func (d decoder) enum(k string, dst *string, allowed ...string) {
	var x string
	d.str(k, &x)
	x = strings.ToLower(strings.TrimSpace(x))
	for _, a := range allowed {
		if x == a {
			*dst = x
			return
		}
	}
}

func (d decoder) general(s *Settings) {
	d.boolean("enabled", &s.Enabled)
	d.enum("mode", &s.legacyMode, ModeOff, ModeObserve, ModeEnforce)
	d.integer("input_max_chars", &s.InputMaxChars, 256, 100000)
	d.integer("min_chars", &s.MinChars, 0, 1000)
	d.integer("verdict_cache_days", &s.VerdictCacheDays, 0, 30)
	d.integer("max_concurrency", &s.MaxConcurrency, 1, 256)
	d.integer("ttft_timeout_ms", &s.TTFTTimeoutMs, 1000, 60000)
	d.integer("queue_size", &s.QueueSize, 1, 100000)
	d.integer("input_max_chunks", &s.InputMaxChunks, 1, 32)
	d.integer("input_max_images", &s.InputMaxImages, 0, 32)
	d.integer("max_inflight_mb", &s.MaxInflightMB, 16, 4096)
	d.integer("block_status", &s.BlockStatus, 400, 599)
	d.str("block_message", &s.BlockMessage)
	s.BlockMessage = textutil.TruncateRunes(strings.TrimSpace(s.BlockMessage), 500)
	if s.BlockMessage == "" {
		s.BlockMessage = DefaultBlockMessage
	}
	d.enum("fail_policy", &s.FailPolicy, FailOpen, FailClosePre)
	if v, ok := d.m["jev_default_set"]; ok {
		var q JevQuestions
		if json.Unmarshal(v, &q) == nil && q.Validate() == nil {
			s.legacyJevSet = &q
		}
	}
}

func (d decoder) storage(s *Settings) {
	d.boolean("record_pass", &s.RecordPass)
	d.boolean("store_text", &s.StoreText)
	d.integer("hit_retention_days", &s.HitRetentionDays, 1, 3650)
	d.integer("other_retention_days", &s.OtherRetentionDays, 1, 3650)
}

func (d decoder) watch(s *Settings) {
	d.boolean("auto_watch", &s.AutoWatch)
	d.integer("watch_days", &s.WatchDays, 1, 365)
}

func (d decoder) sim(s *Settings) {
	d.boolean("sim_enabled", &s.SimEnabled)
	d.fraction("sim_block_threshold", &s.SimBlockThreshold)
	d.fraction("sim_review_threshold", &s.SimReviewThreshold)
	d.fraction("sim_containment", &s.SimContainment)
	d.fraction("sim_confirmed_threshold", &s.SimConfirmedThreshold)
	d.integer("sim_min_shingles", &s.SimMinShingles, 1, 1000)
}

// fraction reads a number between 0 and 1 (clamped).
func (d decoder) fraction(k string, dst *float64) {
	var f float64
	if d.num(k, &f) {
		*dst = math.Max(0, math.Min(f, 1))
	}
}

func (d decoder) notify(s *Settings) {
	d.integer("error_rate_alert_percent", &s.ErrorRateAlertPercent, 0, 100)
	d.integer("stats_retention_days", &s.StatsRetentionDays, 7, 3650)
	d.str("notify_webhook_url", &s.NotifyWebhookURL)
	s.NotifyWebhookURL = strings.TrimSpace(s.NotifyWebhookURL)
	if s.NotifyWebhookURL != "" && (!baseURLRe.MatchString(s.NotifyWebhookURL) || utf8.RuneCountInString(s.NotifyWebhookURL) > 1000) {
		s.NotifyWebhookURL = "" // ValidateSettings rejects it on save (CheckSettings); a stored bad value turns notices off
	}
	d.str("notify_webhook_secret", &s.NotifyWebhookSecret)
	s.NotifyWebhookSecret = textutil.TruncateRunes(strings.TrimSpace(s.NotifyWebhookSecret), 200)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// config is the compiled, immutable runtime view of Settings.
type config struct {
	Settings

	settingsHash string
	cacheTTL     time.Duration
	ttft         time.Duration
	watchFor     time.Duration
	retention    map[string]time.Duration // by result
	jevDefault   JevQuestions
	limits       planLimits // chunking of the moderated content
	maxInflight  int64      // bytes of hook requests in progress (max_inflight_mb)
	simCfg       sim.Config // the similarity block's thresholds (simConfig)
}

// compile derives the runtime config from settings.
func compile(s Settings) *config {
	c := &config{Settings: s}
	c.limits = planLimits{maxChars: s.InputMaxChars, maxChunks: s.InputMaxChunks, maxImages: s.InputMaxImages}
	c.maxInflight = int64(s.MaxInflightMB) << 20
	c.simCfg = simConfig(s)
	c.cacheTTL = time.Duration(s.VerdictCacheDays) * 24 * time.Hour
	c.ttft = time.Duration(s.TTFTTimeoutMs) * time.Millisecond
	c.watchFor = time.Duration(s.WatchDays) * 24 * time.Hour
	day := 24 * time.Hour
	c.retention = map[string]time.Duration{
		ResultBlock: time.Duration(s.HitRetentionDays) * day, ResultHit: time.Duration(s.HitRetentionDays) * day,
		ResultOverturned: time.Duration(s.OtherRetentionDays) * day,
		ResultError:      time.Duration(s.OtherRetentionDays) * day, ResultPass: passRetentionDays * day,
	}
	// Until the settings drop jev_default_set, the auditors that ask the
	// default set ask it: upgrade.go copies it into them once.
	c.jevDefault, _ = DefaultQuestions(s.legacyJevSet)
	return c
}

// replayMessage is the deny message of a replayed hit.
func (c *config) replayMessage() string {
	return c.BlockMessage + " " + MsgHistoryHit
}

// retentionCut reports whether c keeps some records or statistics for a
// shorter time than old.
func (c *config) retentionCut(old *config) bool {
	for result, keep := range c.retention {
		if keep < old.retention[result] {
			return true
		}
	}
	return c.StatsRetentionDays < old.StatsRetentionDays
}

// settingsDigest is a short sha256 of the raw settings JSON (tells nodes
// apart while a change propagates).
func settingsDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:6])
}

// globMatch matches s against pattern with * (any run) and ? (one rune).
func globMatch(pattern, s string) bool {
	px, sx := 0, 0
	nextPx, nextSx := -1, -1
	for px < len(pattern) || sx < len(s) {
		if px < len(pattern) {
			switch c := pattern[px]; c {
			case '*':
				nextPx, nextSx = px, sx+1
				px++
				continue
			case '?':
				if sx < len(s) {
					_, n := utf8.DecodeRuneInString(s[sx:])
					px++
					sx += n
					continue
				}
			default:
				if sx < len(s) && s[sx] == c {
					px++
					sx++
					continue
				}
			}
		}
		if nextSx > 0 && nextSx <= len(s) {
			px, sx = nextPx, nextSx
			continue
		}
		return false
	}
	return true
}
