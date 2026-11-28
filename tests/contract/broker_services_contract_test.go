package contract_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	domain "smartcar-broker/internal/broker"
	"smartcar-broker/internal/storage"
)

func openBrokerContractStore(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open broker contract store: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close broker contract store: %v", err)
		}
	})
	return db
}

func activeConnection(t *testing.T) domain.Connection {
	t.Helper()
	connectionID, err := domain.ParseConnectionID("primary")
	if err != nil {
		t.Fatal(err)
	}
	userID, err := domain.ParseProviderUserID("provider-user-1")
	if err != nil {
		t.Fatal(err)
	}
	appRef, err := domain.ParseSecretReference("file:/run/credentials/smartcar-app-id")
	if err != nil {
		t.Fatal(err)
	}
	clientRef, err := domain.ParseSecretReference("file:/run/credentials/smartcar-client-secret")
	if err != nil {
		t.Fatal(err)
	}
	managementRef, err := domain.ParseSecretReference("file:/run/credentials/smartcar-management-token")
	if err != nil {
		t.Fatal(err)
	}
	redirectURI, err := domain.ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
	if err != nil {
		t.Fatal(err)
	}
	return domain.Connection{
		ID:                       connectionID,
		State:                    domain.ConnectionActive,
		ProviderUserID:           userID,
		ApplicationIDReference:   appRef,
		ClientSecretReference:    clientRef,
		ManagementTokenReference: managementRef,
		RedirectURI:              redirectURI,
	}
}

func TestConnectionAndVehicleRegistrationGeneration(t *testing.T) {
	ctx := context.Background()
	db := openBrokerContractStore(t, filepath.Join(t.TempDir(), "management.db"))
	connection := activeConnection(t)
	if err := domain.SaveConnection(ctx, db, connection); err != nil {
		t.Fatalf("save active connection: %v", err)
	}
	gotConnection, err := domain.GetConnection(ctx, db)
	if err != nil {
		t.Fatalf("get connection: %v", err)
	}
	if gotConnection.State != domain.ConnectionActive || gotConnection.ProviderUserID.String() != "provider-user-1" {
		t.Fatalf("connection state not persisted: %+v", gotConnection)
	}

	vehicleID, err := domain.ParseVehicleID("vehicle-1")
	if err != nil {
		t.Fatal(err)
	}
	registered, err := domain.RegisterVehicle(ctx, db, connection.ID, vehicleID)
	if err != nil {
		t.Fatalf("register vehicle: %v", err)
	}
	if !registered.Registered || registered.RegistrationGeneration != 1 {
		t.Fatalf("initial registration = %+v, want registered generation 1", registered)
	}

	if _, err := domain.UnregisterVehicle(ctx, db, vehicleID); err != nil {
		t.Fatalf("unregister vehicle: %v", err)
	}
	vehicles, err := domain.ListRegisteredVehicles(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(vehicles) != 0 {
		t.Fatalf("unregistered vehicle remained visible: %+v", vehicles)
	}

	reregistered, err := domain.RegisterVehicle(ctx, db, connection.ID, vehicleID)
	if err != nil {
		t.Fatalf("re-register vehicle: %v", err)
	}
	if !reregistered.Registered || reregistered.RegistrationGeneration != 3 {
		t.Fatalf("re-registration = %+v, want generation 3", reregistered)
	}
}

func TestUnregisterDurablyCleansCacheAndAllowsReregistration(t *testing.T) {
	ctx := context.Background()
	db := openBrokerContractStore(t, filepath.Join(t.TempDir(), "unregister-cleanup.db"))
	connection := activeConnection(t)
	if err := domain.SaveConnection(ctx, db, connection); err != nil {
		t.Fatal(err)
	}
	vehicleID, err := domain.ParseVehicleID("vehicle-cleanup")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := domain.RegisterVehicle(ctx, db, connection.ID, vehicleID); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.UnregisterVehicle(ctx, db, vehicleID); err != nil {
		t.Fatal(err)
	}

	var registered int
	var cleanupState string
	if err := db.QueryRowContext(ctx, `
		SELECT registered, cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, vehicleID.String()).Scan(&registered, &cleanupState); err != nil {
		t.Fatalf("read durable unregister state: %v", err)
	}
	if registered != 0 || cleanupState != "none" {
		t.Fatalf("unregister state = registered %d, cleanup %q; want unregistered with successful cleanup", registered, cleanupState)
	}
	if _, err := domain.RegisterVehicle(ctx, db, connection.ID, vehicleID); err != nil {
		t.Fatalf("re-register after successful cleanup: %v", err)
	}
}

func TestUnregisterCleanupFailureRemainsDurableAndBlocksReregistration(t *testing.T) {
	ctx := context.Background()
	db := openBrokerContractStore(t, filepath.Join(t.TempDir(), "unregister-cleanup-failure.db"))
	connection := activeConnection(t)
	if err := domain.SaveConnection(ctx, db, connection); err != nil {
		t.Fatal(err)
	}
	vehicleID, err := domain.ParseVehicleID("vehicle-cleanup-failure")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := domain.RegisterVehicle(ctx, db, connection.ID, vehicleID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO signal_projections (
			vehicle_id, signal_code, validated_value, unit, broker_observed_time, source
		) VALUES (?, 'test-signal', '1', 'unit', 1, 'webhook')
	`, vehicleID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TRIGGER reject_cleanup_projection
		BEFORE DELETE ON signal_projections
		BEGIN SELECT RAISE(ABORT, 'injected cleanup failure'); END
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.UnregisterVehicle(ctx, db, vehicleID); err == nil {
		t.Fatal("unregister reported success after cache cleanup failed")
	}

	var registered int
	var cleanupState string
	if err := db.QueryRowContext(ctx, `
		SELECT registered, cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, vehicleID.String()).Scan(&registered, &cleanupState); err != nil {
		t.Fatalf("read state after cleanup failure: %v", err)
	}
	if registered != 0 || cleanupState != "failed" {
		t.Fatalf("cleanup failure state = registered %d, cleanup %q; want unregistered/failed", registered, cleanupState)
	}
	if _, err := domain.RegisterVehicle(ctx, db, connection.ID, vehicleID); err == nil {
		t.Fatal("vehicle with failed cleanup was re-registered")
	}
}

func TestAppTokenLifecycleReturnsSecretOnlyOnce(t *testing.T) {
	ctx := context.Background()
	db := openBrokerContractStore(t, filepath.Join(t.TempDir(), "tokens.db"))
	label, err := domain.NewAppTokenLabel("evcc integration")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)

	token, secret, err := domain.CreateAppToken(ctx, db, label, now)
	if err != nil {
		t.Fatalf("create app token: %v", err)
	}
	if secret == "" {
		t.Fatal("token creation returned an empty secret")
	}
	if got := sha256.Sum256([]byte(secret)); got != token.SecretHash {
		t.Fatal("persisted token hash does not match the one-time returned secret")
	}
	valid, err := domain.VerifyAppToken(ctx, db, secret)
	if err != nil || !valid {
		t.Fatalf("new token verification = %v, %v; want true", valid, err)
	}

	tokens, err := domain.ListAppTokens(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(tokens)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secret) {
		t.Fatal("token list exposed the one-time secret")
	}
	if len(tokens) != 1 || tokens[0].ID != token.ID.String() || tokens[0].Label != label.String() {
		t.Fatalf("token listing = %+v, want the created token", tokens)
	}

	if err := domain.RevokeAppToken(ctx, db, token.ID, now.Add(time.Minute)); err != nil {
		t.Fatalf("revoke app token: %v", err)
	}
	valid, err = domain.VerifyAppToken(ctx, db, secret)
	if err != nil || valid {
		t.Fatalf("revoked token verification = %v, %v; want false", valid, err)
	}
}

func TestStartupThresholdDefaultsAndPersists(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "settings.db")
	db := openBrokerContractStore(t, path)

	settings, err := domain.GetStartupRefreshConfiguration(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if settings.FreshnessThresholdSeconds != 300 {
		t.Fatalf("default threshold = %d, want 300", settings.FreshnessThresholdSeconds)
	}
	threshold, err := domain.NewFreshnessThresholdSeconds(900)
	if err != nil {
		t.Fatal(err)
	}
	if err := domain.SetStartupRefreshThreshold(ctx, db, threshold); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	settings, err = domain.GetStartupRefreshConfiguration(ctx, reopened)
	if err != nil {
		t.Fatal(err)
	}
	if settings.FreshnessThresholdSeconds != 900 {
		t.Fatalf("persisted threshold = %d, want 900", settings.FreshnessThresholdSeconds)
	}
	if err := domain.SetStartupRefreshThreshold(ctx, reopened, 0); err == nil {
		t.Fatal("zero freshness threshold was accepted")
	}
}

func TestFailureStateStoresOnlySanitizedCategories(t *testing.T) {
	ctx := context.Background()
	db := openBrokerContractStore(t, filepath.Join(t.TempDir(), "failures.db"))
	scope, err := domain.ParseFailureScope("provider")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)

	unsafe := domain.FailureState{
		Scope:             scope,
		SanitizedCategory: domain.FailureCategory("provider token=do-not-store"),
		OccurredAt:        now,
	}
	if err := domain.RecordFailure(ctx, db, unsafe); err == nil {
		t.Fatal("arbitrary provider error text was accepted as a sanitized category")
	}

	safe := domain.FailureState{
		Scope:             scope,
		SanitizedCategory: domain.FailureProviderUnavailable,
		OccurredAt:        now,
	}
	if err := domain.RecordFailure(ctx, db, safe); err != nil {
		t.Fatalf("record sanitized failure: %v", err)
	}
	got, err := domain.GetFailure(ctx, db, scope)
	if err != nil {
		t.Fatal(err)
	}
	if got.SanitizedCategory != domain.FailureProviderUnavailable || !got.OccurredAt.Equal(now) {
		t.Fatalf("failure state = %+v", got)
	}
}
