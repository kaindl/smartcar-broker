package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// PersistStartupRefresh atomically rechecks the registration generation before
// applying startup signals. It returns false when the registration changed.
func PersistStartupRefresh(ctx context.Context, db *sql.DB, vehicleID string, generation uint64, startedAt time.Time, projections []SignalProjectionRecord) (bool, error) {
	if ctx == nil || db == nil || !validNotificationIdentifier(vehicleID) || generation > math.MaxInt64 {
		return false, errors.New("invalid startup refresh arguments")
	}
	startedMillis, err := notificationMillis(startedAt)
	if err != nil {
		return false, err
	}
	for _, projection := range projections {
		if projection.Source != "startup_refresh" {
			return false, errors.New("startup refresh has an invalid source")
		}
		if err := validateSignalProjectionRecord(projection); err != nil {
			return false, err
		}
	}
	matched := false
	err = WithTx(ctx, db, func(tx *sql.Tx) error {
		current, err := startupGenerationMatches(ctx, tx, vehicleID, generation)
		if err != nil || !current {
			return err
		}
		matched = true
		var latest int64
		hasUpdate := false
		for _, projection := range projections {
			updated, err := persistSignalProjection(ctx, tx, vehicleID, projection)
			if err != nil {
				return err
			}
			if updated && projection.ValidatedValue != nil && projection.Error == "" {
				observed, err := notificationMillis(projection.BrokerObservedTime)
				if err != nil {
					return err
				}
				if !hasUpdate || observed > latest {
					latest = observed
				}
				hasUpdate = true
			}
		}
		if hasUpdate {
			_, err := tx.ExecContext(ctx, `
				UPDATE managed_vehicles
				SET latest_cached_data_observation_time = CASE
					WHEN latest_cached_data_observation_time IS NULL OR latest_cached_data_observation_time < ?
					THEN ? ELSE latest_cached_data_observation_time END
				WHERE provider_vehicle_id = ? AND registered = 1 AND registration_generation = ?
			`, latest, latest, vehicleID, int64(generation))
			if err != nil {
				return fmt.Errorf("update startup observation time: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM failure_states WHERE scope = ? AND occurred_at <= ?
			`, VehicleFailureScope(vehicleID), startedMillis); err != nil {
				return fmt.Errorf("clear previous vehicle failure: %w", err)
			}
		}
		return nil
	})
	return matched, err
}

// RecordStartupFailure records a sanitized error only if the original
// vehicle registration is still current.
func RecordStartupFailure(ctx context.Context, db *sql.DB, vehicleID string, generation uint64, occurredAt time.Time, category string) error {
	if ctx == nil || db == nil || !validNotificationIdentifier(vehicleID) || generation > math.MaxInt64 {
		return errors.New("invalid startup failure arguments")
	}
	if category != "provider_unavailable" && category != "provider_invalid_data" {
		return errors.New("invalid startup failure category")
	}
	millis, err := notificationMillis(occurredAt)
	if err != nil {
		return err
	}
	return WithTx(ctx, db, func(tx *sql.Tx) error {
		current, err := startupGenerationMatches(ctx, tx, vehicleID, generation)
		if err != nil || !current {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO failure_states (scope, sanitized_category, occurred_at, retry_at)
			VALUES (?, ?, ?, NULL)
			ON CONFLICT(scope) DO UPDATE SET
				sanitized_category = excluded.sanitized_category,
				occurred_at = excluded.occurred_at, retry_at = NULL
			WHERE failure_states.occurred_at <= excluded.occurred_at
		`, VehicleFailureScope(vehicleID), category, millis)
		if err != nil {
			return fmt.Errorf("persist startup vehicle failure: %w", err)
		}
		return nil
	})
}

func startupGenerationMatches(ctx context.Context, tx *sql.Tx, vehicleID string, generation uint64) (bool, error) {
	var registered bool
	var current int64
	err := tx.QueryRowContext(ctx, `SELECT registered, registration_generation
		FROM managed_vehicles WHERE provider_vehicle_id = ?`, vehicleID).Scan(&registered, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check startup vehicle registration: %w", err)
	}
	return registered && current >= 0 && uint64(current) == generation, nil
}
