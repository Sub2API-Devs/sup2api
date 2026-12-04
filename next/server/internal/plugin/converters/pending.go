package converters

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// The answers of an administrator for the converters of a version wait on
// the version (plugin_versions.converter_choices, migration 0131) until it
// is the active version of the enabled plugin: only then they become rows
// of protocol_converter_choices (ApplyPending). A version that is never
// enabled, or whose rollout fails, replaces nothing.

// StoreChoices keeps the answers c of actor on version of plugin, over
// those kept before; q is the transaction of what approved them, or the
// database. A version declaring converters is given its answers (empty
// ones too) with every consent, so that ApplyPending looks at it once it
// runs.
func (s *Service) StoreChoices(ctx context.Context, q *gorm.DB, plugin, version string, c Choices, actor int64) error {
	return store.G(ctx, q).Model(&model.PluginVersion{}).
		Where("plugin_key = ? AND version = ?", plugin, version).
		Updates(map[string]any{"converter_choices": c.stored(), "confirm_builtin": c.ConfirmBuiltin, "converter_choices_by": actor}).Error
}

// StoredChoices reads the answers waiting on version of plugin; empty
// when none wait.
func (s *Service) StoredChoices(ctx context.Context, plugin, version string) (Choices, error) {
	var r pendingRow
	err := store.G(ctx, s.d.DB.Gorm).Model(&model.PluginVersion{}).
		Select("plugin_key, version, converter_choices, confirm_builtin, converter_choices_by").
		Where("plugin_key = ? AND version = ?", plugin, version).Take(&r).Error
	if err != nil && !store.IsNoRows(err) {
		return Choices{}, err
	}
	return r.answers(), nil
}

// pendingRow is a version with the answers waiting on it.
type pendingRow struct {
	PluginKey      string          `gorm:"column:plugin_key"`
	Version        string          `gorm:"column:version"`
	Choices        json.RawMessage `gorm:"column:converter_choices"`
	ConfirmBuiltin bool            `gorm:"column:confirm_builtin"`
	By             int64           `gorm:"column:converter_choices_by"`
}

// answers decodes the row's Choices.
func (r pendingRow) answers() Choices {
	c := Choices{ConfirmBuiltin: r.ConfirmBuiltin}
	if len(r.Choices) > 0 {
		_ = json.Unmarshal(r.Choices, &c.ConverterChoices)
	}
	return c
}

// pendingVersions reads the active versions of enabled plugins whose
// answers wait, locking them.
func pendingVersions(db *gorm.DB) *gorm.DB {
	return db.Table("plugin_versions AS v").
		Select("v.plugin_key, v.version, v.converter_choices, v.confirm_builtin, v.converter_choices_by").
		Joins("JOIN plugins p ON p.key = v.plugin_key AND p.active_version = v.version AND p.status = ?", statusEnabled).
		Where("v.converter_choices IS NOT NULL").
		Order("v.plugin_key").Clauses(store.ForUpdate().Of("v"))
}

// ApplyPending writes the answers waiting on the versions that run now
// (StoreChoices): every ChoiceReplace becomes the choice of the plugin, as
// Choose makes it for an install; one Choose refuses (a converter of the
// core's without ConfirmBuiltin, a side the version does not declare) is
// left as it is. The plugin administrators are then told of the
// converters of those plugins that are not in effect. It reads the
// database only: any node may run it at any time, and a version's answers
// are applied once.
func (s *Service) ApplyPending(ctx context.Context) ([]Change, error) {
	var (
		out     []Change
		plugins []string
	)
	err := s.d.DB.Tx(ctx, func(tx *gorm.DB) error {
		out, plugins = out[:0], plugins[:0]
		if err := store.XactLock(ctx, tx, lockKey); err != nil {
			return err
		}
		db := store.G(ctx, tx)
		var rows []pendingRow
		if err := pendingVersions(db).Find(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			changes, err := s.applyAnswers(ctx, tx, r)
			if err != nil {
				return err
			}
			out, plugins = append(out, changes...), append(plugins, r.PluginKey)
			if err := db.Model(&model.PluginVersion{}).Where("plugin_key = ? AND version = ?", r.PluginKey, r.Version).
				Update("converter_choices", nil).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) > 0 {
		s.changed(ctx)
	}
	s.noteInstalled(ctx, plugins)
	return out, nil
}

// applyAnswers makes the choices the answers of r ask for, in the order
// of the protocols.
func (s *Service) applyAnswers(ctx context.Context, tx *gorm.DB, r pendingRow) ([]Change, error) {
	var out []Change
	c := r.answers()
	for _, key := range sortedKeys(c.ConverterChoices) {
		protocol, replace := inboundChoice(key, c.ConverterChoices[key])
		if !replace {
			continue
		}
		ch, err := s.choose(ctx, tx, ChooseInput{Protocol: protocol, Provider: r.PluginKey, Version: r.Version,
			ConfirmBuiltin: c.ConfirmBuiltin, Installing: true, Actor: r.By})
		var refused *core.Error
		switch {
		case errors.As(err, &refused):
			slog.InfoContext(ctx, "converters: a choice of an install is not taken", "plugin", r.PluginKey, "protocol", protocol, "err", err)
		case err != nil:
			return nil, err
		case ch != nil:
			out = append(out, *ch)
		}
	}
	return out, nil
}

// inboundChoice reads one answer: the protocol of a
// "<protocol>/inbound" key, and whether the answer replaces.
func inboundChoice(key, answer string) (protocol string, replace bool) {
	protocol, ok := strings.CutSuffix(key, "/"+string(convert.SideInbound))
	return protocol, ok && protocol != "" && answer == ChoiceReplace
}

// noteInstalled tells the administrators of the converters of plugins
// that are not in effect (NoteInactive), a notification for each plugin.
func (s *Service) noteInstalled(ctx context.Context, plugins []string) {
	if len(plugins) == 0 {
		return
	}
	sides, err := s.Status(ctx)
	if err != nil {
		slog.WarnContext(ctx, "converters: read the converters of installed plugins", "err", err)
		return
	}
	for _, key := range plugins {
		s.NoteInactive(ctx, key, Inactive(sides, key))
	}
}

// Inactive lists the converters of plugin in sides that are not in
// effect.
func Inactive(sides []convert.SideStatus, plugin string) []convert.Candidate {
	var out []convert.Candidate
	for _, st := range sides {
		for _, c := range st.Candidates {
			if c.Plugin == plugin && c.State == convert.StateInactive {
				out = append(out, c)
			}
		}
	}
	return out
}
