package eventstore

import (
	"context"

	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/base"
	"github.com/domainry/domainry-orm/sqlhost"
)

type TenantScope interface {
	Context(context.Context, notification.TenantID) context.Context
}
type QueueScopeIndex interface {
	Register(context.Context, sqlhost.Executor, notification.WorkKind, notification.TenantID, string) error
	Tenants(context.Context, sqlhost.Queryer, notification.WorkKind, int) ([]notification.TenantID, error)
}
type Config struct {
	SQLStore    *base.SQLStore
	TenantScope TenantScope
	QueueScopes QueueScopeIndex
}
type Store struct {
	*base.SQLStore
	tenantScope TenantScope
	queueScopes QueueScopeIndex
}

func New(config Config) *Store {
	return &Store{SQLStore: config.SQLStore, tenantScope: config.TenantScope, queueScopes: config.QueueScopes}
}
