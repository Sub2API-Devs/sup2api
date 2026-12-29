// Package authz authenticates console sessions, admin keys and account keys, and checks their RBAC permissions.
package authz

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/casbin/casbin/v3"
	"github.com/casbin/casbin/v3/model"

	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

const (
	SubjectRoleAdmin  = "role:admin"
	SubjectRoleViewer = "role:viewer"
	SubjectAdminKey   = "key_type:admin"
	SubjectAccountKey = "key_type:account"

	ResourceOverview    = "overview"
	ResourceOAuth       = "oauth"
	ResourceAccounts    = "accounts"
	ResourceAPIKeys     = "api_keys"
	ResourceSettings    = "settings"
	ResourceAdmin       = "admin"
	ResourceDataplane   = "dataplane"
	ResourceAccountSelf = "account"

	ActionRead   = "read"
	ActionWrite  = "write"
	ActionInvoke = "invoke"
)

const rbacModelConf = `
[request_definition]
r = sub, obj, act

[policy_definition]
p = sub, obj, act

[role_definition]
g = _, _

[policy_effect]
e = some(where (p.eft == allow))

[matchers]
m = (g(r.sub, p.sub) || r.sub == p.sub) && (p.obj == "*" || r.obj == p.obj) && (p.act == "*" || r.act == p.act)
`

// PolicyStore supplies persistent Casbin rules from PostgreSQL.
type PolicyStore interface {
	EnsureDefaultCasbinPolicies(ctx context.Context) error
	ListCasbinRules(ctx context.Context) ([]store.CasbinRule, error)
}

// DecisionEnforcer evaluates (subject, resource, action) authorization checks.
type DecisionEnforcer interface {
	Enforce(sub, resource, action string) (bool, error)
}

// Enforcer wraps an atomic Casbin SyncedCachedEnforcer loaded from store.CasbinRule rows.
type Enforcer struct {
	store PolicyStore
	extra []string
	curr  atomic.Pointer[casbin.SyncedCachedEnforcer]
}

// NewEnforcer bootstraps default policies (when ps != nil) and builds a SyncedCachedEnforcer.
// Without a store it uses the default rules for extraResources; a store seeds its own configured ones.
func NewEnforcer(ctx context.Context, ps PolicyStore, extraResources ...string) (*Enforcer, error) {
	if ps != nil {
		if err := ps.EnsureDefaultCasbinPolicies(ctx); err != nil {
			return nil, fmt.Errorf("authz: ensure default policies: %w", err)
		}
	}
	e := &Enforcer{store: ps, extra: extraResources}
	if err := e.Reload(ctx); err != nil {
		return nil, err
	}
	return e, nil
}

// Reload atomically rebuilds and swaps the in-memory SyncedCachedEnforcer from PolicyStore.
func (e *Enforcer) Reload(ctx context.Context) error {
	var rules []store.CasbinRule
	if e.store != nil {
		var err error
		rules, err = e.store.ListCasbinRules(ctx)
		if err != nil {
			return fmt.Errorf("authz: load casbin rules: %w", err)
		}
	} else {
		rules = store.DefaultCasbinRules(e.extra...)
	}

	ce, err := buildCasbinEnforcer(rules)
	if err != nil {
		return err
	}
	e.curr.Store(ce)
	return nil
}

// Enforce evaluates whether sub is permitted to perform action on resource.
func (e *Enforcer) Enforce(sub, resource, action string) (bool, error) {
	if e == nil {
		return false, errors.New("authz: nil enforcer")
	}
	ce := e.curr.Load()
	if ce == nil {
		return false, errors.New("authz: enforcer not loaded")
	}
	if sub == "" || resource == "" || action == "" {
		return false, nil
	}
	return ce.Enforce(sub, resource, action)
}

func buildCasbinEnforcer(rules []store.CasbinRule) (*casbin.SyncedCachedEnforcer, error) {
	md, err := model.NewModelFromString(rbacModelConf)
	if err != nil {
		return nil, fmt.Errorf("authz: parse casbin model: %w", err)
	}
	ce, err := casbin.NewSyncedCachedEnforcer(md)
	if err != nil {
		return nil, fmt.Errorf("authz: init casbin enforcer: %w", err)
	}
	ce.EnableAutoSave(false)

	for _, r := range rules {
		if err := addCasbinRule(ce, r); err != nil {
			return nil, err
		}
	}
	return ce, nil
}

func addCasbinRule(ce *casbin.SyncedCachedEnforcer, r store.CasbinRule) error {
	switch r.Ptype {
	case "p":
		if r.V0 == "" || r.V1 == "" || r.V2 == "" {
			return nil
		}
		_, err := ce.AddPolicy(r.V0, r.V1, r.V2)
		return err
	case "g":
		if r.V0 == "" || r.V1 == "" {
			return nil
		}
		_, err := ce.AddGroupingPolicy(r.V0, r.V1)
		return err
	default:
		return nil
	}
}
