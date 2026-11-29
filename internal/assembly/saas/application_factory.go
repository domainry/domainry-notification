package saas

import (
	"context"
	"fmt"
	"strings"
	"time"

	sharedartifact "github.com/domainry/domainry-foundation/artifact"
	"github.com/domainry/domainry-foundation/requestcontext"
	identitysdk "github.com/domainry/domainry-identity-sdk"
	notificationsdk "github.com/domainry/domainry-notification-sdk"
	"github.com/domainry/domainry-notification-sdk/contract"
	"github.com/domainry/domainry-notification-sdk/deliverygateway"
	"github.com/domainry/domainry-notification-sdk/modulehost"
	"github.com/domainry/domainry-notification/internal/assembly/module"
	monitoringstore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/monitoring"
	notificationmonitoring "github.com/domainry/domainry-notification/internal/monitoring"
)

// SQLApplicationFactory assembles the same Notification domain application as
// Module mode over the service-owned, application-isolated SQL persistence.
type SQLApplicationFactory struct {
	persistence           *SQLPersistence
	options               SQLApplicationFactoryOptions
	monitoringPersistence notificationmonitoring.PersistenceSource
	monitoringRuntime     *notificationmonitoring.RuntimeState
}

type ArtifactContent interface {
	sharedartifact.ContentStore
	sharedartifact.ContentWriter
}

type SQLApplicationFactoryOptions struct {
	Persistence               *SQLPersistence
	Catalog                   modulehost.Catalog
	Clock                     modulehost.Clock
	WorkerID                  string
	WorkNotifier              modulehost.WorkNotifier
	AudienceResolver          modulehost.AudienceResolver
	DeliveryGateway           modulehost.DeliveryGateway
	RemoteDeliveryGateway     deliverygateway.Gateway
	DeliveryMetrics           modulehost.DeliveryMetrics
	ProviderTemplateValidator modulehost.ProviderTemplateValidator
	RetentionArchiveStore     modulehost.RetentionArchiveStore
	ArtifactContent           ArtifactContent
}

func NewSQLApplicationFactory(options SQLApplicationFactoryOptions) (*SQLApplicationFactory, error) {
	if options.Persistence == nil || options.Persistence.Database() == nil {
		return nil, fmt.Errorf("Notification SaaS persistence is required")
	}
	if strings.TrimSpace(options.Catalog.DefaultLocale) == "" {
		return nil, fmt.Errorf("Notification SaaS catalog default locale is required")
	}
	if options.DeliveryGateway == nil && options.RemoteDeliveryGateway == nil {
		return nil, fmt.Errorf("Notification SaaS Delivery Gateway is required")
	}
	if options.DeliveryGateway != nil && options.RemoteDeliveryGateway != nil {
		return nil, fmt.Errorf("Notification SaaS Delivery Gateway configuration is ambiguous")
	}
	if options.RetentionArchiveStore == nil && options.ArtifactContent == nil {
		return nil, fmt.Errorf("Notification SaaS shared Artifact content storage is required")
	}
	if options.Clock == nil {
		options.Clock = wallClock{}
	}
	if strings.TrimSpace(options.WorkerID) == "" {
		return nil, fmt.Errorf("Notification SaaS worker identity is required")
	}
	if options.WorkNotifier == nil {
		options.WorkNotifier = discardWorkNotifier{}
	}
	if options.AudienceResolver == nil {
		options.AudienceResolver = snapshotOnlyAudienceResolver{}
	}
	dialect, err := options.Persistence.monitoringDialect()
	if err != nil {
		return nil, err
	}
	monitoringPersistence, err := monitoringstore.New(options.Persistence.Database(), dialect, "", options.WorkerID, true)
	if err != nil {
		return nil, err
	}
	return &SQLApplicationFactory{
		persistence: options.Persistence, options: options, monitoringPersistence: monitoringPersistence,
		monitoringRuntime: notificationmonitoring.NewRuntimeState(1, true),
	}, nil
}

func (f *SQLApplicationFactory) NotificationMonitoringPersistence() notificationmonitoring.PersistenceSource {
	if f == nil {
		return nil
	}
	return f.monitoringPersistence
}

func (f *SQLApplicationFactory) NotificationMonitoringRuntime() *notificationmonitoring.RuntimeState {
	if f == nil {
		return nil
	}
	return f.monitoringRuntime
}

func (f *SQLApplicationFactory) OpenSaaS(ctx context.Context, application notificationsdk.ApplicationRef, identity identitysdk.Binding) (notificationsdk.Binding, error) {
	if f == nil || f.persistence == nil {
		return nil, fmt.Errorf("Notification SaaS Application Factory is unavailable")
	}
	if identity == nil || identity.Projection() == nil {
		return nil, fmt.Errorf("Notification SaaS Identity Projection is required")
	}
	dialect, err := f.persistence.PrepareApplication(ctx, application)
	if err != nil {
		return nil, err
	}
	archives := f.options.RetentionArchiveStore
	if archives == nil {
		archives, err = f.persistence.PrepareRetentionArchiveStore(ctx, dialect, f.options.ArtifactContent)
		if err != nil {
			return nil, err
		}
	}
	gateway := f.options.DeliveryGateway
	if gateway == nil {
		gateway = remoteDeliveryGatewayAdapter{application: application, gateway: f.options.RemoteDeliveryGateway}
	}
	host := &saasApplicationHost{
		application: application,
		database:    f.persistence.Database(),
		dialect:     dialect,
		migrations:  f.persistence.definitionMigrations(),
		identity:    identity,
		catalog:     f.options.Catalog,
		clock:       f.options.Clock,
		workerID:    f.options.WorkerID + ":" + applicationKey(application),
		notifier:    f.options.WorkNotifier,
		projection:  identityRecipientResolver{application: application, projection: identity.Projection()},
		audiences:   f.options.AudienceResolver,
		gateway:     gateway,
		metrics:     f.options.DeliveryMetrics,
		validator:   f.options.ProviderTemplateValidator,
		archives:    archives,
		monitoring:  f.monitoringRuntime,
	}
	return module.NewFactory(module.Options{}).OpenSaaSApplication(ctx, application, host)
}

func (f *SQLApplicationFactory) Close(context.Context) error {
	if f == nil || f.persistence == nil {
		return nil
	}
	return f.persistence.Close()
}

type saasApplicationHost struct {
	application notificationsdk.ApplicationRef
	database    modulehost.Database
	dialect     modulehost.Dialect
	migrations  modulehost.MigrationRegistrar
	identity    identitysdk.Binding
	catalog     modulehost.Catalog
	clock       modulehost.Clock
	workerID    string
	notifier    modulehost.WorkNotifier
	projection  modulehost.RecipientResolver
	audiences   modulehost.AudienceResolver
	gateway     modulehost.DeliveryGateway
	metrics     modulehost.DeliveryMetrics
	validator   modulehost.ProviderTemplateValidator
	archives    modulehost.RetentionArchiveStore
	monitoring  *notificationmonitoring.RuntimeState
}

func (h *saasApplicationHost) Database() modulehost.Database { return h.database }
func (h *saasApplicationHost) Dialect() modulehost.Dialect   { return h.dialect }
func (h *saasApplicationHost) Migrations() modulehost.MigrationRegistrar {
	return h.migrations
}
func (h *saasApplicationHost) WorkspaceScope() modulehost.WorkspaceScope {
	return exactWorkspaceScope{workspaceID: h.application.WorkspaceID}
}
func (h *saasApplicationHost) QueueScopes() modulehost.QueueScopeIndex {
	return exactQueueScope{workspaceID: h.application.WorkspaceID}
}
func (h *saasApplicationHost) RetentionArchiveStore() modulehost.RetentionArchiveStore {
	return h.archives
}
func (h *saasApplicationHost) Identity() identitysdk.Binding                   { return h.identity }
func (h *saasApplicationHost) Clock() modulehost.Clock                         { return h.clock }
func (h *saasApplicationHost) WorkerID() string                                { return h.workerID }
func (h *saasApplicationHost) Catalog() modulehost.Catalog                     { return h.catalog }
func (h *saasApplicationHost) WorkNotifier() modulehost.WorkNotifier           { return h.notifier }
func (h *saasApplicationHost) RecipientResolver() modulehost.RecipientResolver { return h.projection }
func (h *saasApplicationHost) AudienceResolver() modulehost.AudienceResolver   { return h.audiences }
func (h *saasApplicationHost) DeliveryGateway() modulehost.DeliveryGateway     { return h.gateway }
func (h *saasApplicationHost) DeliveryMetrics() modulehost.DeliveryMetrics     { return h.metrics }
func (h *saasApplicationHost) ProviderTemplateValidator() modulehost.ProviderTemplateValidator {
	return h.validator
}
func (h *saasApplicationHost) NotificationMonitoringRuntime() *notificationmonitoring.RuntimeState {
	return h.monitoring
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now().UTC() }

type discardWorkNotifier struct{}

func (discardWorkNotifier) Notify(context.Context, modulehost.WorkLocator) {}

type exactWorkspaceScope struct{ workspaceID string }

func (s exactWorkspaceScope) Context(ctx context.Context, workspaceID string) context.Context {
	if strings.TrimSpace(workspaceID) == strings.TrimSpace(s.workspaceID) {
		return ctx
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

type exactQueueScope struct{ workspaceID string }

func (s exactQueueScope) Register(_ context.Context, _ modulehost.Executor, _ string, workspaceID, _ string) error {
	if strings.TrimSpace(workspaceID) != strings.TrimSpace(s.workspaceID) {
		return fmt.Errorf("Notification SaaS queue workspace scope mismatch")
	}
	return nil
}
func (s exactQueueScope) Workspaces(_ context.Context, _ modulehost.Queryer, _ string, limit int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	return []string{s.workspaceID}, nil
}

type identityRecipientResolver struct {
	application notificationsdk.ApplicationRef
	projection  identitysdk.Projection
}

func (d identityRecipientResolver) FindRecipient(ctx context.Context, workspaceID, userID string) (modulehost.Recipient, bool, error) {
	if strings.TrimSpace(workspaceID) != d.application.WorkspaceID || strings.TrimSpace(userID) == "" {
		return modulehost.Recipient{}, false, nil
	}
	user, found, err := d.projection.FindUser(requestcontext.WithWorkspaceID(ctx, workspaceID), identitysdk.UserLookup{UserID: identitysdk.SubjectID(userID)})
	if err != nil || !found {
		return modulehost.Recipient{}, found, err
	}
	return modulehost.Recipient{ID: user.UserID, Email: user.Email, Locale: user.Locale, Timezone: user.Timezone}, true, nil
}

// Runtime-business audience callbacks are deliberately unavailable in SaaS.
// Publications must carry recipient snapshots or use Identity-owned facts.
type snapshotOnlyAudienceResolver struct{}

func (snapshotOnlyAudienceResolver) ResolveAudience(context.Context, string, contract.NotificationEvent) ([]string, error) {
	return nil, fmt.Errorf("Notification SaaS requires a recipient snapshot for Runtime-business audiences")
}

type remoteDeliveryGatewayAdapter struct {
	application notificationsdk.ApplicationRef
	gateway     deliverygateway.Gateway
}

func (a remoteDeliveryGatewayAdapter) Dispatch(ctx context.Context, request modulehost.DeliveryRequest) (modulehost.DeliveryReceipt, error) {
	dedupeKey := strings.TrimSpace(request.DedupeKey)
	if dedupeKey == "" {
		dedupeKey = strings.TrimSpace(request.PlanID)
	}
	fallbacks := make([]deliverygateway.Fallback, len(request.Fallbacks))
	for index, fallback := range request.Fallbacks {
		fallbacks[index] = deliverygateway.Fallback{ConnectorKey: fallback.ConnectorKey, ConnectionKey: fallback.ConnectionKey, Operation: fallback.Operation, Rendered: fallback.Rendered}
	}
	receipt, err := a.gateway.Dispatch(ctx, a.application, deliverygateway.Request{
		RequestID: request.PlanID, WorkspaceID: request.WorkspaceID, PlanID: request.PlanID, EventID: request.EventID, Channel: request.Channel,
		ConnectorKey: request.ConnectorKey, ConnectionKey: request.ConnectionKey, Operation: request.Operation, DedupeKey: dedupeKey,
		DeliverAfter: request.DeliverAfter, CreatedAt: request.CreatedAt, Rendered: request.Rendered, Fallbacks: fallbacks,
	})
	if err != nil {
		return modulehost.DeliveryReceipt{}, err
	}
	return modulehost.DeliveryReceipt{MessageID: receipt.MessageID}, nil
}

var _ ApplicationFactory = (*SQLApplicationFactory)(nil)
var _ modulehost.Host = (*saasApplicationHost)(nil)
var _ modulehost.DeliveryGateway = remoteDeliveryGatewayAdapter{}
