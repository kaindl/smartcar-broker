package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
}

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
	}
	if err := json.Unmarshal(record.JSONBytes, &event); err != nil || event.EventID != record.EventID {
		return errors.New("notification body does not match its event ID")
	}
	switch record.ProcessingState {
	case "accepted":
		if event.EventType != "VEHICLE_STATE" || record.Sequence == nil || *record.Sequence > math.MaxInt64 {
			return errors.New("accepted notification has invalid event type or sequence")
		}
	case "provider_error":
		if event.EventType != "VEHICLE_ERROR" || record.Sequence != nil {
			return errors.New("provider-error notification has invalid event type or sequence")
		}
	}

	return WithTx(ctx, db, func(tx *sql.Tx) error {
		var duplicate int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM notifications WHERE event_id = ?`, record.EventID).Scan(&duplicate)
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
				UPDATE managed_vehicles SET latest_cached_data_observation_time = ?
				WHERE provider_vehicle_id = ? AND registered = 1
			`, receivedAt, record.VehicleID); err != nil {
				return fmt.Errorf("update cached notification observation time: %w", err)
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
	scope := "vehicle:" + vehicleID
	if len(scope) > 120 {
		digest := sha256.Sum256([]byte(vehicleID))
		scope = "vehicle:sha256:" + hex.EncodeToString(digest[:])
	}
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
