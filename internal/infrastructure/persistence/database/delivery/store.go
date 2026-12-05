package deliverystore

import (
	"context"

	metadatasdk "github.com/domainry/domainry-metadata-sdk"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/base"
	"github.com/domainry/domainry-orm/sqlhost"
	"regexp"
)

type TenantScope interface {
	Context(context.Context, notification.TenantID) context.Context
}

type QueueScopeIndex interface {
	Tenants(context.Context, sqlhost.Queryer, notification.WorkKind, int) ([]notification.TenantID, error)
}

type Config struct {
	SQLStore        *base.SQLStore
	TenantScope     TenantScope
	QueueScopes     QueueScopeIndex
	TenantID        notification.TenantID
	DefinitionStore metadatasdk.DefinitionStore
}

type Store struct {
	*base.SQLStore
	tenantScope TenantScope
	queueScopes QueueScopeIndex
	tenantID    notification.TenantID
	definitions metadatasdk.DefinitionStore
}

var (
	failureCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,159}$`)
)

const (
	notificationDeliveriesTable           = "_notification_deliveries"
	notificationDeliveryReservationsTable = "_notification_delivery_reservations"
)

var channelPlanColumns = []string{
	"id", "delivery_id", "tenant_id", "event_id", "channel", "status", "payload_json", "trace_context", "attempt_count", "next_attempt_at",
	"last_error_code", "outbox_message_id", "lease_owner", "lease_expires_at", "fencing_token", "created_at", "updated_at",
}

func New(config Config) *Store {
	return &Store{SQLStore: config.SQLStore, tenantScope: config.TenantScope, queueScopes: config.QueueScopes, tenantID: config.TenantID, definitions: config.DefinitionStore}
}

type scanner interface{ Scan(...any) error }

func (s *Store) columns(columns []string) string { return s.Columns(columns) }

func (s *Store) requireTenant(tenantID notification.TenantID) error {
	if tenantID == "" || tenantID != s.tenantID {
		return base.ErrExactPermissionDenied
	}
	return nil
}

func tenantScanLimit(limit int) int { return min(256, max(32, limit*2)) }
