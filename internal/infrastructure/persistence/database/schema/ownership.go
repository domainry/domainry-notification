package schema

import "github.com/domainry/domainry-foundation/schemaownership"

const (
	MigrationOwner                        = "notification"
	NotificationAlertGroupsTable          = "_notification_alert_groups"
	NotificationDeliveriesTable           = "_notification_deliveries"
	NotificationDeliveryReservationsTable = "_notification_delivery_reservations"
	NotificationDeliveryAttemptsTable     = "_notification_delivery_attempts"
	NotificationEventsTable               = "_notification_events"
	NotificationInboxDelegationsTable     = "_notification_inbox_delegations"
	NotificationInboxItemsTable           = "_notification_inbox_items"
	NotificationUserSettingsTable         = "_notification_user_settings"
)

var tableOwnership = []schemaownership.Table{
	{
		Name: NotificationAlertGroupsTable, Owner: MigrationOwner, Kind: schemaownership.KindState, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionUserErase, PrimaryKey: []string{"id"},
		BoundedQueryPath: "tenant/recipient/group identity or tenant state/updated_at index with bounded mailbox processing",
		DeletionPolicy:   "subject erasure anonymizes recipient and acknowledgement identities; retention archives then purges resolved groups unless held",
	},
	{
		Name: NotificationDeliveriesTable, Owner: MigrationOwner, Kind: schemaownership.KindEntity, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionTechnicalTTL, PrimaryKey: []string{"id"}, EntityIDColumn: "delivery_id", EntityIDPrefix: "delivery", BusinessKey: []string{"delivery_id"},
		BoundedQueryPath: "tenant delivery identity, recipient/channel frequency and dedupe indexes, plus bounded due lease claims",
		DeletionPolicy:   "subject erasure anonymizes recipients and payloads; retention archives then purges eligible terminal delivery and reservation rows unless held",
	},
	{
		Name: NotificationDeliveryAttemptsTable, Owner: MigrationOwner, Kind: schemaownership.KindDependent, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionTechnicalTTL, PrimaryKey: []string{"id"},
		BoundedQueryPath: "tenant attempt identity, immutable event/delivery fence identity and bounded governance time range",
		DeletionPolicy:   "history retention archives then purges attempts older than the configured cutoff unless a legal hold applies",
	},
	{
		Name: NotificationDeliveryReservationsTable, Owner: MigrationOwner, Kind: schemaownership.KindState, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionTechnicalTTL, PrimaryKey: []string{"id"},
		BoundedQueryPath: "tenant/reservation key identity with recipient/channel frequency and dedupe-window indexes",
		DeletionPolicy:   "reservations expire with the delivery dedupe and rate-limit retention window; subject erasure anonymizes recipient keys",
	},
	{
		Name: NotificationEventsTable, Owner: MigrationOwner, Kind: schemaownership.KindEntity, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionTechnicalTTL, PrimaryKey: []string{"id"}, EntityIDColumn: "event_id", EntityIDPrefix: "notevt", BusinessKey: []string{"event_id"},
		BoundedQueryPath: "tenant event or source identity and bounded status/next-attempt lease claims",
		DeletionPolicy:   "subject erasure redacts recipient payloads; retention archives then purges materialized or failed events unless held",
	},
	{
		Name: NotificationInboxDelegationsTable, Owner: MigrationOwner, Kind: schemaownership.KindEntity, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionUserErase, PrimaryKey: []string{"id"}, EntityIDColumn: "delegation_id", EntityIDPrefix: "deleg", BusinessKey: []string{"delegation_id"},
		BoundedQueryPath: "tenant delegation identity and tenant/delegate/enabled time-window index",
		DeletionPolicy:   "explicit delegation removal and subject erasure physically delete owner or delegate rows",
	},
	{
		Name: NotificationInboxItemsTable, Owner: MigrationOwner, Kind: schemaownership.KindEntity, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionUserErase, PrimaryKey: []string{"id"}, EntityIDColumn: "item_id", EntityIDPrefix: "inbox", BusinessKey: []string{"item_id"},
		BoundedQueryPath: "tenant mailbox cursor by recipient/archived_at/updated_at/id with unread, facet and alert-group indexes",
		DeletionPolicy:   "subject erasure anonymizes recipient and rendered content; retention archives then purges closed history unless held",
	},
	{
		Name: NotificationUserSettingsTable, Owner: MigrationOwner, Kind: schemaownership.KindState, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionUserErase, PrimaryKey: []string{"id"},
		BoundedQueryPath: "exact tenant/recipient/kind/key identity and tenant/kind/recipient/key ordered listing",
		DeletionPolicy:   "explicit preference or saved-view deletion and subject erasure physically delete the user-scoped row",
	},
}

func SchemaOwnership() []schemaownership.Table {
	return schemaownership.Clone(tableOwnership)
}

func OwnedTables() []string {
	return schemaownership.Names(SchemaOwnership())
}
