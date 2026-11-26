package broker

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/storage"
)

func openManagementTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "management.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close management test database: %v", err)
		}
	})
	return db
}

func managementConnection(t *testing.T, state ConnectionState) Connection {
	t.Helper()
	id, err := ParseConnectionID("primary")
	if err != nil {
		t.Fatal(err)
	}
	connection := Connection{ID: id, State: state}
	if state == ConnectionActive {
		userID, err := ParseProviderUserID("provider-user")
		if err != nil {
			t.Fatal(err)
		}
		appRef, err := ParseSecretReference("file:/run/credentials/app-id")
		if err != nil {
			t.Fatal(err)
		}
		clientRef, err := ParseSecretReference("file:/run/credentials/client-secret")
		if err != nil {
			t.Fatal(err)
		}
		managementRef, err := ParseSecretReference("file:/run/credentials/management-token")
		if err != nil {
			t.Fatal(err)
		}
		redirect, err := ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
		if err != nil {
			t.Fatal(err)
		}
		connection.ProviderUserID = userID
		connection.ApplicationIDReference = appRef
		connection.ClientSecretReference = clientRef
		connection.ManagementTokenReference = managementRef
		connection.RedirectURI = redirect
	}
	return connection
}

func TestVehicleRegistrationGenerationTransitions(t *testing.T) {
	ctx := context.Background()
	db := openManagementTestDB(t)
	connection := managementConnection(t, ConnectionActive)
	if err := SaveConnection(ctx, db, connection); err != nil {
		t.Fatal(err)
	}
	vehicleID, err := ParseVehicleID("vehicle-1")
	if err != nil {
		t.Fatal(err)
	}

	first, err := RegisterVehicle(ctx, db, connection.ID, vehicleID)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Registered || first.RegistrationGeneration != 1 {
		t.Fatalf("first registration = %+v, want generation 1", first)
	}
	repeated, err := RegisterVehicle(ctx, db, connection.ID, vehicleID)
	if err != nil {
		t.Fatal(err)
	}
	if repeated.RegistrationGeneration != 1 {
		t.Fatalf("idempotent registration changed generation: %+v", repeated)
	}

	visible, err := ListRegisteredVehicles(ctx, db)
	if err != nil || len(visible) != 1 {
		t.Fatalf("registered list = %+v, %v", visible, err)
	}
	unregistered, err := UnregisterVehicle(ctx, db, vehicleID)
	if err != nil {
		t.Fatal(err)
	}
	if unregistered.Registered || unregistered.RegistrationGeneration != 2 {
		t.Fatalf("unregister = %+v, want generation 2 and false", unregistered)
	}
	visible, err = ListRegisteredVehicles(ctx, db)
	if err != nil || len(visible) != 0 {
		t.Fatalf("unregistered list = %+v, %v", visible, err)
	}
	unregistered, err = UnregisterVehicle(ctx, db, vehicleID)
	if err != nil || unregistered.RegistrationGeneration != 2 {
		t.Fatalf("repeated unregister = %+v, %v", unregistered, err)
	}
	registeredAgain, err := RegisterVehicle(ctx, db, connection.ID, vehicleID)
	if err != nil || registeredAgain.RegistrationGeneration != 3 {
		t.Fatalf("re-registration = %+v, %v", registeredAgain, err)
	}
}

func TestVehicleRegistrationRequiresActiveConnection(t *testing.T) {
	ctx := context.Background()
	db := openManagementTestDB(t)
	connection := managementConnection(t, ConnectionIncomplete)
	if err := SaveConnection(ctx, db, connection); err != nil {
		t.Fatal(err)
	}
	vehicleID, err := ParseVehicleID("vehicle-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterVehicle(ctx, db, connection.ID, vehicleID); err == nil {
		t.Fatal("vehicle registered without an active provider connection")
	}
	visible, err := ListRegisteredVehicles(ctx, db)
	if err != nil || len(visible) != 0 {
		t.Fatalf("failed registration changed visible vehicles: %+v, %v", visible, err)
	}
}

func TestConnectionRoundTripValidatesPersistedValues(t *testing.T) {
	ctx := context.Background()
	db := openManagementTestDB(t)
	connection := managementConnection(t, ConnectionActive)
	errorTime := time.Date(2026, 11, 25, 23, 0, 0, 0, time.UTC)
	connection.LastError = FailureProviderUnavailable
	connection.LastErrorTime = &errorTime
	if err := SaveConnection(ctx, db, connection); err != nil {
		t.Fatal(err)
	}

	got, err := GetConnection(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != connection.ID || got.State != connection.State ||
		got.ProviderUserID != connection.ProviderUserID ||
		got.LastError != connection.LastError ||
		got.LastErrorTime == nil || !got.LastErrorTime.Equal(errorTime) {
		t.Fatalf("connection round trip = %+v, want %+v", got, connection)
	}
}

func TestSaveConnectionRejectsInvalidState(t *testing.T) {
	db := openManagementTestDB(t)
	connection := managementConnection(t, ConnectionActive)
	connection.State = ConnectionState("invalid")
	if err := SaveConnection(context.Background(), db, connection); err == nil {
		t.Fatal("invalid connection state accepted")
	}
}
