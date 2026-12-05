package model

import (
	"errors"
	"strings"
)

var (
	ErrTenantIDRequired = errors.New("notification: tenant id is required")
	ErrUserIDRequired   = errors.New("notification: user id is required")
)

// TenantID is the tenant boundary carried by every tenant-owned value.
// It is deliberately independent of a host identity aggregate.
type TenantID string

func NewTenantID(value string) (TenantID, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", ErrTenantIDRequired
	}
	return TenantID(value), nil
}

func (id TenantID) String() string { return string(id) }

// UserID identifies a recipient or actor without importing a host user model.
type UserID string

func NewUserID(value string) (UserID, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", ErrUserIDRequired
	}
	return UserID(value), nil
}

func (id UserID) String() string { return string(id) }
