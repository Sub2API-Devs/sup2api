package store

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

// FindAccountBySubject returns the only account of a Google subject_id, or 0 when there is none or more than one.
func (s *Store) FindAccountBySubject(ctx context.Context, subjectID string) (int64, error) {
	subjectID = strings.TrimSpace(subjectID)
	if subjectID == "" {
		return 0, nil
	}
	return onlyAccount(s.db.WithContext(ctx).Where("subject_id = ?", subjectID))
}

// FindAccountByEmail returns the only account of a Google address in any case, or 0 when there is none or more than one.
func (s *Store) FindAccountByEmail(ctx context.Context, email string) (int64, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return 0, nil
	}
	return onlyAccount(s.db.WithContext(ctx).Where("LOWER(email) = LOWER(?)", email))
}

func onlyAccount(matching *gorm.DB) (int64, error) {
	var ids []int64
	if err := matching.Model(&Account{}).Limit(2).Pluck("id", &ids).Error; err != nil {
		return 0, fmt.Errorf("store: find account by identity: %w", err)
	}
	if len(ids) != 1 {
		return 0, nil
	}
	return ids[0], nil
}
