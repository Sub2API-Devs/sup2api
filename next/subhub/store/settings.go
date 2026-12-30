package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

// GetHubSettings returns the singleton JSON settings document, or "{}" if unset.
func (s *BaseStore) GetHubSettings(ctx context.Context) ([]byte, error) {
	var row HubSettings
	err := s.db.WithContext(ctx).Where("id = ?", 1).First(&row).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return []byte("{}"), nil
		}
		return nil, fmt.Errorf("store: get hub settings: %w", err)
	}
	if strings.TrimSpace(row.SettingsJSON) == "" {
		return []byte("{}"), nil
	}
	return []byte(row.SettingsJSON), nil
}

// SaveHubSettings validates and upserts the singleton JSON settings document (id = 1).
func (s *BaseStore) SaveHubSettings(ctx context.Context, rawJSON []byte) error {
	trimmed := bytes.TrimSpace(rawJSON)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if !json.Valid(trimmed) || trimmed[0] != '{' {
		return fmt.Errorf("%w: settings_json must be a valid JSON object", ErrInvalidInput)
	}
	row := HubSettings{
		ID:           1,
		SettingsJSON: string(trimmed),
		UpdatedAt:    time.Now().UTC(),
	}
	return s.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"settings_json", "updated_at"}),
		}).
		Create(&row).Error
}
