package account

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Account type defaults of a new account (CONTRACTS §158): a create, through
// the console or the API, that leaves a field out (its key is not in the
// body) gets the account type's default of it; a field sent, [] and null
// included, is the caller's. An update never applies them, and existing
// accounts are never changed.

// UnmarshalJSON decodes the request and records the keys it carries, so a
// create tells a field left out from one sent as null.
func (in *input) UnmarshalJSON(b []byte) error {
	type plain input
	if err := json.Unmarshal(b, (*plain)(in)); err != nil {
		return err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return err
	}
	in.sent = make(map[string]bool, len(keys))
	for k := range keys {
		in.sent[k] = true
	}
	return nil
}

// omits reports a field the request leaves out.
func (in *input) omits(key string) bool { return !in.sent[key] }

// typeDefaultLimit binds a defaultLimits entry to its request field.
type typeDefaultLimit struct {
	key string // the request field, which is also its common control name
	set func(in *input, d *manifest.AccountDefaultLimits)
}

// typeDefaultLimits are the defaultLimits entries a new account takes.
var typeDefaultLimits = []typeDefaultLimit{
	{"priority", func(in *input, d *manifest.AccountDefaultLimits) { in.Priority = clonePtr(d.Priority) }},
	{"weight", func(in *input, d *manifest.AccountDefaultLimits) { in.Weight = clonePtr(d.Weight) }},
	{"max_concurrency", func(in *input, d *manifest.AccountDefaultLimits) { in.MaxConcurrency = clonePtr(d.MaxConcurrency) }},
	{"rpm_limit", func(in *input, d *manifest.AccountDefaultLimits) { in.RPMLimit = clonePtr(d.RPMLimit) }},
	{"tpm_limit", func(in *input, d *manifest.AccountDefaultLimits) { in.TPMLimit = clonePtr(d.TPMLimit) }},
	{"spm_limit", func(in *input, d *manifest.AccountDefaultLimits) { in.SPMLimit = clonePtr(d.SPMLimit) }},
	{"model_limits", func(in *input, d *manifest.AccountDefaultLimits) {
		if len(d.ModelLimits) == 0 {
			return
		}
		limits := make([]core.ModelLimit, len(d.ModelLimits))
		for i, l := range d.ModelLimits {
			limits[i] = core.ModelLimit{Models: slices.Clone(l.Models), MaxConcurrency: l.MaxConcurrency,
				RPMLimit: l.RPMLimit, TPMLimit: l.TPMLimit, SPMLimit: l.SPMLimit}
		}
		in.ModelLimits = &limits
	}},
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// applyTypeDefaults gives the fields a new account's request leaves out the
// defaults of its account type at: extra_protocols the suggested protocols
// a conversion serves now (others are dropped silently), model_protocols the
// suggested rules less the protocols the type cannot serve now (a rule left
// without one is dropped), models / model_mapping and the defaultLimits
// entries. A field whose common control declares a default or is fixed is
// left to the control (controlPlan.fillDefaults, whose default wins). It runs
// before the validation, which then treats the defaults like sent values;
// the own-level clamp (clampOwnDefaults) still applies to them.
func (in *input) applyTypeDefaults(at manifest.AccountType, controls controlPlan, ts typeServing) {
	if in.omits("extra_protocols") {
		var extra []string
		for _, p := range at.SuggestedProtocols {
			if tp := findProtocol(ts.protocols, p); tp != nil && tp.selectable() && !ts.nativeOnly[p] {
				extra = append(extra, p)
			}
		}
		if len(extra) > 0 {
			in.ExtraProtocols = &extra
		}
	}
	if in.omits("model_protocols") {
		var rules []core.ModelProtocolRule
		for _, r := range at.SuggestedModelProtocols {
			protocols := slices.DeleteFunc(slices.Clone(r.Protocols), func(p string) bool {
				return core.CountTokensFamily(p) != "" || findProtocol(ts.protocols, p) == nil
			})
			if len(protocols) > 0 && len(r.Models) > 0 {
				rules = append(rules, core.ModelProtocolRule{Models: slices.Clone(r.Models), Protocols: protocols})
			}
		}
		if len(rules) > 0 {
			in.ModelProtocols = &rules
		}
	}
	if in.omits("models") && len(at.DefaultModels) > 0 {
		models := slices.Clone(at.DefaultModels)
		in.Models = &models
	}
	own := func(key string) bool {
		c := controls.declared(key)
		return in.omits(key) && c.def == nil && !c.decl.Fixed()
	}
	if own("model_mapping") && len(at.DefaultModelMapping) > 0 {
		mapping := maps.Clone(at.DefaultModelMapping)
		in.ModelMapping = &mapping
	}
	if at.DefaultLimits == nil {
		return
	}
	for _, l := range typeDefaultLimits {
		if own(l.key) {
			l.set(in, at.DefaultLimits)
		}
	}
}
