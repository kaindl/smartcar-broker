package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// NotificationRecord is the storage-layer representation of one verified
// provider event. JSONBytes contains the original complete event body.
type NotificationRecord struct {
	EventID         string
	VehicleID       string
	Sequence        *uint64
	ReceivedAt      time.Time
	JSONBytes       []byte
	ProcessingState string
	Projections     []SignalProjectionRecord
}

// SignalProjectionRecord is a storage-safe normalized signal value emitted by
// the broker's boundary validator.
type SignalProjectionRecord struct {
	SignalCode            string
	ValidatedValue        []byte
	Unit                  string
	ProviderRetrievalTime *time.Time
	BrokerObservedTime    time.Time
	Source                string
	Error                 string
}

const eventDeduplicationRetentionMillis int64 = 7 * 24 * 60 * 60 * 1000

// PersistNotification stores an event idempotently and updates the raw cache
// only for a newly received, registered vehicle event with a strictly newer
// sequence. Out-of-order events are retained with state "ignored".
func PersistNotification(ctx context.Context, db *sql.DB, record NotificationRecord) error {
	if ctx == nil || db == nil {
		return errors.New("notification persistence requires a context and database")
	}
	if !validNotificationIdentifier(record.EventID) || !validNotificationIdentifier(record.VehicleID) {
		return errors.New("notification has an invalid event or vehicle ID")
	}
	if record.ProcessingState != "accepted" && record.ProcessingState != "provider_error" {
		return errors.New("notification has an invalid processing state")
	}
	receivedAt, err := notificationMillis(record.ReceivedAt)
	if err != nil {
		return err
	}
	if len(record.JSONBytes) == 0 || !json.Valid(record.JSONBytes) ||
		len(strings.TrimSpace(string(record.JSONBytes))) == 0 ||
		strings.TrimSpace(string(record.JSONBytes))[0] != '{' {
		return errors.New("notification must contain a complete JSON object")
	}

	var event struct {
		EventID   string `json:"eventId"`
		EventType string `json:"eventType"`
		Data      struct {
			Vehicle struct {
				ID string `json:"id"`
			} `json:"vehicle"`
		} `json:"data"`
		Meta struct {
			Sequence json.RawMessage `json:"sequence"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(record.JSONBytes, &event); err != nil ||
		event.EventID != record.EventID || event.Data.Vehicle.ID != record.VehicleID {
		return errors.New("notification body does not match its event or vehicle ID")
	}
	switch record.ProcessingState {
	case "accepted":
		if event.EventType != "VEHICLE_STATE" || record.Sequence == nil || *record.Sequence > math.MaxInt64 {
			return errors.New("accepted notification has invalid event type or sequence")
		}
		sequence, err := strconv.ParseInt(string(bytes.TrimSpace(event.Meta.Sequence)), 10, 64)
		if err != nil || sequence < 0 || uint64(sequence) != *record.Sequence {
			return errors.New("notification sequence does not match its event body")
		}
	case "provider_error":
		if event.EventType != "VEHICLE_ERROR" || record.Sequence != nil || len(record.Projections) != 0 {
			return errors.New("provider-error notification has invalid event type or sequence")
		}
	}
	for _, projection := range record.Projections {
		if err := validateSignalProjectionRecord(projection); err != nil {
			return err
		}
	}

	return WithTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM notifications
			WHERE event_id IN (
				SELECT event_id FROM event_deduplication WHERE expires_at <= ?
			) AND event_id NOT IN (SELECT event_id FROM raw_snapshots)
		`, receivedAt); err != nil {
			return fmt.Errorf("expire old notification payloads: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM event_deduplication WHERE expires_at <= ?
		`, receivedAt); err != nil {
			return fmt.Errorf("expire old event deduplication markers: %w", err)
		}

		var duplicate int
		err := tx.QueryRowContext(ctx, `
			SELECT 1 WHERE EXISTS (
				SELECT 1 FROM event_deduplication WHERE event_id = ?
			) OR EXISTS (
				SELECT 1 FROM notifications WHERE event_id = ?
			)
		`, record.EventID, record.EventID).Scan(&duplicate)
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("check notification idempotency: %w", err)
		}

		var registered int
		err = tx.QueryRowContext(ctx, `
			SELECT registered FROM managed_vehicles WHERE provider_vehicle_id = ?
		`, record.VehicleID).Scan(&registered)
		switch {
		case errors.Is(err, sql.ErrNoRows), err == nil && registered != 1:
			// A valid event for an unknown or unregistered vehicle is safely
			// discarded and receives a 2xx acknowledgement to avoid retries.
			return nil
		case err != nil:
			return fmt.Errorf("check notification vehicle registration: %w", err)
		}

		if receivedAt > math.MaxInt64-eventDeduplicationRetentionMillis {
			return errors.New("notification timestamp exceeds event deduplication retention range")
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO event_deduplication (event_id, first_seen_at, expires_at)
			VALUES (?, ?, ?)
		`, record.EventID, receivedAt, receivedAt+eventDeduplicationRetentionMillis); err != nil {
			return fmt.Errorf("persist event deduplication marker: %w", err)
		}

		processingState := record.ProcessingState
		if processingState == "accepted" {
			var currentSequence sql.NullInt64
			err := tx.QueryRowContext(ctx, `
				SELECT sequence FROM raw_snapshots WHERE vehicle_id = ?
			`, record.VehicleID).Scan(&currentSequence)
			switch {
			case err == nil && currentSequence.Valid && uint64(currentSequence.Int64) >= *record.Sequence:
				processingState = "ignored"
			case errors.Is(err, sql.ErrNoRows):
				// The first eligible state event becomes the raw snapshot.
			case err != nil:
				return fmt.Errorf("read current raw snapshot sequence: %w", err)
			}
		}

		var sequence any
		if record.Sequence != nil {
			sequence = int64(*record.Sequence)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO notifications (
				event_id, vehicle_id, sequence, received_at, json_bytes, processing_state
			) VALUES (?, ?, ?, ?, ?, ?)
		`, record.EventID, record.VehicleID, sequence, receivedAt, record.JSONBytes, processingState); err != nil {
			return fmt.Errorf("persist notification event: %w", err)
		}

		if processingState == "accepted" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO raw_snapshots (vehicle_id, event_id, receipt_time, sequence, raw_json)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(vehicle_id) DO UPDATE SET
					event_id = excluded.event_id,
					receipt_time = excluded.receipt_time,
					sequence = excluded.sequence,
					raw_json = excluded.raw_json
				WHERE excluded.sequence > raw_snapshots.sequence
			`, record.VehicleID, record.EventID, receivedAt, int64(*record.Sequence), record.JSONBytes); err != nil {
				return fmt.Errorf("update raw notification snapshot: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE managed_vehicles SET latest_cached_data_observation_time = CASE
					WHEN latest_cached_data_observation_time IS NULL OR latest_cached_data_observation_time < ?
					THEN ? ELSE latest_cached_data_observation_time END
				WHERE provider_vehicle_id = ? AND registered = 1
			`, receivedAt, receivedAt, record.VehicleID); err != nil {
				return fmt.Errorf("update cached notification observation time: %w", err)
			}
		}
		if record.ProcessingState == "accepted" {
			for _, projection := range record.Projections {
				if _, err := persistSignalProjection(ctx, tx, record.VehicleID, projection); err != nil {
					return err
				}
			}
		}
		if record.ProcessingState == "provider_error" {
			if err := updateProviderFailure(ctx, tx, record.VehicleID, record.JSONBytes, receivedAt); err != nil {
				return err
			}
		}
		return nil
	})
}

// CleanupVehicleData atomically removes a vehicle's cached values and stored
// webhook payloads, retaining independent event-ID deduplication markers.
func CleanupVehicleData(ctx context.Context, db *sql.DB, vehicleID string) error {
	if ctx == nil || db == nil || !validNotificationIdentifier(vehicleID) {
		return errors.New("vehicle cleanup requires a context, database, and valid vehicle ID")
	}
	attemptedAt := time.Now().UTC().UnixMilli()
	return WithTx(ctx, db, func(tx *sql.Tx) error {
		var registered int
		var cleanupState string
		if err := tx.QueryRowContext(ctx, `
			SELECT registered, cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = ?
		`, vehicleID).Scan(&registered, &cleanupState); err != nil {
			return fmt.Errorf("read vehicle cleanup state: %w", err)
		}
		if registered != 0 {
			return errors.New("cannot clean up a registered vehicle")
		}
		if cleanupState != "pending" && cleanupState != "failed" {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM raw_snapshots WHERE vehicle_id = ?`, vehicleID); err != nil {
			return fmt.Errorf("delete raw vehicle snapshot: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM signal_projections WHERE vehicle_id = ?`, vehicleID); err != nil {
			return fmt.Errorf("delete vehicle signal projections: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM notifications WHERE vehicle_id = ?`, vehicleID); err != nil {
			return fmt.Errorf("delete stored vehicle notifications: %w", err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE managed_vehicles
			SET latest_cached_data_observation_time = NULL,
			    cleanup_state = 'none',
			    cleanup_failure = NULL,
			    cleanup_attempted_at = ?
			WHERE provider_vehicle_id = ? AND registered = 0
		`, attemptedAt, vehicleID)
		if err != nil {
			return fmt.Errorf("complete vehicle cleanup: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("check completed vehicle cleanup: %w", err)
		}
		if affected != 1 {
			return fmt.Errorf("complete vehicle cleanup affected %d rows", affected)
		}
		return nil
	})
}

// MarkVehicleCleanupFailed records a sanitized outcome separately from a
// failed cleanup transaction, so the durable unregister transition survives.
func MarkVehicleCleanupFailed(ctx context.Context, db *sql.DB, vehicleID string) error {
	if ctx == nil || db == nil || !validNotificationIdentifier(vehicleID) {
		return errors.New("vehicle cleanup failure requires a context, database, and valid vehicle ID")
	}
	result, err := db.ExecContext(ctx, `
		UPDATE managed_vehicles
		SET cleanup_state = 'failed',
		    cleanup_failure = 'storage_unavailable',
		    cleanup_attempted_at = ?
		WHERE provider_vehicle_id = ? AND registered = 0
		  AND cleanup_state IN ('pending', 'failed')
	`, time.Now().UTC().UnixMilli(), vehicleID)
	if err != nil {
		return fmt.Errorf("record sanitized vehicle cleanup failure: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check recorded vehicle cleanup failure: %w", err)
	}
	if affected != 1 {
		return fmt.Errorf("record vehicle cleanup failure affected %d rows", affected)
	}
	return nil
}

func validateSignalProjectionRecord(projection SignalProjectionRecord) error {
	if !validNotificationIdentifier(projection.SignalCode) || len(projection.SignalCode) > 256 {
		return errors.New("signal projection has an invalid code")
	}
	if projection.Source != "webhook" && projection.Source != "startup_refresh" {
		return errors.New("signal projection has an invalid source")
	}
	if projection.Error != "" {
		switch projection.Error {
		case "provider_unavailable", "provider_invalid_data", "invalid_signature",
			"storage_unavailable", "authentication_failed", "rate_limited", "unknown":
		default:
			return errors.New("signal projection has an invalid sanitized error")
		}
	}
	if projection.ValidatedValue == nil {
		if projection.Error == "" {
			return errors.New("signal projection must contain a value or sanitized error")
		}
	} else {
		if !json.Valid(projection.ValidatedValue) {
			return errors.New("signal projection has an invalid JSON value")
		}
		var value any
		decoder := json.NewDecoder(strings.NewReader(string(projection.ValidatedValue)))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return errors.New("signal projection has an invalid JSON value")
		}
		switch value.(type) {
		case json.Number, string, bool:
		default:
			return errors.New("signal projection value must be a JSON scalar")
		}
	}
	if len(projection.Unit) > 32 || !utf8.ValidString(projection.Unit) {
		return errors.New("signal projection unit is invalid")
	}
	for _, character := range projection.Unit {
		if unicode.IsControl(character) {
			return errors.New("signal projection unit contains a control character")
		}
	}
	if _, err := notificationMillis(projection.BrokerObservedTime); err != nil {
		return err
	}
	if projection.ProviderRetrievalTime != nil {
		if _, err := notificationMillis(*projection.ProviderRetrievalTime); err != nil {
			return err
		}
	}
	return nil
}

func persistSignalProjection(ctx context.Context, tx *sql.Tx, vehicleID string, projection SignalProjectionRecord) (bool, error) {
	brokerObserved, err := notificationMillis(projection.BrokerObservedTime)
	if err != nil {
		return false, err
	}
	var providerRetrieved any
	if projection.ProviderRetrievalTime != nil {
		value, err := notificationMillis(*projection.ProviderRetrievalTime)
		if err != nil {
			return false, err
		}
		providerRetrieved = value
	}
	var validatedValue any
	if projection.ValidatedValue != nil {
		validatedValue = string(projection.ValidatedValue)
	}
	var sanitizedError any
	if projection.Error != "" {
		sanitizedError = projection.Error
	}
	var result sql.Result
	var execErr error
	if projection.Error != "" {
		result, execErr = tx.ExecContext(ctx, `
			INSERT INTO signal_projections (
				vehicle_id, signal_code, validated_value, unit, provider_retrieval_time,
				broker_observed_time, source, error
			) VALUES (?, ?, NULL, ?, ?, ?, ?, ?)
			ON CONFLICT(vehicle_id, signal_code) DO UPDATE SET
				error = excluded.error
			WHERE signal_projections.validated_value IS NULL OR
			      COALESCE(excluded.provider_retrieval_time, excluded.broker_observed_time) >
			      COALESCE(signal_projections.provider_retrieval_time, signal_projections.broker_observed_time)
		`, vehicleID, projection.SignalCode, projection.Unit, providerRetrieved, brokerObserved, projection.Source, sanitizedError)
	} else {
		result, execErr = tx.ExecContext(ctx, `
			INSERT INTO signal_projections (
				vehicle_id, signal_code, validated_value, unit, provider_retrieval_time,
				broker_observed_time, source, error
			) VALUES (?, ?, ?, ?, ?, ?, ?, NULL)
			ON CONFLICT(vehicle_id, signal_code) DO UPDATE SET
				validated_value = excluded.validated_value,
				unit = excluded.unit,
				provider_retrieval_time = excluded.provider_retrieval_time,
				broker_observed_time = excluded.broker_observed_time,
				source = excluded.source,
				error = NULL
			WHERE signal_projections.validated_value IS NULL OR
			      COALESCE(excluded.provider_retrieval_time, excluded.broker_observed_time) >
			      COALESCE(signal_projections.provider_retrieval_time, signal_projections.broker_observed_time)
		`, vehicleID, projection.SignalCode, validatedValue, projection.Unit, providerRetrieved, brokerObserved, projection.Source)
	}
	if execErr != nil {
		return false, fmt.Errorf("persist signal projection: %w", execErr)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check persisted signal projection: %w", err)
	}
	return affected > 0, nil
}

func updateProviderFailure(ctx context.Context, tx *sql.Tx, vehicleID string, rawJSON []byte, occurredAt int64) error {
	var event struct {
		Data struct {
			Errors []struct {
				State string `json:"state"`
			} `json:"errors"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawJSON, &event); err != nil {
		return errors.New("provider-error notification is malformed")
	}
	hasActiveError := false
	for _, item := range event.Data.Errors {
		if item.State != "ERROR" && item.State != "RESOLVED" {
			return errors.New("provider-error notification contains an invalid state")
		}
		if item.State == "ERROR" {
			hasActiveError = true
		}
	}
	scope := VehicleFailureScope(vehicleID)
	if !hasActiveError {
		if _, err := tx.ExecContext(ctx, `DELETE FROM failure_states WHERE scope = ?`, scope); err != nil {
			return fmt.Errorf("clear resolved provider failure: %w", err)
		}
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO failure_states (scope, sanitized_category, occurred_at, retry_at)
		VALUES (?, 'provider_unavailable', ?, NULL)
		ON CONFLICT(scope) DO UPDATE SET
			sanitized_category = excluded.sanitized_category,
			occurred_at = excluded.occurred_at,
			retry_at = excluded.retry_at
	`, scope, occurredAt); err != nil {
		return fmt.Errorf("persist sanitized provider failure: %w", err)
	}
	return nil
}

// VehicleFailureScope returns the bounded failure key used by webhook and
// startup-refresh failures for the same vehicle.
func VehicleFailureScope(vehicleID string) string {
	scope := "vehicle:" + vehicleID
	if len(scope) > 120 {
		digest := sha256.Sum256([]byte(vehicleID))
		scope = "vehicle:sha256:" + hex.EncodeToString(digest[:])
	}
	return scope
}

func notificationMillis(value time.Time) (int64, error) {
	if value.IsZero() || value.Before(time.Unix(0, 0)) {
		return 0, errors.New("notification receipt time must be at or after the Unix epoch")
	}
	seconds := value.Unix()
	milliseconds := int64(value.Nanosecond() / int(time.Millisecond))
	if seconds > math.MaxInt64/1000 ||
		(seconds == math.MaxInt64/1000 && milliseconds > math.MaxInt64%1000) {
		return 0, errors.New("notification receipt time is outside the supported range")
	}
	return seconds*1000 + milliseconds, nil
}

func validNotificationIdentifier(value string) bool {
	if value == "" || len(value) > 256 || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}
