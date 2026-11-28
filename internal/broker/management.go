package broker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"smartcar-broker/internal/storage"
)

// SaveConnection persists the singleton provider connection after validating
// all values that may have crossed a process or network boundary.
func SaveConnection(ctx context.Context, db *sql.DB, connection Connection) error {
	if err := validateConnection(connection); err != nil {
		return err
	}

	var lastError any
	var lastErrorTime any
	if connection.LastError != "" {
		lastError = string(connection.LastError)
		millis, err := unixMillis(*connection.LastErrorTime)
		if err != nil {
			return fmt.Errorf("invalid connection failure time: %w", err)
		}
		lastErrorTime = millis
	}

	providerUserID := nullableValue(connection.ProviderUserID.String())
	applicationIDReference := nullableValue(connection.ApplicationIDReference.String())
	clientSecretReference := nullableValue(connection.ClientSecretReference.String())
	managementTokenReference := nullableValue(connection.ManagementTokenReference.String())
	redirectURI := nullableValue(connection.RedirectURI.String())

	return storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO connections (
				id, state, provider_user_id, last_error, last_error_time,
				application_id_reference, client_secret_reference,
				management_token_reference, redirect_uri
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				state = excluded.state,
				provider_user_id = excluded.provider_user_id,
				last_error = excluded.last_error,
				last_error_time = excluded.last_error_time,
				application_id_reference = excluded.application_id_reference,
				client_secret_reference = excluded.client_secret_reference,
				management_token_reference = excluded.management_token_reference,
				redirect_uri = excluded.redirect_uri
		`,
			connection.ID.String(),
			string(connection.State),
			providerUserID,
			lastError,
			lastErrorTime,
			applicationIDReference,
			clientSecretReference,
			managementTokenReference,
			redirectURI,
		)
		if err != nil {
			return fmt.Errorf("save provider connection: %w", err)
		}
		return nil
	})
}

// GetConnection returns the persisted singleton provider connection.
func GetConnection(ctx context.Context, db *sql.DB) (Connection, error) {
	if ctx == nil || db == nil {
		return Connection{}, errors.New("connection lookup requires a context and database")
	}
	var (
		id                       string
		state                    string
		providerUserID           sql.NullString
		lastError                sql.NullString
		lastErrorTime            sql.NullInt64
		applicationIDReference   sql.NullString
		clientSecretReference    sql.NullString
		managementTokenReference sql.NullString
		redirectURI              sql.NullString
	)
	err := db.QueryRowContext(ctx, `
		SELECT id, state, provider_user_id, last_error, last_error_time,
		       application_id_reference, client_secret_reference,
		       management_token_reference, redirect_uri
		FROM connections WHERE id = 'primary'
	`).Scan(
		&id,
		&state,
		&providerUserID,
		&lastError,
		&lastErrorTime,
		&applicationIDReference,
		&clientSecretReference,
		&managementTokenReference,
		&redirectURI,
	)
	if err != nil {
		return Connection{}, fmt.Errorf("load provider connection: %w", err)
	}

	connectionID, err := ParseConnectionID(id)
	if err != nil {
		return Connection{}, err
	}
	connectionState := ConnectionState(state)
	if !connectionState.Valid() {
		return Connection{}, errors.New("stored connection has an invalid state")
	}

	connection := Connection{ID: connectionID, State: connectionState}
	if providerUserID.Valid {
		connection.ProviderUserID, err = ParseProviderUserID(providerUserID.String)
		if err != nil {
			return Connection{}, err
		}
	}
	if lastError.Valid {
		connection.LastError, err = ParseFailureCategory(lastError.String)
		if err != nil {
			return Connection{}, err
		}
	}
	if lastErrorTime.Valid {
		value := time.UnixMilli(lastErrorTime.Int64).UTC()
		connection.LastErrorTime = &value
	}
	if applicationIDReference.Valid {
		connection.ApplicationIDReference, err = ParseSecretReference(applicationIDReference.String)
		if err != nil {
			return Connection{}, err
		}
	}
	if clientSecretReference.Valid {
		connection.ClientSecretReference, err = ParseSecretReference(clientSecretReference.String)
		if err != nil {
			return Connection{}, err
		}
	}
	if managementTokenReference.Valid {
		connection.ManagementTokenReference, err = ParseSecretReference(managementTokenReference.String)
		if err != nil {
			return Connection{}, err
		}
	}
	if redirectURI.Valid {
		connection.RedirectURI, err = ParseRedirectURI(redirectURI.String)
		if err != nil {
			return Connection{}, err
		}
	}
	if err := validateConnection(connection); err != nil {
		return Connection{}, fmt.Errorf("validate stored provider connection: %w", err)
	}
	return connection, nil
}

// RegisterVehicle marks a vehicle managed and increments its generation only
// when moving from unregistered to registered. The associated connection must
// already be active; provider metadata discovery is performed by its caller.
func RegisterVehicle(ctx context.Context, db *sql.DB, connectionID ConnectionID, vehicleID VehicleID) (ManagedVehicle, error) {
	if connectionID.IsZero() || vehicleID.IsZero() {
		return ManagedVehicle{}, errors.New("connection and vehicle IDs are required")
	}
	if _, err := ParseConnectionID(connectionID.String()); err != nil {
		return ManagedVehicle{}, err
	}
	if _, err := ParseVehicleID(vehicleID.String()); err != nil {
		return ManagedVehicle{}, err
	}

	var result ManagedVehicle
	err := storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		var connectionState string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM connections WHERE id = ?`, connectionID.String()).Scan(&connectionState); err != nil {
			return fmt.Errorf("load provider connection for registration: %w", err)
		}
		if ConnectionState(connectionState) != ConnectionActive {
			return errors.New("vehicle registration requires an active provider connection")
		}

		var registered bool
		var generation int64
		var cleanupState string
		err := tx.QueryRowContext(ctx, `
			SELECT registered, registration_generation, cleanup_state
			FROM managed_vehicles WHERE provider_vehicle_id = ?
		`, vehicleID.String()).Scan(&registered, &generation, &cleanupState)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, `
				INSERT INTO managed_vehicles (
					provider_vehicle_id, connection_id, registered, registration_generation
				) VALUES (?, ?, 1, 1)
			`, vehicleID.String(), connectionID.String())
			if err != nil {
				return fmt.Errorf("create managed vehicle: %w", err)
			}
		case err != nil:
			return fmt.Errorf("load managed vehicle: %w", err)
		case !registered:
			if cleanupState != string(VehicleCleanupNone) {
				return errors.New("vehicle registration is blocked until pending cleanup succeeds")
			}
			if generation == math.MaxInt64 {
				return errors.New("vehicle registration generation exhausted")
			}
			_, err = tx.ExecContext(ctx, `
				UPDATE managed_vehicles
				SET connection_id = ?, registered = 1, registration_generation = registration_generation + 1
				WHERE provider_vehicle_id = ? AND registered = 0
			`, connectionID.String(), vehicleID.String())
			if err != nil {
				return fmt.Errorf("register managed vehicle: %w", err)
			}
		}

		result, err = scanManagedVehicle(tx.QueryRowContext(ctx, `
			SELECT provider_vehicle_id, connection_id, registered,
			       registration_generation, latest_cached_data_observation_time,
			       cleanup_state, cleanup_failure, cleanup_attempted_at
			FROM managed_vehicles WHERE provider_vehicle_id = ?
		`, vehicleID.String()))
		if err != nil {
			return fmt.Errorf("read registered vehicle: %w", err)
		}
		return nil
	})
	if err != nil {
		return ManagedVehicle{}, err
	}
	return result, nil
}

// UnregisterVehicle durably hides a vehicle before removing cached data and
// stored webhook payloads. Event deduplication markers are intentionally kept.
func UnregisterVehicle(ctx context.Context, db *sql.DB, vehicleID VehicleID) (ManagedVehicle, error) {
	if vehicleID.IsZero() {
		return ManagedVehicle{}, errors.New("vehicle ID is required")
	}
	if _, err := ParseVehicleID(vehicleID.String()); err != nil {
		return ManagedVehicle{}, err
	}

	var result ManagedVehicle
	err := storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		var registered bool
		var generation int64
		var cleanupState string
		err := tx.QueryRowContext(ctx, `
			SELECT registered, registration_generation, cleanup_state
			FROM managed_vehicles WHERE provider_vehicle_id = ?
		`, vehicleID.String()).Scan(&registered, &generation, &cleanupState)
		if err != nil {
			return fmt.Errorf("load managed vehicle for unregister: %w", err)
		}
		if registered {
			if generation == math.MaxInt64 {
				return errors.New("vehicle registration generation exhausted")
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE managed_vehicles
				SET registered = 0, registration_generation = registration_generation + 1,
				    cleanup_state = 'pending', cleanup_failure = NULL
				WHERE provider_vehicle_id = ? AND registered = 1
			`, vehicleID.String()); err != nil {
				return fmt.Errorf("unregister managed vehicle: %w", err)
			}
		}
		result, err = scanManagedVehicle(tx.QueryRowContext(ctx, `
			SELECT provider_vehicle_id, connection_id, registered,
			       registration_generation, latest_cached_data_observation_time,
			       cleanup_state, cleanup_failure, cleanup_attempted_at
			FROM managed_vehicles WHERE provider_vehicle_id = ?
		`, vehicleID.String()))
		if err != nil {
			return fmt.Errorf("read unregistered vehicle: %w", err)
		}
		return nil
	})
	if err != nil {
		return ManagedVehicle{}, err
	}
	if result.Registered || result.CleanupState == VehicleCleanupNone {
		return result, nil
	}
	return runVehicleCleanup(ctx, db, vehicleID)
}

// RetryVehicleCleanup retries deletion for a durable, unregistered vehicle.
// It never changes registration state or contacts the provider.
func RetryVehicleCleanup(ctx context.Context, db *sql.DB, vehicleID VehicleID) (ManagedVehicle, error) {
	if vehicleID.IsZero() {
		return ManagedVehicle{}, errors.New("vehicle ID is required")
	}
	if _, err := ParseVehicleID(vehicleID.String()); err != nil {
		return ManagedVehicle{}, err
	}
	vehicle, err := getManagedVehicle(ctx, db, vehicleID)
	if err != nil {
		return ManagedVehicle{}, err
	}
	if vehicle.Registered {
		return ManagedVehicle{}, errors.New("cannot clean up a registered vehicle")
	}
	if vehicle.CleanupState == VehicleCleanupNone {
		return vehicle, nil
	}
	return runVehicleCleanup(ctx, db, vehicleID)
}

// ListVehiclesRequiringCleanup returns unregistered vehicles with durable
// pending or failed cleanup state for startup/operator retry.
func ListVehiclesRequiringCleanup(ctx context.Context, db *sql.DB) ([]ManagedVehicle, error) {
	if ctx == nil || db == nil {
		return nil, errors.New("vehicle cleanup listing requires a context and database")
	}
	rows, err := db.QueryContext(ctx, `
		SELECT provider_vehicle_id, connection_id, registered,
		       registration_generation, latest_cached_data_observation_time,
		       cleanup_state, cleanup_failure, cleanup_attempted_at
		FROM managed_vehicles
		WHERE registered = 0 AND cleanup_state IN ('pending', 'failed')
		ORDER BY provider_vehicle_id
	`)
	if err != nil {
		return nil, fmt.Errorf("list vehicles requiring cleanup: %w", err)
	}
	defer rows.Close()
	vehicles := make([]ManagedVehicle, 0)
	for rows.Next() {
		vehicle, err := scanManagedVehicle(rows)
		if err != nil {
			return nil, fmt.Errorf("decode vehicle requiring cleanup: %w", err)
		}
		vehicles = append(vehicles, vehicle)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate vehicles requiring cleanup: %w", err)
	}
	return vehicles, nil
}

func runVehicleCleanup(ctx context.Context, db *sql.DB, vehicleID VehicleID) (ManagedVehicle, error) {
	if err := storage.CleanupVehicleData(ctx, db, vehicleID.String()); err != nil {
		if markErr := storage.MarkVehicleCleanupFailed(ctx, db, vehicleID.String()); markErr != nil {
			err = errors.Join(err, fmt.Errorf("record cleanup outcome: %w", markErr))
		}
		vehicle, loadErr := getManagedVehicle(ctx, db, vehicleID)
		if loadErr != nil {
			return ManagedVehicle{}, errors.Join(err, loadErr)
		}
		return vehicle, err
	}
	return getManagedVehicle(ctx, db, vehicleID)
}

func getManagedVehicle(ctx context.Context, db *sql.DB, vehicleID VehicleID) (ManagedVehicle, error) {
	if ctx == nil || db == nil {
		return ManagedVehicle{}, errors.New("vehicle lookup requires a context and database")
	}
	vehicle, err := scanManagedVehicle(db.QueryRowContext(ctx, `
		SELECT provider_vehicle_id, connection_id, registered,
		       registration_generation, latest_cached_data_observation_time,
		       cleanup_state, cleanup_failure, cleanup_attempted_at
		FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, vehicleID.String()))
	if err != nil {
		return ManagedVehicle{}, fmt.Errorf("load managed vehicle: %w", err)
	}
	return vehicle, nil
}

// ListRegisteredVehicles returns only vehicles currently eligible for client
// reads and startup initialization.
func ListRegisteredVehicles(ctx context.Context, db *sql.DB) ([]ManagedVehicle, error) {
	if ctx == nil || db == nil {
		return nil, errors.New("vehicle listing requires a context and database")
	}
	rows, err := db.QueryContext(ctx, `
		SELECT provider_vehicle_id, connection_id, registered,
		       registration_generation, latest_cached_data_observation_time,
		       cleanup_state, cleanup_failure, cleanup_attempted_at
		FROM managed_vehicles WHERE registered = 1
		ORDER BY provider_vehicle_id
	`)
	if err != nil {
		return nil, fmt.Errorf("list registered vehicles: %w", err)
	}
	defer rows.Close()

	vehicles := make([]ManagedVehicle, 0)
	for rows.Next() {
		vehicle, err := scanManagedVehicle(rows)
		if err != nil {
			return nil, fmt.Errorf("decode managed vehicle: %w", err)
		}
		vehicles = append(vehicles, vehicle)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registered vehicles: %w", err)
	}
	return vehicles, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanManagedVehicle(row rowScanner) (ManagedVehicle, error) {
	var (
		rawVehicleID    string
		rawConnectionID string
		registered      bool
		generation      int64
		observedAt      sql.NullInt64
		cleanupState    string
		cleanupFailure  sql.NullString
		cleanupAt       sql.NullInt64
	)
	if err := row.Scan(
		&rawVehicleID, &rawConnectionID, &registered, &generation, &observedAt,
		&cleanupState, &cleanupFailure, &cleanupAt,
	); err != nil {
		return ManagedVehicle{}, err
	}
	vehicleID, err := ParseVehicleID(rawVehicleID)
	if err != nil {
		return ManagedVehicle{}, err
	}
	connectionID, err := ParseConnectionID(rawConnectionID)
	if err != nil {
		return ManagedVehicle{}, err
	}
	if generation < 0 {
		return ManagedVehicle{}, errors.New("stored registration generation is negative")
	}
	cleanup := VehicleCleanupState(cleanupState)
	if cleanup != VehicleCleanupNone && cleanup != VehicleCleanupPending && cleanup != VehicleCleanupFailed {
		return ManagedVehicle{}, errors.New("stored vehicle cleanup state is invalid")
	}
	result := ManagedVehicle{
		ProviderVehicleID:      vehicleID,
		ConnectionID:           connectionID,
		Registered:             registered,
		RegistrationGeneration: uint64(generation),
		CleanupState:           cleanup,
	}
	if cleanupFailure.Valid {
		category, err := ParseFailureCategory(cleanupFailure.String)
		if err != nil {
			return ManagedVehicle{}, fmt.Errorf("stored cleanup failure is invalid: %w", err)
		}
		result.CleanupFailure = category
	}
	if observedAt.Valid {
		value := time.UnixMilli(observedAt.Int64).UTC()
		result.LatestCachedDataObservationTime = &value
	}
	if cleanupAt.Valid {
		value := time.UnixMilli(cleanupAt.Int64).UTC()
		result.CleanupAttemptedAt = &value
	}
	return result, nil
}

func validateConnection(connection Connection) error {
	if connection.ID.IsZero() || connection.ID.String() != primaryConnectionID {
		return errors.New("invalid provider connection ID")
	}
	if !connection.State.Valid() {
		return errors.New("invalid provider connection state")
	}
	if !connection.ProviderUserID.IsZero() {
		if _, err := ParseProviderUserID(connection.ProviderUserID.String()); err != nil {
			return err
		}
	}
	if connection.State == ConnectionActive {
		if connection.ProviderUserID.IsZero() {
			return errors.New("active connection requires a provider user ID")
		}
		if connection.ApplicationIDReference.IsZero() ||
			connection.ClientSecretReference.IsZero() ||
			connection.ManagementTokenReference.IsZero() ||
			connection.RedirectURI.IsZero() {
			return errors.New("active connection requires protected credential references and a redirect URI")
		}
	}
	if !connection.ApplicationIDReference.IsZero() {
		if _, err := ParseSecretReference(connection.ApplicationIDReference.String()); err != nil {
			return err
		}
	}
	if !connection.ClientSecretReference.IsZero() {
		if _, err := ParseSecretReference(connection.ClientSecretReference.String()); err != nil {
			return err
		}
	}
	if !connection.ManagementTokenReference.IsZero() {
		if _, err := ParseSecretReference(connection.ManagementTokenReference.String()); err != nil {
			return err
		}
	}
	if !connection.RedirectURI.IsZero() {
		if _, err := ParseRedirectURI(connection.RedirectURI.String()); err != nil {
			return err
		}
	}
	if connection.LastError == "" {
		if connection.LastErrorTime != nil {
			return errors.New("connection error time requires a sanitized error category")
		}
	} else {
		if _, err := ParseFailureCategory(string(connection.LastError)); err != nil {
			return err
		}
		if connection.LastErrorTime == nil {
			return errors.New("connection error category requires an error time")
		}
		if _, err := unixMillis(*connection.LastErrorTime); err != nil {
			return err
		}
	}
	return nil
}

func unixMillis(value time.Time) (int64, error) {
	if value.IsZero() || value.Before(time.Unix(0, 0)) {
		return 0, errors.New("timestamp must be a non-zero UTC instant at or after the Unix epoch")
	}
	return value.UTC().UnixMilli(), nil
}

func nullableValue(value string) any {
	if value == "" {
		return nil
	}
	return value
}
