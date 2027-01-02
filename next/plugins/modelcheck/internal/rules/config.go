// Package rules is the configuration of model verification and the rules
// that pick, for an account, the models to verify: an account override,
// else the group rules that reach it.
package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// Schedule modes.
const (
	ScheduleOff   = "off"
	ScheduleEvery = "every"
	ScheduleCron  = "cron"
)

// Group rule scopes.
const (
	ScopeAll      = "all"
	ScopeAccounts = "accounts"
)

// Account override modes. ModeFollow is never stored: it removes the
// override.
const (
	ModeFollow = "follow"
	ModeCustom = "custom"
	ModeExempt = "exempt"
)

// Target sources.
const (
	SourceAccount = "account"
	SourceGroup   = "group"
)

// MinEvery is the shortest period of the periodic verification.
const MinEvery = 10 * time.Minute

// Config is the configuration document. A document saved before 0.3.4 may
// carry "rounds", and one saved in 0.3.4–0.3.9 may carry "account_statuses":
// legacy auto_disabled=false maps to AutoRecoverDisabled=false, legacy active
// and disabled (and rounds) are ignored on reading, and neither legacy field
// is written on save.
type Config struct {
	Enabled               bool                       `json:"enabled"`
	Verifier              string                     `json:"verifier"`
	ScheduleMode          string                     `json:"schedule_mode"`
	Every                 string                     `json:"every"`
	Cron                  string                     `json:"cron"`
	TriggerOnAdd          bool                       `json:"trigger_on_add"`
	AutoDisableOnMismatch bool                       `json:"auto_disable_on_mismatch"`
	AutoRecoverDisabled   bool                       `json:"auto_recover_disabled"`
	Groups                []GroupRule                `json:"groups"`
	Accounts              map[string]AccountOverride `json:"accounts"`
}

// PluginKey is the manifest key the core writes to accounts.auto_disabled_source
// when modelcheck disables an account via SetInspectedAccountAutoState.
const PluginKey = "modelcheck"

// Account statuses of the directory (InspectableAccount.status): the core
// writes only these three; an automatic disable (usage limit, mismatch, ...)
// is auto_disabled whatever its release time.
const (
	StatusActive       = "active"
	StatusDisabled     = "disabled"
	StatusAutoDisabled = "auto_disabled"
)

// UnmarshalJSON reads Config and preserves the user's choice from pre-0.3.10
// account_statuses when auto_recover_disabled is absent: explicit
// auto_disabled=false becomes false, missing or true becomes true, and legacy
// active/disabled flags are ignored.
//
// Removal condition: delete UnmarshalJSON's account_statuses fallback once
// every environment has upgraded to 0.3.10, saved its configuration at least
// once, and will no longer roll back to 0.3.9 (CONTRACTS §164.17).
func (c *Config) UnmarshalJSON(data []byte) error {
	type plain Config
	var raw struct {
		plain
		AutoRecoverDisabled *bool `json:"auto_recover_disabled"`
		AccountStatuses     *struct {
			AutoDisabled *bool `json:"auto_disabled"`
		} `json:"account_statuses"`
	}
	raw.plain = plain(*c)
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = Config(raw.plain)
	switch {
	case raw.AutoRecoverDisabled != nil:
		c.AutoRecoverDisabled = *raw.AutoRecoverDisabled
	case raw.AccountStatuses != nil && raw.AccountStatuses.AutoDisabled != nil:
		c.AutoRecoverDisabled = *raw.AccountStatuses.AutoDisabled
	default:
		c.AutoRecoverDisabled = true
	}
	return nil
}

// Verifies reports whether an account with status and autoDisabledSource
// (InspectableAccount.auto_disabled_source) is verified: enabled accounts
// always are; accounts whose active automatic disable has source PluginKey are
// verified while AutoRecoverDisabled is on; manually disabled accounts and
// accounts auto-disabled by any other source never are.
func (c Config) Verifies(status, autoDisabledSource string) bool {
	switch status {
	case StatusActive:
		return true
	case StatusAutoDisabled:
		return c.AutoRecoverDisabled && autoDisabledSource == PluginKey
	default:
		return false
	}
}

// GroupRule verifies Models on the accounts of a group: all of them, or
// the listed ones.
type GroupRule struct {
	GroupID    int64    `json:"group_id"`
	Scope      string   `json:"scope"`
	AccountIDs []int64  `json:"account_ids"`
	Models     []string `json:"models"`
	Verifier   string   `json:"verifier,omitempty"`
}

// AccountOverride replaces the group rules for one account.
type AccountOverride struct {
	Mode     string   `json:"mode"`
	Models   []string `json:"models"`
	Verifier string   `json:"verifier,omitempty"`
}

// Default is the configuration before one is saved.
func Default() Config {
	return Config{
		Enabled:             true,
		Verifier:            "ikale",
		ScheduleMode:        ScheduleOff,
		Every:               "24h",
		AutoRecoverDisabled: true,
		Groups:              []GroupRule{},
		Accounts:            map[string]AccountOverride{},
	}
}

// Normalize fills the defaults, cleans the lists and checks every field;
// known tells the registered verifier ids.
func (c *Config) Normalize(known func(string) bool) error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if c.Verifier == "" {
		c.Verifier = Default().Verifier
	}
	if !known(c.Verifier) {
		bad("verifier: unknown verifier %q", c.Verifier)
	}
	if c.ScheduleMode == "" {
		c.ScheduleMode = ScheduleOff
	}
	c.Every, c.Cron = strings.TrimSpace(c.Every), strings.TrimSpace(c.Cron)
	if c.Every == "" {
		c.Every = Default().Every
	}
	switch c.ScheduleMode {
	case ScheduleOff:
	case ScheduleEvery:
		if _, err := c.EveryDuration(); err != nil {
			bad("every: %v", err)
		}
	case ScheduleCron:
		if err := CheckCron(c.Cron); err != nil {
			bad("cron: %v", err)
		}
	default:
		bad("schedule_mode: must be off, every or cron")
	}
	if c.Groups == nil {
		c.Groups = []GroupRule{}
	}
	for i := range c.Groups {
		g := &c.Groups[i]
		f := fmt.Sprintf("groups[%d]", i)
		if g.GroupID <= 0 {
			bad("%s.group_id: must be a group id", f)
		}
		g.Models = CleanModels(g.Models)
		if len(g.Models) == 0 {
			bad("%s.models: at least one model", f)
		}
		g.AccountIDs = cleanIDs(g.AccountIDs)
		switch g.Scope {
		case ScopeAll:
			g.AccountIDs = []int64{}
		case ScopeAccounts:
			if len(g.AccountIDs) == 0 {
				bad("%s.account_ids: at least one account", f)
			}
		default:
			bad("%s.scope: must be all or accounts", f)
		}
		if g.Verifier != "" && !known(g.Verifier) {
			bad("%s.verifier: unknown verifier %q", f, g.Verifier)
		}
	}
	if c.Accounts == nil {
		c.Accounts = map[string]AccountOverride{}
	}
	for key, o := range c.Accounts {
		f := "accounts." + key
		if id, err := strconv.ParseInt(key, 10, 64); err != nil || id <= 0 || strconv.FormatInt(id, 10) != key {
			bad("%s: the key must be an account id", f)
		}
		if o.Mode == ModeFollow {
			delete(c.Accounts, key)
			continue
		}
		if err := o.normalize(known); err != nil {
			bad("%s.%v", f, err)
		}
		c.Accounts[key] = o
	}
	return errors.Join(errs...)
}

// NormalizeOverride checks one account override; ModeFollow passes.
func NormalizeOverride(o *AccountOverride, known func(string) bool) error {
	if o.Mode == ModeFollow {
		o.Models = []string{}
		return nil
	}
	return o.normalize(known)
}

func (o *AccountOverride) normalize(known func(string) bool) error {
	o.Models = CleanModels(o.Models)
	switch o.Mode {
	case ModeCustom:
		if len(o.Models) == 0 {
			return errors.New("models: at least one model")
		}
	case ModeExempt:
		o.Models = []string{}
	default:
		return errors.New("mode: must be follow, custom or exempt")
	}
	if o.Verifier != "" && !known(o.Verifier) {
		return fmt.Errorf("verifier: unknown verifier %q", o.Verifier)
	}
	return nil
}

// EveryDuration parses Every; it must be at least MinEvery, in whole seconds.
func (c *Config) EveryDuration() (time.Duration, error) {
	d, err := time.ParseDuration(c.Every)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q", c.Every)
	}
	if d < MinEvery {
		return 0, fmt.Errorf("must be at least %s", MinEvery)
	}
	if d%time.Second != 0 {
		return 0, errors.New("must be whole seconds")
	}
	return d, nil
}

// CheckCron checks a 5-field cron expression (UTC).
func CheckCron(expr string) error {
	if len(strings.Fields(expr)) != 5 {
		return errors.New("must have 5 fields (minute hour day-of-month month day-of-week)")
	}
	if _, err := cron.ParseStandard(expr); err != nil {
		return err
	}
	return nil
}

// CleanModels trims, drops empty names and repeats (compared
// case-insensitively), keeping the first spelling and the order.
func CleanModels(models []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, m := range models {
		m = strings.TrimSpace(m)
		k := verifier.NormalizeModel(m)
		if m == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, m)
	}
	return out
}

func cleanIDs(ids []int64) []int64 {
	out := []int64{}
	for _, id := range ids {
		if id > 0 && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
