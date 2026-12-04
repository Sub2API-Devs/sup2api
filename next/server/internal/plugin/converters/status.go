package converters

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/platforms"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// Who provides each side of each protocol, as the control plane shows it
// (design #25 §H.3): decided by convert.Select, as Bind decides it on a
// node, but from what the database says the plugins declare and from the
// choices as stored. So every node answers the same, and a plugin that is
// disabled or not loaded here is still listed. Who owns a protocol and
// whether a choice waits for its provider (convert.Choice.Standby) are
// read from the database on a node as well (Refresh), never from what the
// node runs.

// pluginRow is a plugin with what its version in use declares: its
// converters and its platforms.
type pluginRow struct {
	Key        string          `gorm:"column:key"`
	Status     string          `gorm:"column:status"`
	Version    string          `gorm:"column:version"`
	Converters json.RawMessage `gorm:"column:converters"`
	Platforms  json.RawMessage `gorm:"column:platforms"`
	// platforms are the ids of the platforms the plugin declares, set on
	// a plugin about to be installed only (Offers).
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

// owned are the ids of the platforms the version declares: the plugin
// owns their protocols.
func (p pluginRow) owned() []string {
	var declared []struct {
		ID string `json:"id"`
	}
	if len(p.Platforms) > 0 {
		_ = json.Unmarshal(p.Platforms, &declared)
	}
	out := p.platforms
	for _, pl := range declared {
		out = append(out, pl.ID)
	}
	return out
}

// pluginRows reads every installed plugin with what its version in use
// declares (the active one, else the one being rolled out), by key.
func pluginRows(db *gorm.DB) *gorm.DB {
	return db.Table("plugins AS p").
		Select("p.key, p.status, v.version, v.manifest -> 'converters' AS converters, v.manifest -> 'platforms' AS platforms").
		Joins("JOIN plugin_versions v ON v.plugin_key = p.key AND v.version = COALESCE(p.active_version, p.desired_version)").
		Order("p.key")
}

// cluster is what the database says of the plugins: the one thing every
// node decides from, whatever it runs itself.
type cluster []pluginRow

// readCluster reads the cluster through db.
func readCluster(db *gorm.DB) (cluster, error) {
	var rows cluster
	return rows, pluginRows(db).Find(&rows).Error
}

// builtinPlatforms are the ids of the core's platforms.
var builtinPlatforms = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{}
	for _, p := range platforms.Builtin() {
		out[p.ID] = true
	}
	return out
})

// owners maps the id of every platform a plugin declares to that plugin.
// A protocol is its platform's ("<platform>.<name>"), so whoever declares
// the platform owns it (design #25 §D.3). An installed plugin owns its
// platforms whatever its status: one that is disabled gives no converter,
// and still nobody takes its place unasked (rule 7). The first by key wins
// a platform two declare, which installing refuses.
func (c cluster) owners() map[string]string {
	out := map[string]string{}
	for _, p := range c {
		for _, id := range p.owned() {
			if _, taken := out[id]; !taken {
				out[id] = p.Key
			}
		}
	}
	return out
}

// standby reports whether a choice of plugin key waits: the choice is in
// effect only while the plugin is enabled (design #25 §D.3, T10b).
func (c cluster) standby(key string) bool {
	i := slices.IndexFunc(c, func(p pluginRow) bool { return p.Key == key })
	return i < 0 || c[i].Status != statusEnabled
}

// ownerOf returns who owns a protocol: the core for a protocol of its
// platforms, else the plugin owners gives its platform to.
func ownerOf(owners map[string]string) func(protocol string) (string, bool) {
	return func(protocol string) (string, bool) {
		id := canon.PlatformOf(protocol)
		if builtinPlatforms()[id] {
			return convert.ProviderCore, true
		}
		o, ok := owners[id]
		return o, ok
	}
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
// those the running plugins declare, the stored choices and the owners the
// database tells. off are the sides of the plugins that do not run. extra,
// a plugin about to be installed, owns the protocols of its platforms.
func (s *Service) selection(ctx context.Context, extra *pluginRow) (sel convert.Selection, off []convert.Candidate, err error) {
	db := store.G(ctx, s.d.DB.Gorm)
	rows, err := readCluster(db)
	if err != nil {
		return sel, nil, err
	}
	choices, err := s.List(ctx)
	if err != nil {
		return sel, nil, err
	}
	all := rows
	if extra != nil {
		all = append(slices.Clone(rows), *extra)
	}
	sel = convert.Selection{Units: convert.Builtin(), Owner: ownerOf(all.owners()), Choices: rows.choices(choices), Rejected: s.live.Load().refused}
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

// choices are the stored choices as convert.Select takes them: one whose
// provider is not enabled waits.
func (c cluster) choices(stored []Choice) []convert.Choice {
	out := make([]convert.Choice, len(stored))
	for i, r := range stored {
		out[i] = r.Choice
		out[i].Standby = c.standby(r.Provider)
	}
	return out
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
