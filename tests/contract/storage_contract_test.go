package contract_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
	"smartcar-broker/internal/storage"
)

func openTestStore(t *testing.T, path string) *sql.DB {
	t.Helper()

	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("storage.Open(%q): %v", path, err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close storage: %v", err)
		}
	})
	return db
}

func TestMigrationFailureLeavesNoPartialSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migration-failure.db")
	seed, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Exec(`CREATE TABLE managed_vehicles (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := storage.Open(context.Background(), path)
	if err == nil {
		db.Close()
		t.Fatal("expected conflicting migration to fail")
	}

	check, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()

	var tableCount int
	if err := check.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'connections'`).Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Fatal("failed migration left the earlier connections table behind")
	}

	var schemaVersion int
	if err := check.QueryRow(`PRAGMA user_version`).Scan(&schemaVersion); err != nil {
		t.Fatal(err)
	}
	if schemaVersion != 0 {
		t.Fatalf("failed migration advanced schema version to %d", schemaVersion)
	}
}

func TestStorePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "persistent.db")

	db := openTestStore(t, path)
	if _, err := db.Exec(`INSERT INTO startup_refresh_configuration (id, freshness_threshold_seconds) VALUES (1, 900)`); err != nil {
		t.Fatalf("write startup threshold: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer reopened.Close()

	var threshold int
	if err := reopened.QueryRow(`SELECT freshness_threshold_seconds FROM startup_refresh_configuration WHERE id = 1`).Scan(&threshold); err != nil {
		t.Fatalf("read persisted threshold: %v", err)
	}
	if threshold != 900 {
		t.Fatalf("persisted threshold = %d, want 900", threshold)
	}
}

func TestForeignKeysRejectOrphanManagedVehicle(t *testing.T) {
	db := openTestStore(t, filepath.Join(t.TempDir(), "foreign-keys.db"))

	_, err := db.Exec(`
		INSERT INTO managed_vehicles
			(provider_vehicle_id, connection_id, registered, registration_generation)
		VALUES ('vehicle-orphan', 'missing-connection', 0, 0)
	`)
	if err == nil {
		t.Fatal("expected foreign-key constraint to reject an orphan vehicle")
	}
}

func TestOpenFailsSafelyForDirectoryPath(t *testing.T) {
	path := t.TempDir()
	if _, err := storage.Open(context.Background(), path); err == nil {
		t.Fatal("expected opening a directory as the database to fail")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatalf("database failure changed directory path: info=%v err=%v", info, err)
	}
}
