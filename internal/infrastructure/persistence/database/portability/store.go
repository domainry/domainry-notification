package portabilitystore

import (
	"context"
	"github.com/domainry/domainry-notification-sdk/modulehost"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/base"
)

type TenantScope interface {
	Context(context.Context, notification.TenantID) context.Context
}
type Config struct {
	SQLStore    *base.SQLStore
	TenantScope TenantScope
	Controls    modulehost.OperationControlStore
}
type Store struct {
	*base.SQLStore
	tenantScope TenantScope
	controls    modulehost.OperationControlStore
}

func New(config Config) *Store {
	return &Store{SQLStore: config.SQLStore, tenantScope: config.TenantScope, controls: config.Controls}
}
func (s *Store) columns(columns []string) string { return s.Columns(columns) }
