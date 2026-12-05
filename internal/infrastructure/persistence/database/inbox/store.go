package inboxstore

import (
	"context"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/base"
)

// TenantScope attaches the tenant boundary required by the host database.
type TenantScope interface {
	Context(context.Context, notification.TenantID) context.Context
}

type Config struct {
	SQLStore    *base.SQLStore
	TenantScope TenantScope
	Clock       notification.Clock
	TenantID    notification.TenantID
}

type Store struct {
	*base.SQLStore
	tenantScope TenantScope
	clock       notification.Clock
	tenantID    notification.TenantID
}

func New(config Config) *Store {
	return &Store{
		SQLStore:    config.SQLStore,
		tenantScope: config.TenantScope,
		clock:       config.Clock,
		tenantID:    config.TenantID,
	}
}

func (s *Store) requireTenant(tenantID notification.TenantID) error {
	if tenantID == "" || tenantID != s.tenantID {
		return base.ErrExactPermissionDenied
	}
	return nil
}

type scanner interface{ Scan(...any) error }

func (s *Store) columns(columns []string) string { return s.Columns(columns) }
