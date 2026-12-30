package store

import (
	"context"
	"fmt"

	"gorm.io/gorm/clause"
)

// DefaultCasbinRules returns the default RBAC policy rows. Account keys may do anything with extraResources, the
// platform's own data-plane resources such as "responses".
func DefaultCasbinRules(extraResources ...string) []CasbinRule {
	rules := []CasbinRule{
		{Ptype: "p", V0: "role:admin", V1: "*", V2: "*"},
		{Ptype: "p", V0: "role:viewer", V1: "overview", V2: "read"},
		{Ptype: "p", V0: "role:viewer", V1: "accounts", V2: "read"},
		{Ptype: "p", V0: "role:viewer", V1: "api_keys", V2: "read"},
		{Ptype: "p", V0: "role:viewer", V1: "settings", V2: "read"},
		{Ptype: "p", V0: "role:viewer", V1: "admin", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "overview", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "oauth", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "oauth", V2: "write"},
		{Ptype: "p", V0: "key_type:admin", V1: "accounts", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "accounts", V2: "write"},
		{Ptype: "p", V0: "key_type:admin", V1: "api_keys", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "api_keys", V2: "write"},
		{Ptype: "p", V0: "key_type:admin", V1: "settings", V2: "read"},
		{Ptype: "p", V0: "key_type:admin", V1: "settings", V2: "write"},
		{Ptype: "p", V0: "key_type:account", V1: "dataplane", V2: "invoke"},
		{Ptype: "p", V0: "key_type:account", V1: "dataplane", V2: "read"},
		{Ptype: "p", V0: "key_type:account", V1: "dataplane", V2: "write"},
	}
	for _, res := range extraResources {
		rules = append(rules, CasbinRule{Ptype: "p", V0: "key_type:account", V1: res, V2: "*"})
	}
	return append(rules,
		CasbinRule{Ptype: "p", V0: "key_type:account", V1: "account", V2: "read"},
		CasbinRule{Ptype: "p", V0: "key_type:account", V1: "account", V2: "write"},
	)
}

// EnsureDefaultCasbinPolicies idempotently seeds default RBAC rules into casbin_rule.
func (s *BaseStore) EnsureDefaultCasbinPolicies(ctx context.Context) error {
	rules := DefaultCasbinRules(s.extraResources...)
	conflictCols := []clause.Column{
		{Name: "ptype"},
		{Name: "v0"},
		{Name: "v1"},
		{Name: "v2"},
		{Name: "v3"},
		{Name: "v4"},
		{Name: "v5"},
	}
	return s.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: conflictCols, DoNothing: true}).
		Create(&rules).Error
}

// ListCasbinRules reads all rows from casbin_rule ordered by id.
func (s *BaseStore) ListCasbinRules(ctx context.Context) ([]CasbinRule, error) {
	var rules []CasbinRule
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&rules).Error; err != nil {
		return nil, fmt.Errorf("store: list casbin rules: %w", err)
	}
	return rules, nil
}
