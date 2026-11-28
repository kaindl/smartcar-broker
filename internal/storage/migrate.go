package storage

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
)

//go:embed migrations/*.sql
var migrations embed.FS

const latestSchemaVersion = 2

func migrate(ctx context.Context, db *sql.DB) error {
	return WithTx(ctx, db, func(tx *sql.Tx) error {
		var currentVersion int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&currentVersion); err != nil {
			return fmt.Errorf("read schema version: %w", err)
		}
		if currentVersion > latestSchemaVersion {
			return fmt.Errorf("database schema version %d is newer than supported version %d", currentVersion, latestSchemaVersion)
		}
		for version := currentVersion + 1; version <= latestSchemaVersion; version++ {
			name := fmt.Sprintf("migrations/%03d_%s.sql", version, migrationSuffix(version))
			script, err := migrations.ReadFile(name)
			if err != nil {
				return fmt.Errorf("read migration %d: %w", version, err)
			}
			if _, err := tx.ExecContext(ctx, string(script)); err != nil {
				return fmt.Errorf("execute migration %d: %w", version, err)
			}
			var migratedVersion int
			if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&migratedVersion); err != nil {
				return fmt.Errorf("verify migration %d: %w", version, err)
			}
			if migratedVersion != version {
				return fmt.Errorf("migration %d set schema version %d", version, migratedVersion)
			}
		}
		return nil
	})
}

func migrationSuffix(version int) string {
	switch version {
	case 1:
		return "initial"
	case 2:
		return "vehicle_cleanup"
	default:
		return fmt.Sprintf("version_%d", version)
	}
}
