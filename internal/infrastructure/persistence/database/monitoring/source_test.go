package monitoringstore_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	sqlstore "github.com/domainry/domainry-notification/internal/infrastructure/persistence"
	monitoringstore "github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/monitoring"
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
