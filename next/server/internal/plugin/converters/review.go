package converters

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// What installing a plugin version does to the converters (design #25
// §H.4): the review lists every side the version declares with who
// provides it now (Offers), the administrator answers keep or replace for
// the inbound sides (Choices), and whatever is left out of effect comes
// back as warnings (Warnings).

// The answers of an administrator for a side.
const (
	ChoiceKeep    = "keep"    // whoever provides the side now stays
	ChoiceReplace = "replace" // the plugin's converter takes the side
)

// Codes of a Warning.
const (
	WarnDuplicate          = "converter_duplicate"
	WarnBuiltinUnconfirmed = "builtin_replace_unconfirmed"
)

// Offer is one side a plugin version declares, with what installing the
// version may change of it.
type Offer struct {
	Protocol string       `json:"protocol"`
	Side     convert.Side `json:"side"`
	// Owner is the protocol's owner, the plugin itself when it declares
	// the protocol's platform; "" when nobody does.
	Owner string `json:"owner"`
	// Builtin: the protocol is one of the core's.
	Builtin bool `json:"builtin"`
	// CurrentProvider is who provides the side now, "" for nobody.
	CurrentProvider string `json:"current_provider"`
	// Duplicate: another provider provides the side now.
	Duplicate bool `json:"duplicate"`
	// DefaultChoice is what saying nothing of the side means: the answer
	// kept on the version when it has one the side takes (an enable or an
	// upgrade naming no answers lets those stand), else ChoiceKeep.
	// Choices are the answers the side takes.
	DefaultChoice string   `json:"default_choice"`
	Choices       []string `json:"choices"`
	// Impact is what replacing the side's provider touches; nil for a
	// side that cannot be replaced.
	Impact *core.ConverterImpact `json:"impact,omitempty"`

	// own: the side is the plugin's without a choice.
	own bool
}

// Choices are an administrator's answers for the sides a version declares
// (the bodies of a consent, an install, an enable and an upgrade):
// "<protocol>/<side>" -> ChoiceKeep or ChoiceReplace, a side left out is
// kept. ConfirmBuiltin confirms replacing converters of the core's
// protocols.
type Choices struct {
	ConverterChoices map[string]string `json:"converter_choices,omitempty"`
	ConfirmBuiltin   bool              `json:"confirm_builtin,omitempty"`
}

// replaces reports the answer ChoiceReplace for a side.
func (c Choices) replaces(protocol string, side convert.Side) bool {
	return c.ConverterChoices[choiceKey(protocol, side)] == ChoiceReplace
}

func choiceKey(protocol string, side convert.Side) string { return protocol + "/" + string(side) }

// Warning is a converter of a plugin that is not in effect after an
// install, or an answer the install did not take.
type Warning struct {
	Code     string                 `json:"code"`
	Protocol string                 `json:"protocol"`
	Side     convert.Side           `json:"side"`
	Owner    string                 `json:"owner"`
	Provider string                 `json:"provider"`
	State    convert.CandidateState `json:"state"`
	Message  string                 `json:"message"`
}

// Offers lists the sides version of plugin declares in m, the inbound
// side of a converter first, as installing it would find them now.
func (s *Service) Offers(ctx context.Context, plugin, version string, m *manifest.Manifest) ([]Offer, error) {
	if len(m.Converters) == 0 {
		return []Offer{}, nil
	}
	now, err := s.Status(ctx)
	if err != nil {
		return nil, err
	}
	kept, err := s.StoredChoices(ctx, plugin, version)
	if err != nil {
		return nil, err
	}
	extra := &pluginRow{Key: plugin, Version: version}
	for _, p := range m.Platforms {
		extra.platforms = append(extra.platforms, p.ID)
	}
	sel, _, err := s.selection(ctx, extra)
	if err != nil {
		return nil, err
	}
	owner := sel.Owner
	out := []Offer{}
	for _, c := range m.Converters {
		for _, side := range declaredSides(c.Inbound, c.Outbound) {
			o := Offer{Protocol: c.Protocol, Side: side, DefaultChoice: ChoiceKeep, Choices: []string{ChoiceKeep}}
			o.Owner, _ = owner(c.Protocol)
			o.Builtin, o.own = o.Owner == convert.ProviderCore, o.Owner == plugin
			if i := slices.IndexFunc(now, func(st convert.SideStatus) bool { return st.Protocol == c.Protocol && st.Side == side }); i >= 0 {
				o.CurrentProvider = now[i].Active
			}
			o.Duplicate = o.CurrentProvider != "" && o.CurrentProvider != plugin
			if side.Replaceable() && !o.own && o.CurrentProvider != plugin {
				o.Choices = append(o.Choices, ChoiceReplace)
				impact, err := s.impact(ctx, c.Protocol)
				if err != nil {
					return nil, err
				}
				o.Impact = &impact
			}
			if kept.replaces(c.Protocol, side) && slices.Contains(o.Choices, ChoiceReplace) {
				o.DefaultChoice = ChoiceReplace
			}
			out = append(out, o)
		}
	}
	return out, nil
}

// declaredSides are the sides a converter declares, inbound first.
func declaredSides(inbound, outbound bool) []convert.Side {
	var out []convert.Side
	if inbound {
		out = append(out, convert.SideInbound)
	}
	if outbound {
		out = append(out, convert.SideOutbound)
	}
	return out
}

// impact is what changing the inbound converter of a protocol touches;
// empty without a ProtocolUsage.
func (s *Service) impact(ctx context.Context, protocol string) (core.ConverterImpact, error) {
	if s.d.Usage == nil {
		return core.ConverterImpact{Endpoints: []string{}, AccountTypes: []core.ConverterImpactType{}}, nil
	}
	return s.d.Usage.ConverterImpact(ctx, protocol)
}

// Impact is what switching the inbound converter of a protocol touches.
func (s *Service) Impact(ctx context.Context, protocol string) (core.ConverterImpact, error) {
	return s.impact(ctx, protocol)
}

// Warnings lists what the answers c leave out of effect of the sides
// offered to plugin: a side another provider keeps, and a converter of the
// core's that c replaces without ConfirmBuiltin (it is kept). Never nil.
func Warnings(ctx context.Context, plugin string, offers []Offer, c Choices) []Warning {
	out := []Warning{}
	for _, o := range offers {
		if o.own || o.CurrentProvider == plugin {
			continue
		}
		w := Warning{Code: WarnDuplicate, Protocol: o.Protocol, Side: o.Side, Owner: o.Owner, Provider: plugin, State: convert.StateInactive}
		holder := o.CurrentProvider
		switch {
		case !o.Side.Replaceable():
			w.Message = core.Text(ctx, "the outbound side of "+o.Protocol+" is its owner's only; this converter is not in effect",
				o.Protocol+" 的出站侧只由协议的所有者提供，这个转换器不会生效")
		case !c.replaces(o.Protocol, o.Side) && holder == "":
			w.Message = core.Text(ctx, "nobody converts "+o.Protocol+" now; this converter waits to be switched on on the protocols page",
				o.Protocol+" 现在没有生效的转换器；这个转换器要在“协议与转换”页启用后才生效")
		case !c.replaces(o.Protocol, o.Side):
			w.Message = core.Text(ctx, holder+" keeps converting "+o.Protocol+"; this converter is not in effect",
				o.Protocol+" 继续由 "+holder+" 转换，这个转换器不会生效")
		case o.Builtin && !c.ConfirmBuiltin:
			w.Code = WarnBuiltinUnconfirmed
			w.Message = core.Text(ctx, "replacing the built-in converter of "+o.Protocol+" was not confirmed (confirm_builtin); it is kept",
				"替换 "+o.Protocol+" 的内置转换器没有经过二次确认（confirm_builtin），仍保留内置的")
		default:
			continue
		}
		out = append(out, w)
	}
	return out
}

// CheckChoices returns the field errors of answers c for the sides
// offered: a key that is no "<protocol>/<side>" of an offer, and an answer
// the offer does not take.
func CheckChoices(offers []Offer, c Choices) []core.FieldError {
	var fe []core.FieldError
	for _, key := range sortedKeys(c.ConverterChoices) {
		field := "converter_choices." + key
		i := slices.IndexFunc(offers, func(o Offer) bool { return choiceKey(o.Protocol, o.Side) == key })
		switch {
		case i < 0:
			fe = append(fe, core.FieldError{Field: field, Code: "unknown", Message: "the version declares no such converter (keys are \"<protocol>/<side>\")"})
		case !slices.Contains(offers[i].Choices, c.ConverterChoices[key]):
			fe = append(fe, core.FieldError{Field: field, Code: "invalid", Message: "takes one of: " + strings.Join(offers[i].Choices, ", ")})
		}
	}
	return fe
}

// stored is Choices as plugin_versions.converter_choices keeps them.
func (c Choices) stored() json.RawMessage {
	m := c.ConverterChoices
	if m == nil {
		m = map[string]string{}
	}
	b, _ := json.Marshal(m)
	return b
}

// sortedKeys are the keys of m, sorted.
func sortedKeys(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }
