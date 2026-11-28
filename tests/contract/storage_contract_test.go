package contract_test

import (
	"context"
	"database/sql"
	"errors"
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
	if _, err := db.Exec(`UPDATE startup_refresh_configuration SET freshness_threshold_seconds = 900 WHERE id = 1`); err != nil {
		t.Fatalf("update startup threshold: %v", err)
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

func TestMigrationAddsDurableCleanupStateAndIndependentEventDeduplication(t *testing.T) {
	db := openTestStore(t, filepath.Join(t.TempDir(), "cleanup-schema.db"))

	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatalf("schema version = %d, want 2 with cleanup migration", version)
	}

	for _, column := range []string{"cleanup_state", "cleanup_failure", "cleanup_attempted_at"} {
		var count int
		if err := db.QueryRow(`
			SELECT count(*) FROM pragma_table_info('managed_vehicles') WHERE name = ?
		`, column).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("managed_vehicles is missing %q cleanup column", column)
		}
	}

	var markerTable int
	if err := db.QueryRow(`
		SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'event_deduplication'
	`).Scan(&markerTable); err != nil {
		t.Fatal(err)
	}
	if markerTable != 1 {
		t.Fatal("migration did not create an event-ID deduplication table independent of payload records")
	}
}

func TestMigrationFromV1BackfillsDeduplicationAndPendingCleanup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade-v1.db")
	seed, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE managed_vehicles (
			provider_vehicle_id TEXT PRIMARY KEY,
			registered INTEGER NOT NULL,
			registration_generation INTEGER NOT NULL,
			latest_cached_data_observation_time INTEGER
		)`,
		`CREATE TABLE notifications (
			event_id TEXT PRIMARY KEY,
			vehicle_id TEXT NOT NULL,
			received_at INTEGER NOT NULL
		)`,
		`CREATE TABLE raw_snapshots (vehicle_id TEXT PRIMARY KEY)`,
		`CREATE TABLE signal_projections (vehicle_id TEXT, signal_code TEXT)`,
		`INSERT INTO managed_vehicles VALUES ('vehicle-v1', 0, 2, 1700000000000)`,
		`INSERT INTO notifications VALUES ('event-v1', 'vehicle-v1', 1700000000000)`,
		`INSERT INTO raw_snapshots VALUES ('vehicle-v1')`,
		`PRAGMA user_version = 1`,
	} {
		if _, err := seed.Exec(statement); err != nil {
			seed.Close()
			t.Fatalf("seed v1 database: %v", err)
		}
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	db := openTestStore(t, path)
	var state string
	if err := db.QueryRow(`
		SELECT cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = 'vehicle-v1'
	`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "pending" {
		t.Fatalf("legacy unregistered vehicle cleanup state = %q, want pending", state)
	}
	var firstSeen, expires int64
	if err := db.QueryRow(`
		SELECT first_seen_at, expires_at FROM event_deduplication WHERE event_id = 'event-v1'
	`).Scan(&firstSeen, &expires); err != nil {
		t.Fatal(err)
	}
	if firstSeen != 1700000000000 || expires-firstSeen != 7*24*60*60*1000 {
		t.Fatalf("backfilled event marker = (%d, %d), want seven-day retention", firstSeen, expires)
	}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("upgraded schema version = %d, error %v; want 2", version, err)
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

func TestDatabaseAndWALFilesHaveRestrictedPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private.db")
	db := openTestStore(t, path)
	if _, err := db.Exec(`UPDATE startup_refresh_configuration SET freshness_threshold_seconds = 600 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}

	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(file)
		if os.IsNotExist(err) && file != path {
			continue
		}
		if err != nil {
			t.Fatalf("stat %q: %v", file, err)
		}
		if got := info.Mode().Perm() & 0o077; got != 0 {
			t.Errorf("%s exposes group/other permissions: %04o", file, info.Mode().Perm())
		}
	}
}

func TestWithTxRollsBackOnCallbackFailure(t *testing.T) {
	db := openTestStore(t, filepath.Join(t.TempDir(), "transaction.db"))
	callbackErr := errors.New("deliberate test failure")

	err := storage.WithTx(context.Background(), db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE startup_refresh_configuration SET freshness_threshold_seconds = 600 WHERE id = 1`); err != nil {
			return err
		}
		return callbackErr
	})
	if !errors.Is(err, callbackErr) {
		t.Fatalf("WithTx error = %v, want callback error", err)
	}

	var threshold int
	if err := db.QueryRow(`SELECT freshness_threshold_seconds FROM startup_refresh_configuration WHERE id = 1`).Scan(&threshold); err != nil {
		t.Fatal(err)
	}
	if threshold != 300 {
		t.Fatalf("rolled-back threshold = %d, want 300", threshold)
	}
}

func TestSQLiteConnectionSafetyPragmas(t *testing.T) {
	db := openTestStore(t, filepath.Join(t.TempDir(), "pragmas.db"))
	connections := make([]*sql.Conn, 2)
	for i := range connections {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		connections[i] = conn
		t.Cleanup(func() {
			if err := conn.Close(); err != nil {
				t.Errorf("close SQLite test connection: %v", err)
			}
		})
	}

	for i, conn := range connections {
		var foreignKeys, busyTimeout int
		if err := conn.QueryRowContext(context.Background(), `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(context.Background(), `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
			t.Fatal(err)
		}
		if foreignKeys != 1 {
			t.Errorf("connection %d foreign_keys = %d, want 1", i, foreignKeys)
		}
		if busyTimeout != 5000 {
			t.Errorf("connection %d busy_timeout = %d, want 5000", i, busyTimeout)
		}
	}
}
