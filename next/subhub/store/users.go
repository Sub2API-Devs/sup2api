package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
)

var dummyBcryptHash []byte

func init() {
	h, err := bcrypt.GenerateFromPassword([]byte("hub-dummy-timing-guard-password"), bcrypt.DefaultCost)
	if err != nil {
		panic("store: generate dummy bcrypt hash: " + err.Error())
	}
	dummyBcryptHash = h
}

// EnsureBootstrapAdmin ensures an initial admin user exists. When users already
// exist and password is empty, it returns nil without modifying existing accounts.
func (s *BaseStore) EnsureBootstrapAdmin(ctx context.Context, username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		username = config.DefaultAdminUsername
	}

	var existing User
	err := s.db.WithContext(ctx).Where("username = ?", username).First(&existing).Error
	if err == nil {
		return nil
	}
	if !gormpg.IsNoRows(err) {
		return fmt.Errorf("store: check bootstrap admin: %w", err)
	}

	if password == "" {
		var count int64
		if err := s.db.WithContext(ctx).Model(&User{}).Count(&count).Error; err != nil {
			return fmt.Errorf("store: count users: %w", err)
		}
		if count > 0 {
			return nil
		}
		return errors.New("store: admin password is required to bootstrap an empty database")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("store: hash admin password: %w", err)
	}
	now := time.Now().UTC()
	user := User{
		Username:     username,
		PasswordHash: string(hash),
		Role:         RoleAdmin,
		Status:       StatusActive,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	return s.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "username"}}, DoNothing: true}).
		Create(&user).Error
}

// AuthenticateUser verifies username and password via constant-time bcrypt and returns
// a uniform ErrInvalidCredentials for missing, wrong-password, or disabled accounts.
func (s *BaseStore) AuthenticateUser(ctx context.Context, username, password string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
		return nil, ErrInvalidCredentials
	}
	var user User
	err := s.db.WithContext(ctx).Where("username = ?", username).First(&user).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("store: find user: %w", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	if !strings.EqualFold(strings.TrimSpace(user.Status), StatusActive) {
		return nil, ErrInvalidCredentials
	}
	return &user, nil
}

// GetUserByID fetches a console user by primary key.
func (s *BaseStore) GetUserByID(ctx context.Context, id int64) (*User, error) {
	var user User
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&user).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get user %d: %w", id, err)
	}
	return &user, nil
}
