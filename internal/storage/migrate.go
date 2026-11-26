package storage

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
)

//go:embed migrations/*.sql
var migrations embed.FS

const latestSchemaVersion = 1

func migrate(ctx context.Context, db *sql.DB) error {
	return WithTx(ctx, db, func(tx *sql.Tx) error {
		var currentVersion int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&currentVersion); err != nil {
			return fmt.Errorf("read schema version: %w", err)
		}
		if currentVersion > latestSchemaVersion {
			return fmt.Errorf("database schema version %d is newer than supported version %d", currentVersion, latestSchemaVersion)
		}
		if currentVersion == latestSchemaVersion {
			return nil
		}

		script, err := migrations.ReadFile("migrations/001_initial.sql")
		if err != nil {
			return fmt.Errorf("read initial migration: %w", err)
		}
		if _, err := tx.ExecContext(ctx, string(script)); err != nil {
			return fmt.Errorf("execute initial migration: %w", err)
		}

		var migratedVersion int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&migratedVersion); err != nil {
			return fmt.Errorf("verify migrated schema version: %w", err)
		}
		if migratedVersion != latestSchemaVersion {
			return fmt.Errorf("migration set schema version %d, want %d", migratedVersion, latestSchemaVersion)
		}
		return nil
	})
}
