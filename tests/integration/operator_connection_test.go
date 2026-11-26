package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/operator"
	"smartcar-broker/internal/smartcar"
)

type integrationConsoleAuthorizer struct {
	err error
}

func (a integrationConsoleAuthorizer) AuthorizeConsole(context.Context, operator.ConsolePeer) error {
	return a.err
}

type integrationConnectProvider struct {
	verifyErr error
	vehicles  []smartcar.Vehicle
	listErr   error
}

func (p integrationConnectProvider) BuildConnectURL(_ context.Context, redirect broker.RedirectURI, state string) (string, error) {
	query := url.Values{
		"application_id": {"integration-app"},
		"redirect_uri":   {redirect.String()},
		"response_type":  {"none"},
		"state":          {state},
	}
	return "https://connect.smartcar.com/oauth/authorize?" + query.Encode(), nil
}

func (p integrationConnectProvider) VerifyConnection(context.Context, string) error {
	return p.verifyErr
}

func (p integrationConnectProvider) ListVehicles(context.Context, string) ([]smartcar.Vehicle, error) {
	return p.vehicles, p.listErr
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
	appRef, _ := broker.ParseSecretReference("file:/run/credentials/app-id")
	clientRef, _ := broker.ParseSecretReference("file:/run/credentials/client-secret")
	managementRef, _ := broker.ParseSecretReference("file:/run/credentials/management-token")
	redirect, _ := broker.ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
	connectNow := now
	provider := integrationConnectProvider{}
	connectService, err := broker.NewConnectService(broker.ConnectConfig{
		DB: db, Provider: provider,
		ApplicationIDReference:   appRef,
		ClientSecretReference:    clientRef,
		ManagementTokenReference: managementRef,
		RedirectURI:              redirect,
		Now:                      func() time.Time { return connectNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := operator.NewUIRoutes(operator.UIConfig{DB: db, Connect: connectService, Now: func() time.Time { return connectNow }})
	sessionCookie := &http.Cookie{Name: "broker_session", Value: session.SessionID}
	requestCallback := func(query string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/ui/connect/callback?"+query, nil)
		request.AddCookie(sessionCookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	startAttempt := func() string {
		t.Helper()
		connectURL, err := connectService.Start(context.Background(), operatorSessionForTest(t, db, session.SessionID, connectNow))
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(connectURL)
		if err != nil {
			t.Fatal(err)
		}
		return parsed.Query().Get("state")
	}

	deniedState := startAttempt()
	denied := requestCallback("state=" + url.QueryEscape(deniedState) + "&error=access_denied&error_description=private+provider+text")
	if denied.Code != http.StatusSeeOther || denied.Header().Get("Location") != "/ui?connection=error" {
		t.Fatalf("provider authorization failure was not sanitized: status=%d location=%q", denied.Code, denied.Header().Get("Location"))
	}
	connection, err := broker.GetConnection(context.Background(), db)
	if err != nil || connection.State != broker.ConnectionError ||
		connection.LastError != broker.FailureAuthenticationFailed {
		t.Fatalf("authorization failure outcome = %+v, %v", connection, err)
	}
	if bad := requestCallback("state=attacker-state&user_id=provider-user-integration"); bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid state returned status %d, want 400", bad.Code)
	}

	expiredState := startAttempt()
	connectNow = connectNow.Add(11 * time.Minute)
	if expired := requestCallback("state=" + url.QueryEscape(expiredState) + "&user_id=provider-user-integration"); expired.Code != http.StatusBadRequest {
		t.Fatalf("expired state returned status %d, want 400", expired.Code)
	}
	connectNow = connectNow.Add(-11 * time.Minute)

	replayedState := startAttempt()
	callbackQuery := "state=" + url.QueryEscape(replayedState) + "&user_id=provider-user-integration"
	if first := requestCallback(callbackQuery); first.Code != http.StatusSeeOther {
		t.Fatalf("first callback returned status %d, want 303", first.Code)
	}
	if replay := requestCallback(callbackQuery); replay.Code != http.StatusBadRequest {
		t.Fatalf("replayed state returned status %d, want 400", replay.Code)
	}
}

func operatorSessionForTest(t *testing.T, db *sql.DB, sessionID string, now time.Time) broker.OperatorSession {
	t.Helper()
	session, err := operator.ValidateSession(context.Background(), db, sessionID, now)
	if err != nil {
		t.Fatal(err)
	}
	return session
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

func TestVehicleRegistrationProviderFailureIsSanitizedAndNotPersistedAsSuccess(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "registration-provider-failure.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	ctx := context.Background()
	password := []byte("integration operator password")
	if err := operator.InitializePassword(ctx, db, password, password, operator.ConsolePeer{}, integrationConsoleAuthorizer{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 0, 10, 0, 0, time.UTC)
	login, err := operator.Login(ctx, db, password, now)
	if err != nil {
		t.Fatal(err)
	}
	provider := integrationConnectProvider{listErr: errors.New("client_secret=private-provider-diagnostic")}
	appRef, _ := broker.ParseSecretReference("file:/run/credentials/app-id")
	clientRef, _ := broker.ParseSecretReference("file:/run/credentials/client-secret")
	managementRef, _ := broker.ParseSecretReference("file:/run/credentials/management-token")
	redirect, _ := broker.ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
	connectService, err := broker.NewConnectService(broker.ConnectConfig{
		DB: db, Provider: provider,
		ApplicationIDReference:   appRef,
		ClientSecretReference:    clientRef,
		ManagementTokenReference: managementRef,
		RedirectURI:              redirect,
		Now:                      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := operator.NewUIRoutes(operator.UIConfig{
		DB: db, Connect: connectService, Vehicles: provider, Now: func() time.Time { return now },
	})
	form := url.Values{"csrf": {login.CSRFToken}, "vehicleId": {"vehicle-not-registered"}}
	request := httptest.NewRequest(http.MethodPost, "/ui/vehicles/register", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "broker_session", Value: login.SessionID})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/ui?vehicle=error" {
		t.Fatalf("provider failure response = %d, location %q", response.Code, response.Header().Get("Location"))
	}
	var registered int
	if err := db.QueryRow(`
		SELECT count(*) FROM managed_vehicles
		WHERE provider_vehicle_id = 'vehicle-not-registered' AND registered = 1
	`).Scan(&registered); err != nil || registered != 0 {
		t.Fatalf("provider failure registered a vehicle: count=%d err=%v", registered, err)
	}
	failureScope, _ := broker.ParseFailureScope("vehicle_discovery")
	failure, err := broker.GetFailure(ctx, db, failureScope)
	if err != nil || failure.SanitizedCategory != broker.FailureProviderUnavailable {
		t.Fatalf("provider failure was not stored as sanitized category: %+v %v", failure, err)
	}
	dashboard := httptest.NewRequest(http.MethodGet, "/ui?vehicle=error", nil)
	dashboard.AddCookie(&http.Cookie{Name: "broker_session", Value: login.SessionID})
	dashboardResponse := httptest.NewRecorder()
	handler.ServeHTTP(dashboardResponse, dashboard)
	if strings.Contains(dashboardResponse.Body.String(), "private-provider-diagnostic") ||
		!strings.Contains(dashboardResponse.Body.String(), "provider_unavailable") ||
		!strings.Contains(dashboardResponse.Body.String(), "Vehicle operation failed") {
		t.Fatalf("dashboard leaked or omitted sanitized provider failure: %s", dashboardResponse.Body.String())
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
