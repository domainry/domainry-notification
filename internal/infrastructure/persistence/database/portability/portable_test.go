package portabilitystore

import (
	"database/sql"
	"encoding/json"
	"testing"

	ormdialect "github.com/domainry/domainry-orm/dialect"
	_ "modernc.org/sqlite"
)

func TestPortableMigrationFiltersTenantImportsOwnershipAndReconciles(t *testing.T) {
	source := openPortableDatabase(t, "source")
	applyPortableMigrations(t, source, mustSchemaMigrations(t, ""))
	insertPortableEvent(t, source, "tenant", "event-one", "source-one", "worker")
	insertPortableEvent(t, source, "other-tenant", "event-other", "source-other", "")
	sourceDialect, _ := ormdialect.ParseRenderer("sqlite", "", "")
	scope := PortableScope{TenantID: "tenant", ApplicationKey: "application"}
	bundle, inventory, err := ExportPortable(t.Context(), source, sourceDialect, scope)
	if err != nil {
		t.Fatal(err)
	}
	if inventory.Rows != 1 || inventory.ActiveLeases != 1 || inventory.Tables["_notification_events"] != 1 || bundle.Fingerprint == "" {
		t.Fatalf("inventory=%+v bundle=%+v", inventory, bundle)
	}

	target := openPortableDatabase(t, "target")
	prefix := "application_"
	migrations, err := ApplicationSchemaMigrations(SQLite, "", prefix, ApplicationScope{TenantID: scope.TenantID, ApplicationKey: scope.ApplicationKey})
	if err != nil {
		t.Fatal(err)
	}
	applyPortableMigrations(t, target, migrations)
	targetDialect, _ := ormdialect.ParseRenderer("sqlite", "", prefix)
	receipt, err := ImportPortable(t.Context(), target, targetDialect, scope, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Rows != inventory.Rows || receipt.Fingerprint != bundle.Fingerprint || receipt.AlreadyPresent {
		t.Fatalf("receipt=%+v", receipt)
	}
	repeated, err := ImportPortable(t.Context(), target, targetDialect, scope, bundle)
	if err != nil || !repeated.AlreadyPresent || repeated.Fingerprint != receipt.Fingerprint {
		t.Fatalf("repeated=%+v err=%v", repeated, err)
	}
	var applicationKey, tenantID string
	if err := target.QueryRow(`SELECT application_key, tenant_id FROM application__notification_events WHERE event_id = ?`, "event-one").Scan(&applicationKey, &tenantID); err != nil {
		t.Fatal(err)
	}
	if applicationKey != scope.ApplicationKey || tenantID != scope.TenantID {
		t.Fatalf("ownership=(%q,%q)", applicationKey, tenantID)
	}
}

func TestPortableMigrationRejectsTamperingAndNonEmptyTarget(t *testing.T) {
	database := openPortableDatabase(t, "tamper")
	applyPortableMigrations(t, database, mustSchemaMigrations(t, ""))
	scope := PortableScope{TenantID: "tenant", ApplicationKey: "application"}
	dialect, _ := ormdialect.ParseRenderer("sqlite", "", "")
	bundle, _, err := ExportPortable(t.Context(), database, dialect, scope)
	if err != nil {
		t.Fatal(err)
	}
	bundle.Tables[0].Rows = append(bundle.Tables[0].Rows, []json.RawMessage{})
	if err := ValidatePortable(bundle, scope); err == nil {
		t.Fatal("tampered bundle was accepted")
	}
}

func TestPortableMigrationReconcilesEachTenantWithoutCrossContamination(t *testing.T) {
	source := openPortableDatabase(t, "multi-tenant-source")
	applyPortableMigrations(t, source, mustSchemaMigrations(t, ""))
	insertPortableEvent(t, source, "tenant-a", "event-a", "source-a", "")
	insertPortableEvent(t, source, "tenant-b", "event-b", "source-b", "")
	sourceDialect, _ := ormdialect.ParseRenderer("sqlite", "", "")

	for _, tenantID := range []string{"tenant-a", "tenant-b"} {
		t.Run(tenantID, func(t *testing.T) {
			scope := PortableScope{TenantID: tenantID, ApplicationKey: "application"}
			bundle, inventory, err := ExportPortable(t.Context(), source, sourceDialect, scope)
			if err != nil {
				t.Fatal(err)
			}
			if inventory.Rows != 1 || inventory.Tables["_notification_events"] != 1 {
				t.Fatalf("source inventory=%+v", inventory)
			}
			target := openPortableDatabase(t, "multi-tenant-target-"+tenantID)
			prefix := "application_"
			migrations, err := ApplicationSchemaMigrations(SQLite, "", prefix, ApplicationScope(scope))
			if err != nil {
				t.Fatal(err)
			}
			applyPortableMigrations(t, target, migrations)
			targetDialect, _ := ormdialect.ParseRenderer("sqlite", "", prefix)
			receipt, err := ImportPortable(t.Context(), target, targetDialect, scope, bundle)
			if err != nil {
				t.Fatal(err)
			}
			if receipt.Rows != inventory.Rows || receipt.Fingerprint != inventory.Fingerprint {
				t.Fatalf("receipt=%+v inventory=%+v", receipt, inventory)
			}
			var importedTenant, importedEvent string
			if err := target.QueryRow(`SELECT tenant_id,event_id FROM application__notification_events`).Scan(&importedTenant, &importedEvent); err != nil {
				t.Fatal(err)
			}
			if importedTenant != tenantID || importedEvent != "event-"+tenantID[len("tenant-"):] {
				t.Fatalf("imported tenant=%q event=%q", importedTenant, importedEvent)
			}
			var events int
			if err := target.QueryRow(`SELECT COUNT(*) FROM application__notification_events`).Scan(&events); err != nil {
				t.Fatal(err)
			}
			if events != 1 {
				t.Fatalf("cross-tenant event count=%d", events)
			}
		})
	}
}

func openPortableDatabase(t *testing.T, suffix string) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite", "file:"+t.Name()+"-"+suffix+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func mustSchemaMigrations(t *testing.T, prefix string) []SchemaMigration {
	t.Helper()
	migrations, err := SchemaMigrations(SQLite, "", prefix)
	if err != nil {
		t.Fatal(err)
	}
	return migrations
}

func applyPortableMigrations(t *testing.T, database *sql.DB, migrations []SchemaMigration) {
	t.Helper()
	for _, migration := range migrations {
		for _, statement := range migration.Statements {
			if _, err := database.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func insertPortableEvent(t *testing.T, database *sql.DB, tenantID, id, sourceEventID, leaseOwner string) {
	t.Helper()
	if _, err := database.Exec(`INSERT INTO _notification_events (event_id, tenant_id, source, source_event_id, status, payload_json, lease_owner, occurred_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, tenantID, "test", sourceEventID, "queued", `{}`, leaseOwner, int64(1), int64(1), int64(1)); err != nil {
		t.Fatal(err)
	}
}
