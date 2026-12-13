package rules

import (
	"slices"
	"strconv"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// Account is what the rules need of an account.
type Account struct {
	ID       int64
	GroupIDs []int64
	// Models is the account's model list; empty does not restrict it.
	Models               []string
	DefaultModels        []string
	NativeProtocols      []string
	NonInspectableModels []string
}

// Inspectable lists the models the account can be verified on: its models
// (the type's default models when it lists none) less the ones no native
// dialogue protocol serves; none without a native dialogue protocol.
func (a Account) Inspectable() []string {
	if len(a.NativeProtocols) == 0 {
		return []string{}
	}
	models := a.Models
	if len(models) == 0 {
		models = a.DefaultModels
	}
	out := []string{}
	for _, m := range CleanModels(models) {
		if !a.nonInspectable(m) {
			out = append(out, m)
		}
	}
	return out
}

// Supports reports whether model may be verified on the account: it has a
// native dialogue protocol, the model is not one of its non-inspectable
// models, and its model list (when it has one) contains it.
func (a Account) Supports(model string) bool {
	if len(a.NativeProtocols) == 0 || a.nonInspectable(model) {
		return false
	}
	return len(a.Models) == 0 || containsModel(a.Models, model)
}

func (a Account) nonInspectable(model string) bool {
	return containsModel(a.NonInspectableModels, model)
}

func containsModel(list []string, model string) bool {
	return slices.ContainsFunc(list, func(m string) bool { return verifier.SameModel(m, model) })
}

// ModelTarget is one model to verify and the verifier to verify it with.
type ModelTarget struct {
	Model    string
	Verifier string
}

// Target is what the rules verify on one account.
type Target struct {
	Models []ModelTarget
	// Source is SourceAccount or SourceGroup ("" with no model).
	Source string
	// SourceGroupIDs are the groups whose rules matched (SourceGroup).
	SourceGroupIDs []int64
}

// Has reports whether the target verifies model.
func (t Target) Has(model string) bool {
	_, ok := t.Find(model)
	return ok
}

// Find returns the target of model.
func (t Target) Find(model string) (ModelTarget, bool) {
	for _, m := range t.Models {
		if verifier.SameModel(m.Model, model) {
			return m, true
		}
	}
	return ModelTarget{}, false
}

// Target is what the configuration verifies on a: nothing while disabled
// or for an exempt account; an account's custom override; else the
// models of every group rule that reaches it, merged. Only models the
// account supports are kept.
func (c *Config) Target(a Account) Target {
	if !c.Enabled {
		return Target{}
	}
	if o, ok := c.Accounts[strconv.FormatInt(a.ID, 10)]; ok {
		switch o.Mode {
		case ModeExempt:
			return Target{}
		case ModeCustom:
			t := Target{Source: SourceAccount}
			t.add(a, o.Models, c.pick(o.Verifier))
			return t.done()
		}
	}
	t := Target{Source: SourceGroup}
	for _, g := range c.Groups {
		if !slices.Contains(a.GroupIDs, g.GroupID) {
			continue
		}
		if g.Scope != ScopeAll && !(g.Scope == ScopeAccounts && slices.Contains(g.AccountIDs, a.ID)) {
			continue
		}
		t.add(a, g.Models, c.pick(g.Verifier))
		if slices.ContainsFunc(g.Models, a.Supports) && !slices.Contains(t.SourceGroupIDs, g.GroupID) {
			t.SourceGroupIDs = append(t.SourceGroupIDs, g.GroupID)
		}
	}
	return t.done()
}

// pick is the verifier of a rule, the configuration's when it names none.
func (c *Config) pick(v string) string {
	if v != "" {
		return v
	}
	return c.Verifier
}

// add appends the supported models not yet listed.
func (t *Target) add(a Account, models []string, verifierID string) {
	for _, m := range models {
		if a.Supports(m) && !t.Has(m) {
			t.Models = append(t.Models, ModelTarget{Model: m, Verifier: verifierID})
		}
	}
}

func (t Target) done() Target {
	if len(t.Models) == 0 {
		return Target{}
	}
	slices.Sort(t.SourceGroupIDs)
	return t
}
