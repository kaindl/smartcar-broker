package contract_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/startup"
	"smartcar-broker/internal/storage"
)

type startupContractProvider struct {
	calls []string
	fetch func(context.Context, string) ([]broker.SignalProjection, error)
}

func (p *startupContractProvider) FetchSignals(ctx context.Context, userID, vehicleID string) ([]broker.SignalProjection, error) {
	p.calls = append(p.calls, vehicleID)
	if userID != "startup-user" {
		return nil, errors.New("incorrect provider user")
	}
	return p.fetch(ctx, vehicleID)
}

func startupContractDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "startup.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(`INSERT INTO connections
		(id,state,provider_user_id,application_id_reference,client_secret_reference,management_token_reference,redirect_uri)
		VALUES ('primary','active','startup-user','file:/app','file:/secret','file:/management','https://broker.example/ui/connect/callback')`)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func addStartupVehicle(t *testing.T, db *sql.DB, id string, registered bool, observed *time.Time) {
	t.Helper()
	var observation any
	if observed != nil {
		observation = observed.UnixMilli()
	}
	_, err := db.Exec(`INSERT INTO managed_vehicles
		(provider_vehicle_id,connection_id,registered,registration_generation,latest_cached_data_observation_time)
		VALUES (?, 'primary', ?, 1, ?)`, id, registered, observation)
	if err != nil {
		t.Fatal(err)
	}
}

func startupTestProjection(t *testing.T, vehicle string, at time.Time) broker.SignalProjection {
	t.Helper()
	id, err := broker.ParseVehicleID(vehicle)
	if err != nil {
		t.Fatal(err)
	}
	code, err := broker.ParseSignalCode("tractionbattery-stateofcharge")
	if err != nil {
		t.Fatal(err)
	}
	value, err := broker.ParseValidatedValue([]byte("50"))
	if err != nil {
		t.Fatal(err)
	}
	return broker.SignalProjection{
		VehicleID: id, SignalCode: code, ValidatedValue: &value, Unit: "percent",
		BrokerObservedTime: at, Source: broker.SignalSourceStartupRefresh,
	}
}

func TestStartupSelectsOnlyUncachedAndStrictlyStaleVehiclesOnce(t *testing.T) {
	db := startupContractDB(t)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	old, equal, recent := now.Add(-301*time.Second), now.Add(-300*time.Second), now.Add(-299*time.Second)
	addStartupVehicle(t, db, "empty", true, nil)
	addStartupVehicle(t, db, "old", true, &old)
	addStartupVehicle(t, db, "equal", true, &equal)
	addStartupVehicle(t, db, "recent", true, &recent)
	addStartupVehicle(t, db, "unregistered", false, nil)
	provider := &startupContractProvider{fetch: func(_ context.Context, id string) ([]broker.SignalProjection, error) {
		return []broker.SignalProjection{startupTestProjection(t, id, now)}, nil
	}}
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: provider, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(provider.calls, []string{"empty", "old"}) {
		t.Fatalf("provider calls = %v, want only empty and old", provider.calls)
	}
	if err := runner.Run(context.Background()); err == nil {
		t.Fatal("runner accepted a second initialization in the same process")
	}
	if len(provider.calls) != 2 {
		t.Fatalf("second invocation made additional provider calls: %v", provider.calls)
	}
}

func TestStartupFailureRetainsCachedObservationAndReportsFailure(t *testing.T) {
	db := startupContractDB(t)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	old := now.Add(-10 * time.Minute)
	addStartupVehicle(t, db, "old", true, &old)
	provider := &startupContractProvider{fetch: func(context.Context, string) ([]broker.SignalProjection, error) {
		return nil, errors.New("private provider error")
	}}
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: provider, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background()); err == nil {
		t.Fatal("startup provider failure was not reported")
	}
	var observed int64
	if err := db.QueryRow(`SELECT latest_cached_data_observation_time FROM managed_vehicles WHERE provider_vehicle_id='old'`).Scan(&observed); err != nil || observed != old.UnixMilli() {
		t.Fatalf("failure changed the cached observation: %d, %v", observed, err)
	}
	var category string
	if err := db.QueryRow(`SELECT sanitized_category FROM failure_states WHERE scope='vehicle:old'`).Scan(&category); err != nil || category != "provider_unavailable" {
		t.Fatalf("provider failure was not recorded safely: %q, %v", category, err)
	}
}

func TestStartupRechecksRegistrationGenerationBeforeCommit(t *testing.T) {
	db := startupContractDB(t)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	addStartupVehicle(t, db, "car", true, nil)
	provider := &startupContractProvider{fetch: func(ctx context.Context, id string) ([]broker.SignalProjection, error) {
		vehicle, _ := broker.ParseVehicleID(id)
		connection, _ := broker.ParseConnectionID("primary")
		if _, err := broker.UnregisterVehicle(ctx, db, vehicle); err != nil {
			return nil, err
		}
		if _, err := broker.RegisterVehicle(ctx, db, connection, vehicle); err != nil {
			return nil, err
		}
		return []broker.SignalProjection{startupTestProjection(t, id, now)}, nil
	}}
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: provider, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM signal_projections WHERE vehicle_id='car'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale registration result was persisted: count=%d, error=%v", count, err)
	}
}

func TestStartupReportsPartialSignalErrorsWithoutDiscardingValidData(t *testing.T) {
	db := startupContractDB(t)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	addStartupVehicle(t, db, "car", true, nil)
	provider := &startupContractProvider{fetch: func(_ context.Context, id string) ([]broker.SignalProjection, error) {
		valid := startupTestProjection(t, id, now)
		code, err := broker.ParseSignalCode("tractionbattery-range")
		if err != nil {
			t.Fatal(err)
		}
		invalid := broker.SignalProjection{
			VehicleID: valid.VehicleID, SignalCode: code, Unit: "km",
			BrokerObservedTime: now, Source: broker.SignalSourceStartupRefresh, Error: broker.FailureProviderInvalidData,
		}
		return []broker.SignalProjection{valid, invalid}, nil
	}}
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: provider, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background()); err == nil {
		t.Fatal("partial signal failure was not reported")
	}
	var value, failure string
	if err := db.QueryRow(`SELECT validated_value FROM signal_projections WHERE vehicle_id='car' AND signal_code='tractionbattery-stateofcharge'`).Scan(&value); err != nil || value != "50" {
		t.Fatalf("valid signal was lost: %q, %v", value, err)
	}
	if err := db.QueryRow(`SELECT sanitized_category FROM failure_states WHERE scope='vehicle:car'`).Scan(&failure); err != nil || failure != "provider_invalid_data" {
		t.Fatalf("partial failure was not recorded: %q, %v", failure, err)
	}
}
