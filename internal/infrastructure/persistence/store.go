package persistence

import (
	"context"
	"time"

	identitysdk "github.com/domainry/domainry-identity-sdk"
	metadatasdk "github.com/domainry/domainry-metadata-sdk"
	"github.com/domainry/domainry-notification-sdk/modulehost"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/base"
	deliverystore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/delivery"
	eventstore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/event"
	inboxstore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/inbox"
	lifecyclestore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/lifecycle"
	portabilitystore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/portability"
	templatestore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/template"
	"github.com/domainry/domainry-orm/sqlhost"
)

// TenantScope attaches the tenant scope required by a host database layer
// such as PostgreSQL RLS. A host without context-based scoping returns ctx.
type TenantScope interface {
	Context(context.Context, notification.TenantID) context.Context
}

// QueueScopeIndex remains host-owned because it is shared by every Runtime
// worker, not notification state. Register must use the supplied executor so it
// can participate in the same transaction as the durable task.
type QueueScopeIndex interface {
	Register(context.Context, sqlhost.Executor, notification.WorkKind, notification.TenantID, string) error
	Tenants(context.Context, sqlhost.Queryer, notification.WorkKind, int) ([]notification.TenantID, error)
}

type Config struct {
	Database        sqlhost.Database
	Dialect         modulehost.Dialect
	TenantScope     TenantScope
	QueueScopes     QueueScopeIndex
	Clock           notification.Clock
	TenantID        notification.TenantID
	DefinitionStore metadatasdk.DefinitionStore
	OperationStore  modulehost.ManagedOperationStore
	ControlStore    modulehost.OperationControlStore
	ArchiveStore    modulehost.RetentionArchiveStore
}

type Store struct {
	*inboxPersistence
	*deliveryPersistence
	*eventPersistence
	*templatePersistence
	*lifecyclePersistence
	*portabilityPersistence
}

func New(config Config) (*Store, error) {
	if config.Database == nil || config.Dialect == nil || config.TenantScope == nil || config.QueueScopes == nil || config.Clock == nil || config.TenantID == "" {
		return nil, ErrIncompleteConfig
	}
	sqlStore := base.NewSQLStore(config.Database, config.Dialect)
	return &Store{
		inboxPersistence: &inboxPersistence{inboxstore.New(inboxstore.Config{
			SQLStore: sqlStore, TenantScope: config.TenantScope, Clock: config.Clock, TenantID: config.TenantID,
		})},
		deliveryPersistence: &deliveryPersistence{deliverystore.New(deliverystore.Config{
			SQLStore: sqlStore, TenantScope: config.TenantScope, QueueScopes: config.QueueScopes, TenantID: config.TenantID, DefinitionStore: config.DefinitionStore,
		})},
		eventPersistence: &eventPersistence{eventstore.New(eventstore.Config{
			SQLStore: sqlStore, TenantScope: config.TenantScope, QueueScopes: config.QueueScopes,
		})},
		templatePersistence: &templatePersistence{templatestore.New(templatestore.Config{
			SQLStore: sqlStore, Clock: config.Clock, TenantID: config.TenantID, DefinitionStore: config.DefinitionStore, OperationStore: config.OperationStore,
		})},
		lifecyclePersistence:   &lifecyclePersistence{lifecyclestore.New(lifecyclestore.Config{SQLStore: sqlStore, Archives: config.ArchiveStore})},
		portabilityPersistence: &portabilityPersistence{portabilitystore.New(portabilitystore.Config{SQLStore: sqlStore, TenantScope: config.TenantScope, Controls: config.ControlStore})},
	}, nil
}

func ValidateExactPermission(principal identitysdk.Principal, permissionKey string, tenantID notification.TenantID, now time.Time) error {
	_, err := base.NewExactPermission(principal, permissionKey, tenantID.String(), now)
	return err
}

// deliveryPersistence gives the composed delivery store a distinct embedding
// name while still promoting its persistence methods through Store.
type deliveryPersistence struct{ *deliverystore.Store }
type inboxPersistence struct{ *inboxstore.Store }
type eventPersistence struct{ *eventstore.Store }
type templatePersistence struct{ *templatestore.Store }
type lifecyclePersistence struct{ *lifecyclestore.Store }
type portabilityPersistence struct{ *portabilitystore.Store }
