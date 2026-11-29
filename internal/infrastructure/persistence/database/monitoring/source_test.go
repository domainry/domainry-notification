package monitoringstore_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	delivery "github.com/domainry/domainry-notification/internal/domain/delivery/model"
	inbox "github.com/domainry/domainry-notification/internal/domain/inbox/model"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	sqlstore "github.com/domainry/domainry-notification/internal/infrastructure/persistence"
	monitoringstore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/monitoring"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/timejson"
	"github.com/domainry/domainry-notification/internal/monitoringmodel"
	ormdialect "github.com/domainry/domainry-orm/dialect"
	_ "modernc.org/sqlite"
)

func TestSourceReadsWorkspaceScopedDurableNotificationFacts(t *testing.T) {
	database, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })
	migrations, err := sqlstore.SchemaMigrations(sqlstore.SQLite, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		for _, statement := range migration.Statements {
			if _, err = database.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	dialect, err := ormdialect.ParseRenderer("sqlite", "", "")
	if err != nil {
		t.Fatal(err)
	}
	source, err := monitoringstore.New(database, dialect, "workspace-a", "worker-a", false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	insertEvent(t, database, "queued", "workspace-a", "", 0, now.Add(time.Minute), now.Add(-time.Minute), now.Add(-time.Minute))
	insertEvent(t, database, "queued", "workspace-a", "", 2, now.Add(time.Minute), now.Add(-2*time.Minute), now.Add(-time.Minute))
	insertEvent(t, database, "processing", "workspace-a", "worker-a", 1, now.Add(time.Minute), now.Add(-3*time.Minute), now.Add(-time.Minute))
	insertEvent(t, database, "processing", "workspace-a", "worker-b", 1, now.Add(-time.Minute), now.Add(-4*time.Minute), now.Add(-time.Minute))
	insertEvent(t, database, "failed", "workspace-a", "", 8, now, now.Add(-4*time.Minute), now.Add(-time.Minute))
	insertEvent(t, database, "materialized", "workspace-a", "", 0, now, now.Add(-time.Minute), now.Add(-time.Minute))
	insertEvent(t, database, "failed", "workspace-b", "", 8, now, now.Add(-time.Minute), now.Add(-time.Minute))

	insertDelivery(t, database, "queued", "workspace-a", "", 0, now.Add(time.Minute), now.Add(-time.Minute), now.Add(-time.Minute))
	insertDelivery(t, database, "processing", "workspace-a", "worker-a", 1, now.Add(time.Minute), now.Add(-2*time.Minute), now.Add(-time.Minute))
	insertDelivery(t, database, "failed", "workspace-a", "", 8, now, now.Add(-3*time.Minute), now.Add(-time.Minute))
	insertDelivery(t, database, "planned", "workspace-a", "", 1, now, now.Add(-2*time.Minute), now.Add(-time.Minute))
	insertDelivery(t, database, "cancelled", "workspace-a", "", 0, now, now.Add(-time.Minute), now.Add(-time.Minute))

	snapshot, err := source.NotificationMonitoringSnapshot(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.InboxQueued != 2 || snapshot.InboxRetrying != 1 || snapshot.InboxLive != 1 || snapshot.InboxLocalLive != 1 || snapshot.InboxExpired != 1 || snapshot.InboxDeadLetters != 1 {
		t.Fatalf("inbox snapshot=%+v", snapshot)
	}
	if snapshot.DeliveryQueued != 1 || snapshot.DeliveryRetrying != 0 || snapshot.DeliveryLive != 1 || snapshot.DeliveryLocalLive != 1 || snapshot.DeliveryExpired != 0 || snapshot.DeliveryDeadLetters != 1 {
		t.Fatalf("delivery snapshot=%+v", snapshot)
	}
	if snapshot.Arrivals != 11 || snapshot.Completions != 5 || snapshot.DeliveryTotal != 2 || snapshot.DeliveryGood != 1 || snapshot.DeliveryBad != 1 || !snapshot.OldestRecoveryAt.Equal(now.Add(-4*time.Minute)) {
		t.Fatalf("aggregate snapshot=%+v", snapshot)
	}
}

func TestNotificationTraceDetailIsWorkspaceScopedRedactedAndBounded(t *testing.T) {
	database, err := sql.Open("sqlite", "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })
	migrations, err := sqlstore.SchemaMigrations(sqlstore.SQLite, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		for _, statement := range migration.Statements {
			if _, err = database.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	dialect, err := ormdialect.ParseRenderer("sqlite", "", "")
	if err != nil {
		t.Fatal(err)
	}
	source, err := monitoringstore.New(database, dialect, "workspace-a", "worker-a", false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	eventRaw, _ := timejson.Marshal(inbox.Event{
		EventID: "event-1", WorkspaceID: "workspace-a", EventType: "workflow.failed", Category: "workflow", Severity: "error",
		RecipientUserIDs: []notification.UserID{"recipient-secret"}, OccurredAt: now.Format(time.RFC3339Nano), CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano),
	})
	if _, err = database.Exec(`INSERT INTO _notification_events (event_id,workspace_id,source,source_event_id,status,payload_json,trace_context,attempt_count,occurred_at,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		"event-1", "workspace-a", "workflow", "source-1", "materialized", eventRaw, `{"trace_id":"trace-secret","lease_owner":"worker-secret"}`, 0, now.UnixMilli(), now.UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	deliveryRaw, _ := timejson.Marshal(delivery.Plan{
		DeliveryID: "delivery-1", WorkspaceID: "workspace-a", EventID: "event-1", Channel: "email", TemplateKey: "workflow.failed",
		ConnectorKey: "mail", ConnectionKey: "connection-secret", Operation: "send_email", RecipientUserIDs: []notification.UserID{"recipient-secret"}, Variables: map[string]any{"password": "variable-secret"}, LeaseOwner: "worker-secret", FencingToken: 42,
		CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano),
	})
	if _, err = database.Exec(`INSERT INTO _notification_deliveries (delivery_id,workspace_id,event_id,channel,status,payload_json,trace_context,attempt_count,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		"delivery-1", "workspace-a", "event-1", "email", "planned", deliveryRaw, `{"trace_id":"trace-secret"}`, 0, now.UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	attempt := 1
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: "workspace-a", SubjectID: "operator", RequestID: "0123456789abcdef0123456789abcdef"}
	requests := []monitoringcontract.TraceDetailRequest{
		{ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: "notification", OwnerExecutionID: "event-1", ContentReference: monitoringmodel.ContentReference("event", "event-1"), SpanKind: "notification", OperationKey: "notification.inbox.materialize", Attempt: &attempt},
		{ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: "notification", OwnerExecutionID: "delivery-1", ContentReference: monitoringmodel.ContentReference("delivery", "delivery-1"), SpanKind: "notification", OperationKey: "notification.delivery.dispatch", Attempt: &attempt},
	}
	for _, request := range requests {
		detail, detailErr := source.NotificationTraceDetail(t.Context(), request, principal)
		if detailErr != nil {
			t.Fatal(detailErr)
		}
		if detailErr = detail.ValidateFor(request); detailErr != nil {
			t.Fatalf("invalid detail: %v\n%+v", detailErr, detail)
		}
		encoded, _ := json.Marshal(detail)
		text := string(encoded)
		for _, forbidden := range []string{"recipient-secret", "variable-secret", "connection-secret", "trace-secret", "worker-secret", `"fencing_token":`, `"trace_context":`} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("sensitive/internal value %q escaped into detail: %s", forbidden, text)
			}
		}
	}

	foreign := principal
	foreign.WorkspaceID = "workspace-b"
	if _, err = source.NotificationTraceDetail(t.Context(), requests[0], foreign); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("cross-workspace lookup err=%v", err)
	}
	forged := requests[1]
	forged.ContentReference = monitoringmodel.ContentReference("delivery", "invented")
	if _, err = source.NotificationTraceDetail(t.Context(), forged, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("invented reference err=%v", err)
	}
}

var rowSequence int

func insertEvent(t *testing.T, database *sql.DB, status, workspace, owner string, attempts int, leaseExpires, createdAt, updatedAt time.Time) {
	t.Helper()
	rowSequence++
	id := fmt.Sprintf("event-%d", rowSequence)
	_, err := database.Exec(`INSERT INTO _notification_events (event_id,workspace_id,source,source_event_id,status,payload_json,attempt_count,next_attempt_at,lease_owner,lease_expires_at,occurred_at,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, workspace, "test", id, status, `{}`, attempts, 0, owner, leaseExpires.UnixMilli(), createdAt.UnixMilli(), createdAt.UnixMilli(), updatedAt.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
}

func insertDelivery(t *testing.T, database *sql.DB, status, workspace, owner string, attempts int, leaseExpires, createdAt, updatedAt time.Time) {
	t.Helper()
	rowSequence++
	id := fmt.Sprintf("delivery-%d", rowSequence)
	_, err := database.Exec(`INSERT INTO _notification_deliveries (delivery_id,workspace_id,event_id,channel,status,payload_json,attempt_count,next_attempt_at,lease_owner,lease_expires_at,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, id, workspace, "source-event", "email", status, `{}`, attempts, 0, owner, leaseExpires.UnixMilli(), createdAt.UnixMilli(), updatedAt.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
}
