package modelcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
)

// store is the plugin's tables.
type store struct{ db *gorm.DB }

func (s store) with(ctx context.Context) *gorm.DB { return s.db.WithContext(ctx) }

var errVersionConflict = errors.New("the configuration was changed meanwhile")

// storedConfig is the configuration and its version (0: none stored, the
// default) and when it was saved (nil for none).
type storedConfig struct {
	Version   int64        `json:"version"`
	UpdatedAt *time.Time   `json:"updated_at"`
	Config    rules.Config `json:"config"`
}

func (s store) loadConfig(ctx context.Context) (storedConfig, error) {
	var row model.Config
	err := s.with(ctx).Take(&row, model.ConfigID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return storedConfig{Config: rules.Default()}, nil
	}
	if err != nil {
		return storedConfig{}, err
	}
	c := rules.Default()
	if err := json.Unmarshal(row.Config, &c); err != nil {
		return storedConfig{}, fmt.Errorf("stored configuration: %w", err)
	}
	if c.Groups == nil {
		c.Groups = []rules.GroupRule{}
	}
	if c.Accounts == nil {
		c.Accounts = map[string]rules.AccountOverride{}
	}
	at := row.UpdatedAt
	return storedConfig{Version: row.Version, UpdatedAt: &at, Config: c}, nil
}

// saveConfig stores a normalized configuration if version is still the
// stored one (0 = none stored yet).
func (s store) saveConfig(ctx context.Context, c rules.Config, version int64) (storedConfig, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return storedConfig{}, err
	}
	row := model.Config{ID: model.ConfigID, Config: raw, Version: 1, UpdatedAt: time.Now().UTC()}
	var res *gorm.DB
	if version == 0 {
		res = s.with(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	} else {
		res = s.with(ctx).Model(&row).Clauses(clause.Returning{}).Where("version = ?", version).Updates(map[string]any{
			"config": raw, "version": gorm.Expr("version + 1"), "updated_at": gorm.Expr("now()"),
		})
	}
	if res.Error != nil {
		return storedConfig{}, res.Error
	}
	if res.RowsAffected == 0 {
		return storedConfig{}, errVersionConflict
	}
	at := row.UpdatedAt
	return storedConfig{Version: row.Version, UpdatedAt: &at, Config: c}, nil
}

// pairKey identifies the result of an (account, model).
type pairKey struct {
	AccountID int64
	Model     string
}

func keyOf(r model.Result) pairKey { return pairKey{r.AccountID, r.Model} }

// results reads the results of the accounts (every account for nil).
func (s store) results(ctx context.Context, accountIDs []int64) (map[pairKey]model.Result, error) {
	q := s.with(ctx)
	if accountIDs != nil {
		if len(accountIDs) == 0 {
			return map[pairKey]model.Result{}, nil
		}
		q = q.Where("account_id IN ?", accountIDs)
	}
	var rows []model.Result
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[pairKey]model.Result, len(rows))
	for _, r := range rows {
		out[keyOf(r)] = r
	}
	return out, nil
}

// markRunning puts the pairs in the running state, keeping their last
// verdict until the new one replaces it.
func (s store) markRunning(ctx context.Context, pairs []pair) error {
	if len(pairs) == 0 {
		return nil
	}
	rows := make([]model.Result, len(pairs))
	for i, p := range pairs {
		rows[i] = model.Result{AccountID: p.AccountID, Model: p.Model, Verifier: p.Verifier, State: model.StateRunning,
			TopCandidates: json.RawMessage("[]"), UpdatedAt: time.Now().UTC()}
	}
	return pgdb.InsertAll(s.with(ctx), rows, clause.OnConflict{
		Columns: []clause.Column{{Name: "account_id"}, {Name: "model"}},
		DoUpdates: append(clause.AssignmentColumns([]string{"verifier", "state"}),
			clause.Assignments(map[string]any{"message": "", "updated_at": gorm.Expr("now()")})...),
	})
}

// saveResult writes a finished verification.
func (s store) saveResult(ctx context.Context, r model.Result) error {
	if r.TopCandidates == nil {
		r.TopCandidates = json.RawMessage("[]")
	}
	r.UpdatedAt = time.Now().UTC()
	return s.with(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "account_id"}, {Name: "model"}},
		DoUpdates: clause.AssignmentColumns([]string{"verifier", "protocol", "state", "top_model", "top_probability",
			"probability_status", "top_candidates", "rounds_completed", "valid_samples", "rounds_planned", "votes_matched",
			"votes_mismatched", "mismatch_model", "mismatch_probability", "reference_built_at", "message", "checked_at", "updated_at"}),
	}).Create(&r).Error
}

// runRetention is how many verifications of an (account, model) the
// history keeps.
const runRetention = 5

// saveRun adds a verification to the history of its pair and drops what is
// past runRetention. A failed trim leaves an extra run until the next one.
func (s store) saveRun(ctx context.Context, r model.Run) error {
	if err := s.with(ctx).Create(&r).Error; err != nil {
		return err
	}
	newest := s.with(ctx).Model(&model.Run{}).Select("id").Where("account_id = ? AND model = ?", r.AccountID, r.Model).
		Order("id DESC").Limit(runRetention)
	return s.with(ctx).Where("account_id = ? AND model = ? AND id NOT IN (?)", r.AccountID, r.Model, newest).
		Delete(&model.Run{}).Error
}

// runs reads the history of an account, of one model when model is not
// empty, newest first.
func (s store) runs(ctx context.Context, accountID int64, modelName string) ([]model.Run, error) {
	q := s.with(ctx).Where("account_id = ?", accountID)
	if modelName != "" {
		q = q.Where("model = ?", modelName)
	}
	var out []model.Run
	err := q.Order("model, id DESC").Find(&out).Error
	return out, err
}

// setError puts one pair in the error state with message, keeping its
// last verdict.
func (s store) setError(ctx context.Context, k pairKey, message string) error {
	return s.with(ctx).Model(&model.Result{}).Where("account_id = ? AND model = ?", k.AccountID, k.Model).
		Updates(map[string]any{"state": model.StateError, "message": message, "updated_at": gorm.Expr("now()")}).Error
}

// running lists the pairs in the running state: the queue a batch run
// works through, by account then model.
func (s store) running(ctx context.Context) ([]pairKey, error) {
	var out []pairKey
	err := s.with(ctx).Model(&model.Result{}).Select("account_id", "model").Where("state = ?", model.StateRunning).
		Order("account_id, model").Scan(&out).Error
	return out, err
}

// setErrors puts pairs in the error state with message, keeping their
// last verdicts.
func (s store) setErrors(ctx context.Context, pairs []pair, message string) error {
	keys := make([][]any, len(pairs))
	for i, pr := range pairs {
		keys[i] = []any{pr.AccountID, pr.Model}
	}
	return s.with(ctx).Model(&model.Result{}).Where("(account_id, model) IN ?", keys).
		Updates(map[string]any{"state": model.StateError, "message": message, "updated_at": gorm.Expr("now()")}).Error
}
