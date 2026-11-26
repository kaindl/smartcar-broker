package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/operator"
)

type integrationConsoleAuthorizer struct {
	err error
}

func (a integrationConsoleAuthorizer) AuthorizeConsole(context.Context, operator.ConsolePeer) error {
	return a.err
}

func TestConnectCallbackAuthorizationAndStateFailures(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "connect-callback.db"))
	password := []byte("integration operator password")
	if err := operator.InitializePassword(context.Background(), db, password, password, operator.ConsolePeer{}, integrationConsoleAuthorizer{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 0, 10, 0, 0, time.UTC)
	session, err := operator.Login(context.Background(), db, password, now)
	if err != nil {
		t.Fatal(err)
	}

	// T026 replaces the empty router with the Connect callback implementation;
	// these cases capture the required pre-implementation failures.
	handler := http.NewServeMux()
	cases := []struct {
		name       string
		query      string
		wantStatus int
	}{
		{name: "provider authorization denied", query: "state=valid-state&error=access_denied", wantStatus: http.StatusSeeOther},
		{name: "invalid state", query: "state=attacker-state&user_id=provider-user", wantStatus: http.StatusBadRequest},
		{name: "expired state", query: "state=expired-state&user_id=provider-user", wantStatus: http.StatusBadRequest},
		{name: "replayed state", query: "state=consumed-state&user_id=provider-user", wantStatus: http.StatusBadRequest},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/ui/connect/callback?"+test.query, nil)
			request.AddCookie(&http.Cookie{Name: "broker_session", Value: session.SessionID})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Errorf("callback returned %d, want %d", response.Code, test.wantStatus)
			}
			if test.name == "provider authorization denied" && response.Code == http.StatusSeeOther &&
				response.Header().Get("Location") == "" {
				t.Error("authorization failure redirect omitted the sanitized operator status destination")
			}
		})
	}
}

func TestVehicleRegistrationRejectsInactiveConnection(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "registration-failure.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	ctx := context.Background()

	connection, err := broker.GetConnection(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	connection.State = broker.ConnectionIncomplete
	if err := broker.SaveConnection(ctx, db, connection); err != nil {
		t.Fatal(err)
	}
	vehicleID, err := broker.ParseVehicleID("vehicle-not-connected")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.RegisterVehicle(ctx, db, connection.ID, vehicleID); err == nil {
		t.Fatal("vehicle registration succeeded without an active provider connection")
	}
}

func TestUnregisterWinsAgainstNotificationAlreadyInFlight(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "unregister-inflight.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	vehicleID, err := broker.ParseVehicleID("vehicle-integration")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.UnregisterVehicle(context.Background(), db, vehicleID); err != nil {
		t.Fatal(err)
	}

	// This delivery represents a notification received before unregister but
	// processed after it; storage must recheck current registration at commit.
	event := integrationEvent("event-after-unregister", 1, "must-not-become-visible")
	if response := sendIntegrationWebhook(handlerWithDB(db), event); response.Code != http.StatusOK {
		t.Fatalf("in-flight notification returned status %d: %s", response.Code, response.Body.String())
	}
	var notifications int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE event_id = 'event-after-unregister'`).Scan(&notifications); err != nil {
		t.Fatal(err)
	}
	if notifications != 0 {
		t.Fatalf("unregistered in-flight notification was persisted %d times, want zero", notifications)
	}
	var snapshots int
	if err := db.QueryRow(`SELECT count(*) FROM raw_snapshots WHERE vehicle_id = 'vehicle-integration'`).Scan(&snapshots); err != nil {
		t.Fatal(err)
	}
	if snapshots != 0 {
		t.Fatalf("unregistered vehicle has %d visible raw snapshots, want zero", snapshots)
	}
}
