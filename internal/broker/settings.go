package broker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"smartcar-broker/internal/storage"
)

// GetStartupRefreshConfiguration returns the persisted startup-only freshness
// threshold. The initial migration seeds its default as 300 seconds.
func GetStartupRefreshConfiguration(ctx context.Context, db *sql.DB) (StartupRefreshConfiguration, error) {
	if ctx == nil || db == nil {
		return StartupRefreshConfiguration{}, errors.New("settings lookup requires a context and database")
	}
	var value int64
	if err := db.QueryRowContext(ctx, `
		SELECT freshness_threshold_seconds
		FROM startup_refresh_configuration WHERE id = 1
	`).Scan(&value); err != nil {
		return StartupRefreshConfiguration{}, fmt.Errorf("load startup refresh configuration: %w", err)
	}
	threshold, err := NewFreshnessThresholdSeconds(value)
	if err != nil {
		return StartupRefreshConfiguration{}, fmt.Errorf("validate stored startup threshold: %w", err)
	}
	return StartupRefreshConfiguration{FreshnessThresholdSeconds: threshold}, nil
}

// SetStartupRefreshThreshold atomically persists a positive freshness
// threshold. It affects startup initialization only; it does not schedule
// refreshes while the process is running.
func SetStartupRefreshThreshold(ctx context.Context, db *sql.DB, threshold FreshnessThresholdSeconds) error {
	if ctx == nil || db == nil {
		return errors.New("settings update requires a context and database")
	}
	validated, err := NewFreshnessThresholdSeconds(int64(threshold))
	if err != nil {
		return err
	}

	return storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE startup_refresh_configuration
			SET freshness_threshold_seconds = ?
			WHERE id = 1
		`, int64(validated))
		if err != nil {
			return fmt.Errorf("persist startup refresh threshold: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("check startup threshold update: %w", err)
		}
		if affected != 1 {
			return errors.New("startup refresh configuration is missing")
		}
		return nil
	})
}

// RecordFailure upserts only a known sanitized category and timestamps. Raw
// provider error strings and secret-bearing diagnostics are not accepted.
func RecordFailure(ctx context.Context, db *sql.DB, failure FailureState) error {
	if ctx == nil || db == nil {
		return errors.New("failure recording requires a context and database")
	}
	if failure.Scope.IsZero() {
		return errors.New("failure scope is required")
	}
	if _, err := ParseFailureScope(failure.Scope.String()); err != nil {
		return err
	}
	category, err := ParseFailureCategory(string(failure.SanitizedCategory))
	if err != nil {
		return err
	}
	occurredAt, err := unixMillis(failure.OccurredAt)
	if err != nil {
		return fmt.Errorf("invalid failure occurrence time: %w", err)
	}
	var retryAt any
	if failure.RetryAt != nil {
		retryMillis, err := unixMillis(*failure.RetryAt)
		if err != nil {
			return fmt.Errorf("invalid failure retry time: %w", err)
		}
		if retryMillis < occurredAt {
			return errors.New("failure retry time precedes occurrence time")
		}
		retryAt = retryMillis
	}

	return storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO failure_states (scope, sanitized_category, occurred_at, retry_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(scope) DO UPDATE SET
				sanitized_category = excluded.sanitized_category,
				occurred_at = excluded.occurred_at,
				retry_at = excluded.retry_at
		`, failure.Scope.String(), string(category), occurredAt, retryAt)
		if err != nil {
			return fmt.Errorf("persist sanitized failure state: %w", err)
		}
		return nil
	})
}

// GetFailure returns the most recently persisted failure for a validated
// subsystem scope.
func GetFailure(ctx context.Context, db *sql.DB, scope FailureScope) (FailureState, error) {
	if ctx == nil || db == nil {
		return FailureState{}, errors.New("failure lookup requires a context and database")
	}
	if scope.IsZero() {
		return FailureState{}, errors.New("failure scope is required")
	}
	if _, err := ParseFailureScope(scope.String()); err != nil {
		return FailureState{}, err
	}

	var (
		rawScope    string
		rawCategory string
		occurred    int64
		retryAt     sql.NullInt64
	)
	if err := db.QueryRowContext(ctx, `
		SELECT scope, sanitized_category, occurred_at, retry_at
		FROM failure_states WHERE scope = ?
	`, scope.String()).Scan(&rawScope, &rawCategory, &occurred, &retryAt); err != nil {
		return FailureState{}, fmt.Errorf("load sanitized failure state: %w", err)
	}
	parsedScope, err := ParseFailureScope(rawScope)
	if err != nil {
		return FailureState{}, err
	}
	category, err := ParseFailureCategory(rawCategory)
	if err != nil {
		return FailureState{}, err
	}
	result := FailureState{
		Scope:             parsedScope,
		SanitizedCategory: category,
		OccurredAt:        time.UnixMilli(occurred).UTC(),
	}
	if retryAt.Valid {
		value := time.UnixMilli(retryAt.Int64).UTC()
		result.RetryAt = &value
	}
	return result, nil
}

// ClearFailure removes a resolved failure for a validated scope.
func ClearFailure(ctx context.Context, db *sql.DB, scope FailureScope) error {
	if ctx == nil || db == nil || scope.IsZero() {
		return errors.New("failure clearing requires a context, database, and scope")
	}
	if _, err := ParseFailureScope(scope.String()); err != nil {
		return err
	}
	return storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM failure_states WHERE scope = ?`, scope.String()); err != nil {
			return fmt.Errorf("clear sanitized failure state: %w", err)
		}
		return nil
	})
}
