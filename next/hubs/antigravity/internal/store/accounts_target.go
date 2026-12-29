package store

import (
	"context"
	"fmt"
	"strings"
)

// FindAccountBySubject returns the only account of a Google subject_id, or 0 when there is none or more than one.
func (s *Store) FindAccountBySubject(ctx context.Context, subjectID string) (int64, error) {
	subjectID = strings.TrimSpace(subjectID)
	if subjectID == "" {
		return 0, nil
	}
	var ids []int64
	err := s.db.WithContext(ctx).Model(&Account{}).Where("subject_id = ?", subjectID).Limit(2).Pluck("id", &ids).Error
	if err != nil {
		return 0, fmt.Errorf("store: find account by subject: %w", err)
	}
	if len(ids) != 1 {
		return 0, nil
	}
	return ids[0], nil
}
