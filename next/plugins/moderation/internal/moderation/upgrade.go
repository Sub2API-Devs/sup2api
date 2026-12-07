package moderation

import (
	"context"
	"encoding/json"
	"math"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"
)

// The one-time conversions of 0.16.0 (CONTRACTS §72.18). They need the
// plugin's settings, which a migration cannot read, so the first 0.16.0 node
// that has its settings runs them (refreshLoop) and marks them done in
// config_state (migration 0014), in one transaction under the row's lock:
//
//   - binding_mode_converted: the old global mode becomes the mode of every
//     binding (enforce -> pre, observe and off -> post; off itself turns the
//     master switch off, settings retiredKeys), and the sample_rate of each
//     flow's published spec the sample_rate of its bindings;
//   - jev_defaults_copied: the Jev default question set of the settings
//     (jev_default_set) becomes the questions of the Jev and llm_questions
//     auditors that asked the default set.
//
// Transitional: remove with the retired keys mode and jev_default_set
// (0.17.0), when every deployment ran 0.16.0.

// upgradeOnce runs the conversions not done yet; nil when there is nothing
// (left) to do. It waits for the settings (Configure), so that it reads the
// stored ones and not the defaults.
func (p *Plugin) upgradeOnce(ctx context.Context) error {
	if p.upgraded.Load() || !p.configured.Load() {
		return nil
	}
	db, err := p.db(ctx)
	if err != nil {
		return err
	}
	c := p.cfg.Load()
	changed := false
	err = db.Transaction(func(tx *gorm.DB) error {
		var st model.ConfigState
		if err := configState(tx).Clauses(forUpdate()).Select("binding_mode_converted, jev_defaults_copied").Take(&st).Error; err != nil {
			return err
		}
		set := map[string]any{}
		if !st.BindingModeConverted {
			if err := convertBindings(tx, c.legacyMode); err != nil {
				return err
			}
			set["binding_mode_converted"] = true
		}
		if !st.JevDefaultsCopied {
			if err := copyJevDefaults(tx, c.legacyJevSet); err != nil {
				return err
			}
			set["jev_defaults_copied"] = true
		}
		if len(set) == 0 {
			return nil
		}
		changed = true
		set["config_version"] = gorm.Expr("config_version + 1")
		return configState(tx).Updates(set).Error
	})
	if err != nil {
		return err
	}
	p.upgraded.Store(true)
	if changed {
		p.log.Info("moderation: converted the 0.15 configuration", "mode", c.legacyMode, "jev_default_set", c.legacyJevSet != nil)
		p.configChanged(ctx)
	}
	return nil
}

// bindingTables are the models of the two binding tables.
var bindingTables = []any{&model.FlowGroup{}, &model.FlowAccount{}}

// convertBindings gives every binding the mode of the legacy global mode and
// the sample rate of its flow's published spec.
func convertBindings(tx *gorm.DB, legacyMode string) error {
	if legacyMode == ModeEnforce {
		for _, t := range bindingTables {
			if err := tx.Model(t).Where("mode <> ?", BindingPre).Update("mode", BindingPre).Error; err != nil {
				return err
			}
		}
	}
	var flows []model.Flow
	if err := tx.Select("id, published").Where("published IS NOT NULL").Find(&flows).Error; err != nil {
		return err
	}
	for _, f := range flows {
		spec, err := ParseSpec(f.Published)
		if err != nil {
			continue // runs nowhere (FallbackInvalid): its bindings keep 100
		}
		rate := clampInt(int(math.Round(spec.SampleRate)), 0, 100)
		if rate == 100 {
			continue
		}
		for _, t := range bindingTables {
			if err := tx.Model(t).Where("flow_id = ?", f.ID).Update("sample_rate", rate).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// copyJevDefaults writes set, when the settings have one, into the config of
// the auditors that ask the default question set (questions absent or
// null), keeping the rest of each config as it is. Without a set they go on
// asking the built-in one.
func copyJevDefaults(tx *gorm.DB, set *JevQuestions) error {
	if set == nil {
		return nil
	}
	questions, err := json.Marshal(set)
	if err != nil {
		return err
	}
	var rows []model.Auditor
	err = tx.Select("id, config").Where("type = ANY(?)", pgdb.Array[string]{AuditorTypeSafe, AuditorLLMQuestions}).Find(&rows).Error
	if err != nil {
		return err
	}
	for _, r := range rows {
		cfg := map[string]json.RawMessage{}
		if json.Unmarshal(r.Config, &cfg) != nil {
			continue // invalid: it runs nowhere (loadSnapshot)
		}
		if q, ok := cfg["questions"]; ok && string(q) != "null" {
			continue
		}
		cfg["questions"] = questions
		raw, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.Auditor{}).Where("id = ?", r.ID).Update("config", json.RawMessage(raw)).Error; err != nil {
			return err
		}
	}
	return nil
}
