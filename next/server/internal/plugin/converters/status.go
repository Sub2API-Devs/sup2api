package converters

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// Who provides each side of each protocol, as the control plane shows it
// (design #25 §H.3): decided by convert.Select, as Bind decides it on a
// node, but from what the database says the plugins declare and from the
// choices as stored. So every node answers the same, and a plugin that is
// disabled or not loaded here is still listed.

// pluginRow is a plugin with the converters its version in use declares.
type pluginRow struct {
	Key        string          `gorm:"column:key"`
	Status     string          `gorm:"column:status"`
	Version    string          `gorm:"column:version"`
	Converters json.RawMessage `gorm:"column:converters"`
	// platforms are the platforms the plugin declares, set on a plugin
	// about to be installed only (statusWith).
	platforms []string `gorm:"-"`
}

// live reports a plugin whose converters take part: it runs, or is being
// upgraded while it runs.
func (p pluginRow) live() bool { return p.Status == statusEnabled || p.Status == statusUpgrading }

// declaredConverters decodes Converters; nil when the version declares
// none.
func (p pluginRow) declaredConverters() []declared {
	var list []declared
	if len(p.Converters) > 0 {
		_ = json.Unmarshal(p.Converters, &list)
	}
	return list
}

// providerPlugins reads every plugin declaring converters in its version
// in use (the active one, else the one being rolled out), by key.
func providerPlugins(db *gorm.DB) *gorm.DB {
	return db.Table("plugins AS p").
		Select("p.key, p.status, v.version, v.manifest -> 'converters' AS converters").
		Joins("JOIN plugin_versions v ON v.plugin_key = p.key AND v.version = COALESCE(p.active_version, p.desired_version)").
		Where("jsonb_typeof(v.manifest -> 'converters') = 'array'").
		Order("p.key")
}

// unit is the declared converter of plugin p as convert.Select takes it.
func (d declared) unit(p pluginRow) convert.Unit {
	grade := convert.GradeFair
	if d.Grade == manifest.ConverterGradeGood {
		grade = convert.GradeGood
	}
	return convert.Declared(d.Protocol, p.Key, p.Version, grade, d.Inbound, d.Outbound)
}

// Status lists who provides each side of each protocol that has a
// converter, sorted by protocol with the inbound side first. A side only a
// transition converter of the core serves (the image protocols) is listed
// as the core's; the converters of plugins that do not run are candidates
// with the reason ReasonDisabled, those this node cannot call with
// ReasonIRVersion.
func (s *Service) Status(ctx context.Context) ([]convert.SideStatus, error) {
	sel, off, err := s.selection(ctx, nil)
	if err != nil {
		return nil, err
	}
	_, sides := convert.Select(sel)
	for _, lp := range convert.LegacyPairs() {
		if st := sideOf(&sides, lp.From, convert.SideInbound, sel.Owner); len(st.Candidates) == 0 {
			st.Active = convert.ProviderCore
			st.Candidates = []convert.Candidate{{State: convert.StateOwner, Provider: convert.Provider{
				Protocol: lp.From, Side: convert.SideInbound, Owner: st.Owner, Plugin: convert.ProviderCore, Grade: lp.Grade}}}
		}
	}
	for _, c := range off {
		st := sideOf(&sides, c.Protocol, c.Side, sel.Owner)
		c.Owner = st.Owner
		st.Candidates = append(st.Candidates, c)
	}
	slices.SortFunc(sides, func(a, b convert.SideStatus) int {
		return cmp.Or(cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.Side, b.Side))
	})
	return sides, nil
}

// selection reads what convert.Select decides from: the core's units and
// those the running plugins declare, the stored choices and the owners of
// the current generation. off are the sides of the plugins that do not
// run. extra, a plugin about to be installed, owns the protocols of its
// platforms.
func (s *Service) selection(ctx context.Context, extra *pluginRow) (sel convert.Selection, off []convert.Candidate, err error) {
	var rows []pluginRow
	if err := providerPlugins(store.G(ctx, s.d.DB.Gorm)).Find(&rows).Error; err != nil {
		return sel, nil, err
	}
	choices, err := s.List(ctx)
	if err != nil {
		return sel, nil, err
	}
	sel = convert.Selection{Units: convert.Builtin(), Owner: s.owner(extra)}
	for _, c := range choices {
		sel.Choices = append(sel.Choices, c.Choice)
	}
	for _, p := range rows {
		for _, d := range p.declaredConverters() {
			reason := s.refused(p.Key)
			if p.live() && reason == "" {
				sel.Units = append(sel.Units, d.unit(p))
				continue
			}
			off = append(off, d.candidates(p, cmp.Or(reason, ReasonDisabled))...)
		}
	}
	return sel, off, nil
}

// candidates are the sides d declares for a plugin whose converters are
// not called: it does not run (ReasonDisabled), or this node cannot call
// them (ReasonIRVersion).
func (d declared) candidates(p pluginRow, reason string) []convert.Candidate {
	var out []convert.Candidate
	for side, given := range map[convert.Side]bool{convert.SideInbound: d.Inbound, convert.SideOutbound: d.Outbound} {
		if given {
			out = append(out, convert.Candidate{State: convert.StateInactive, Reason: reason,
				Provider: convert.Provider{Protocol: d.Protocol, Side: side, Plugin: p.Key, Version: p.Version}})
		}
	}
	slices.SortFunc(out, func(a, b convert.Candidate) int { return cmp.Compare(a.Side, b.Side) })
	return out
}

// sideOf returns the status of a side in sides, added when it has none.
func sideOf(sides *[]convert.SideStatus, protocol string, side convert.Side, owner func(string) (string, bool)) *convert.SideStatus {
	i := slices.IndexFunc(*sides, func(st convert.SideStatus) bool { return st.Protocol == protocol && st.Side == side })
	if i < 0 {
		o, _ := owner(protocol)
		*sides = append(*sides, convert.SideStatus{Protocol: protocol, Side: side, Owner: o})
		i = len(*sides) - 1
	}
	return &(*sides)[i]
}

// owner returns who owns a protocol in the current generation; with
// extra, a plugin about to be installed, the protocols of the platforms it
// declares are its own.
func (s *Service) owner(extra *pluginRow) func(protocol string) (string, bool) {
	var g core.Generation
	if s.d.Registry != nil {
		g = s.d.Registry.Current()
	}
	return func(protocol string) (string, bool) {
		if o, ok := ownerOf(g, protocol); ok {
			return o, true
		}
		if extra != nil && slices.ContainsFunc(extra.platforms, func(id string) bool { return strings.HasPrefix(protocol, id+".") }) {
			return extra.Key, true
		}
		return "", false
	}
}
