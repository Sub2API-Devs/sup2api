package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm/clause"
)

// TaintedEgress is an exit IP or static proxy a banned account has used. It outlives the account.
type TaintedEgress struct {
	ID              int64     `gorm:"column:id;primaryKey"`
	IP              string    `gorm:"column:ip"`
	ProxyFP         string    `gorm:"column:proxy_fp"` // host:port#hash, never the credentials
	SourceAccountID int64     `gorm:"column:source_account_id"`
	BanCode         string    `gorm:"column:ban_code"`
	CreatedAt       time.Time `gorm:"column:created_at"`
}

func (TaintedEgress) TableName() string { return "tainted_egress" }

// RecordTaintedEgress remembers the exit of a banned account; one without an IP and a static proxy is not recorded.
func (s *Store) RecordTaintedEgress(ctx context.Context, t TaintedEgress) error {
	t.IP, t.ProxyFP = strings.TrimSpace(t.IP), strings.TrimSpace(t.ProxyFP)
	if t.IP == "" && t.ProxyFP == "" {
		return nil
	}
	t.CreatedAt = time.Now().UTC()
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&t).Error
	if err != nil {
		return fmt.Errorf("store: record tainted egress of account %d: %w", t.SourceAccountID, err)
	}
	return nil
}

// ListTaintedEgress returns every remembered exit, oldest first.
func (s *Store) ListTaintedEgress(ctx context.Context) ([]TaintedEgress, error) {
	var rows []TaintedEgress
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("store: list tainted egress: %w", err)
	}
	return rows, nil
}
