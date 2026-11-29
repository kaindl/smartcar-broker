package integration_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/clientapi"
	"smartcar-broker/internal/ingress"
	"smartcar-broker/internal/operator"
	"smartcar-broker/internal/smartcar"
	"smartcar-broker/internal/startup"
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

type diagnosticSecretResolver struct{}

func (diagnosticSecretResolver) ResolveSecret(context.Context, broker.SecretReference) ([]byte, error) {
	return []byte("secret-sentinel"), nil
}

type diagnosticTransport struct{}

func (diagnosticTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusUnauthorized,
		Body:       io.NopCloser(strings.NewReader("secret-sentinel")),
		Header:     make(http.Header),
	}, nil
}

func TestConnectFailureShowsSafeVerboseProviderDiagnostics(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		t.Run(strconv.FormatBool(verbose), func(t *testing.T) {
			ctx := context.Background()
			db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "broker.db"))
			defer db.Close()
			password := []byte("integration operator password")
			if err := operator.InitializePassword(ctx, db, password, password, operator.ConsolePeer{}, integrationConsoleAuthorizer{}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			login, err := operator.Login(ctx, db, password, now)
			if err != nil {
				t.Fatal(err)
			}
			appRef, _ := broker.ParseSecretReference("file:/app")
			secretRef, _ := broker.ParseSecretReference("file:/secret")
			managementRef, _ := broker.ParseSecretReference("file:/management")
			redirect, _ := broker.ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
			var messages []string
			config := smartcar.Config{
				HTTPClient: &http.Client{Transport: diagnosticTransport{}}, Secrets: diagnosticSecretResolver{},
				ApplicationIDReference: appRef, ClientSecretReference: secretRef,
			}
			if verbose {
				config.DebugLog = func(message string) { messages = append(messages, message) }
			}
			provider, err := smartcar.NewClient(config)
			if err != nil {
				t.Fatal(err)
			}
			connect, err := broker.NewConnectService(broker.ConnectConfig{
				DB: db, Provider: provider, ApplicationIDReference: appRef, ClientSecretReference: secretRef,
				ManagementTokenReference: managementRef, RedirectURI: redirect, Now: func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			ui := operator.NewUIRoutes(operator.UIConfig{DB: db, Connect: connect, Vehicles: provider, Now: func() time.Time { return now }})
			startRequest := httptest.NewRequest(http.MethodPost, "/ui/connect", strings.NewReader(url.Values{"csrf": {login.CSRFToken}}.Encode()))
			startRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			startRequest.AddCookie(&http.Cookie{Name: "broker_session", Value: login.SessionID})
			start := httptest.NewRecorder()
			ui.ServeHTTP(start, startRequest)
			location, err := url.Parse(start.Header().Get("Location"))
			if err != nil || start.Code != http.StatusSeeOther || location.Query().Get("state") == "" {
				t.Fatalf("connect start failed: status=%d error=%v", start.Code, err)
			}
			callback := httptest.NewRequest(http.MethodGet, "/ui/connect/callback?state="+url.QueryEscape(location.Query().Get("state"))+"&user_id=secret-sentinel", nil)
			callback.AddCookie(&http.Cookie{Name: "broker_session", Value: login.SessionID})
			result := httptest.NewRecorder()
			ui.ServeHTTP(result, callback)
			connection, err := broker.GetConnection(ctx, db)
			if err != nil || result.Code != http.StatusSeeOther || result.Header().Get("Location") != "/ui?connection=error" ||
				connection.LastError != broker.FailureProviderUnavailable {
				t.Fatalf("Connect outcome changed: status=%d connection=%+v error=%v", result.Code, connection, err)
			}
			output := strings.Join(messages, "\n")
			if strings.Contains(output, "secret-sentinel") || strings.Contains(output, "authentication failed with HTTP status 401") != verbose {
				t.Fatalf("unsafe or unexpected diagnostic output: %q", output)
			}
		})
	}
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

func TestFakeProviderOnboardingRestartAndRevocation(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "acceptance.db")
	db := openWebhookIntegrationDB(t, path)
	password := []byte("integration operator password")
	if err := operator.InitializePassword(ctx, db, password, password, operator.ConsolePeer{}, integrationConsoleAuthorizer{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	login, err := operator.Login(ctx, db, password, now)
	if err != nil {
		t.Fatal(err)
	}
	vehicleID, err := broker.ParseVehicleID("vehicle-integration")
	if err != nil {
		t.Fatal(err)
	}
	provider := integrationConnectProvider{vehicles: []smartcar.Vehicle{{
		ID: vehicleID, Make: "Fixture", Model: "Fixture", Year: 2024, PowertrainType: "BEV", Mode: "simulated",
	}}}
	appRef, _ := broker.ParseSecretReference("file:/app")
	clientRef, _ := broker.ParseSecretReference("file:/secret")
	managementRef, _ := broker.ParseSecretReference("file:/management")
	redirect, _ := broker.ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
	connect, err := broker.NewConnectService(broker.ConnectConfig{
		DB: db, Provider: provider, ApplicationIDReference: appRef, ClientSecretReference: clientRef,
		ManagementTokenReference: managementRef, RedirectURI: redirect, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	ui := operator.NewUIRoutes(operator.UIConfig{DB: db, Connect: connect, Vehicles: provider, Now: func() time.Time { return now }})
	uiRequest := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		if form == nil {
			form = url.Values{}
		}
		if method == http.MethodPost {
			form.Set("csrf", login.CSRFToken)
		}
		request := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(&http.Cookie{Name: "broker_session", Value: login.SessionID})
		response := httptest.NewRecorder()
		ui.ServeHTTP(response, request)
		return response
	}
	start := uiRequest(http.MethodPost, "/ui/connect", nil)
	if start.Code != http.StatusSeeOther {
		t.Fatalf("connect start returned %d", start.Code)
	}
	location, err := url.Parse(start.Header().Get("Location"))
	if err != nil || location.Query().Get("state") == "" {
		t.Fatalf("connect redirect missing state: %v", err)
	}
	callback := "/ui/connect/callback?state=" + url.QueryEscape(location.Query().Get("state")) + "&user_id=provider-user-integration"
	if response := uiRequest(http.MethodGet, callback, nil); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/ui?connection=active" {
		t.Fatalf("connect callback did not activate connection: %d", response.Code)
	}
	if response := uiRequest(http.MethodPost, "/ui/vehicles/register", url.Values{"vehicleId": {vehicleID.String()}}); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/ui?vehicle=registered" {
		t.Fatalf("registration failed: %d", response.Code)
	}
	if response := uiRequest(http.MethodPost, "/ui/settings", url.Values{"freshnessSeconds": {"600"}}); response.Code != http.StatusSeeOther {
		t.Fatalf("settings update failed: %d", response.Code)
	}
	created := uiRequest(http.MethodPost, "/ui/tokens/create", url.Values{"label": {"acceptance"}})
	secret := regexp.MustCompile(`scb_[A-Za-z0-9_-]+`).FindString(created.Body.String())
	if created.Code != http.StatusOK || secret == "" {
		t.Fatal("token creation failed")
	}
	webhook := ingress.NewWebhookHandler(ingress.WebhookConfig{
		ManagementToken: integrationManagementToken, Store: ingress.SQLiteNotificationStore{DB: db},
		Now: func() time.Time { return now },
	})
	verify := `{"eventId":"verify-acceptance","eventType":"VERIFY","data":{"challenge":"acceptance-challenge"},"meta":{"version":"4.0","webhookId":"webhook-acceptance","deliveryId":"delivery-acceptance","deliveredAt":"2026-11-26T12:00:00Z"}}`
	verified := sendIntegrationWebhook(webhook, verify)
	var challenge struct {
		Challenge string `json:"challenge"`
	}
	mac := hmac.New(sha256.New, []byte(integrationManagementToken))
	_, _ = mac.Write([]byte("acceptance-challenge"))
	if err := json.Unmarshal(verified.Body.Bytes(), &challenge); verified.Code != http.StatusOK || err != nil || challenge.Challenge != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("signed verification failed: status=%d error=%v", verified.Code, err)
	}
	invalidWebhook := httptest.NewRequest(http.MethodPost, "/webhooks/smartcar", strings.NewReader(verify))
	invalidWebhook.Header.Set("SC-Signature", "invalid")
	invalidResponse := httptest.NewRecorder()
	webhook.ServeHTTP(invalidResponse, invalidWebhook)
	if invalidResponse.Code != http.StatusUnauthorized {
		t.Fatalf("invalid signature returned %d", invalidResponse.Code)
	}
	if response := sendIntegrationWebhook(webhook, integrationEvent("acceptance-event", 1, "preserved")); response.Code != http.StatusOK {
		t.Fatalf("webhook failed: %d", response.Code)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(601 * time.Second)
	db = openWebhookIntegrationDB(t, path)
	settings, err := broker.GetStartupRefreshConfiguration(ctx, db)
	if err != nil || settings.FreshnessThresholdSeconds != 600 {
		t.Fatalf("settings did not survive restart: %v", err)
	}
	refresh := &startupIntegrationProvider{fetch: func(_ context.Context, id string) ([]broker.SignalProjection, error) {
		return []broker.SignalProjection{integrationStartupProjection(t, id, "80", now, now)}, nil
	}}
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: refresh, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(ctx); err != nil || len(refresh.calls) != 1 {
		t.Fatalf("startup refresh failed or ran unexpectedly: calls=%d, error=%v", len(refresh.calls), err)
	}
	api := clientapi.NewRoutes(db, func() time.Time { return now })
	get := func(path, token string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		return response
	}
	raw := get("/api/v1/vehicles/vehicle-integration/raw", secret)
	var snapshot struct {
		Payload struct {
			EventID string `json:"eventId"`
			Data    struct {
				Unknown struct {
					Value string `json:"value"`
				} `json:"unknown"`
			} `json:"data"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw.Body.Bytes(), &snapshot); raw.Code != http.StatusOK || err != nil || snapshot.Payload.EventID != "acceptance-event" || snapshot.Payload.Data.Unknown.Value != "preserved" {
		t.Fatalf("cached raw data did not survive restart: status=%d error=%v", raw.Code, err)
	}
	evcc := get("/api/v1/vehicles/vehicle-integration/evcc", secret)
	if evcc.Code != http.StatusOK || !strings.Contains(evcc.Body.String(), `"source":"startup_refresh"`) || len(refresh.calls) != 1 {
		t.Fatal("startup projection missing or cached read triggered a refresh")
	}
	now = now.Add(time.Hour)
	if response := get("/api/v1/vehicles/vehicle-integration/raw", secret); response.Code != http.StatusOK || len(refresh.calls) != 1 {
		t.Fatal("elapsed time or a cached read triggered a provider refresh")
	}
	for _, invalid := range []string{"", "invalid"} {
		if response := get("/api/v1/vehicles/vehicle-integration/raw", invalid); response.Code != http.StatusUnauthorized {
			t.Fatalf("missing or invalid token returned %d", response.Code)
		}
	}
	tokens, err := broker.ListAppTokens(ctx, db)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("token did not survive restart: %v", err)
	}
	ui = operator.NewUIRoutes(operator.UIConfig{DB: db, Vehicles: provider, Now: func() time.Time { return now }})
	bearerOnly := httptest.NewRequest(http.MethodGet, "/ui", nil)
	bearerOnly.Header.Set("Authorization", "Bearer "+secret)
	bearerResponse := httptest.NewRecorder()
	ui.ServeHTTP(bearerResponse, bearerOnly)
	if bearerResponse.Code != http.StatusUnauthorized {
		t.Fatalf("app token authenticated operator UI: %d", bearerResponse.Code)
	}
	if response := uiRequest(http.MethodPost, "/ui/vehicles/unregister", url.Values{"vehicleId": {vehicleID.String()}}); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/ui?vehicle=unregistered" {
		t.Fatalf("unregistration failed: %d", response.Code)
	}
	if response := get("/api/v1/vehicles/vehicle-integration/raw", secret); response.Code != http.StatusNotFound {
		t.Fatalf("unregistered vehicle remained visible: %d", response.Code)
	}
	if response := uiRequest(http.MethodPost, "/ui/tokens/revoke", url.Values{"tokenId": {tokens[0].ID}}); response.Code != http.StatusSeeOther {
		t.Fatalf("revocation returned %d", response.Code)
	}
	if response := get("/api/v1/vehicles/vehicle-integration/raw", secret); response.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token returned %d", response.Code)
	}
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

func TestUnregisterDeletesPayloadCacheAndRetainsDeduplicationMarker(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "unregister-deletes-cache.db")
	db := openWebhookIntegrationDB(t, path)
	initializeRegisteredIntegrationVehicle(t, db)
	eventID := "event-retained-after-unregister"
	if response := sendIntegrationWebhook(handlerWithDB(db), integrationEvent(eventID, 1, "cleanup-me")); response.Code != http.StatusOK {
		t.Fatalf("webhook delivery returned %d: %s", response.Code, response.Body.String())
	}

	vehicleID, err := broker.ParseVehicleID("vehicle-integration")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.UnregisterVehicle(ctx, db, vehicleID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"notifications", "raw_snapshots", "signal_projections"} {
		var count int
		query := "SELECT count(*) FROM " + table + " WHERE vehicle_id = ?"
		if err := db.QueryRowContext(ctx, query, vehicleID.String()).Scan(&count); err != nil {
			t.Fatalf("count %s after unregister: %v", table, err)
		}
		if count != 0 {
			t.Errorf("%s retained %d records after successful unregister", table, count)
		}
	}
	var markerCount int
	if err := db.QueryRowContext(ctx, `
		SELECT count(*) FROM event_deduplication WHERE event_id = ?
	`, eventID).Scan(&markerCount); err != nil {
		t.Fatalf("read retained event marker: %v", err)
	}
	if markerCount != 1 {
		t.Fatalf("deduplication markers after unregister = %d, want 1", markerCount)
	}

	var registered int
	var cleanupState string
	if err := db.QueryRowContext(ctx, `
		SELECT registered, cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, vehicleID.String()).Scan(&registered, &cleanupState); err != nil {
		t.Fatal(err)
	}
	if registered != 0 || cleanupState != "none" {
		t.Fatalf("successful cleanup state = registered %d cleanup %q, want 0/none", registered, cleanupState)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openWebhookIntegrationDB(t, path)
	if err := db.QueryRowContext(ctx, `
		SELECT count(*) FROM event_deduplication WHERE event_id = ?
	`, eventID).Scan(&markerCount); err != nil || markerCount != 1 {
		t.Fatalf("deduplication marker after restart = %d, error %v; want 1", markerCount, err)
	}
	if err := db.QueryRowContext(ctx, `
		SELECT count(*) FROM notifications WHERE vehicle_id = ?
	`, vehicleID.String()).Scan(&markerCount); err != nil || markerCount != 0 {
		t.Fatalf("payload count after restart = %d, error %v; want 0", markerCount, err)
	}
}

type cleanupRetryProvider struct {
	listCalls  int
	fetchCalls int
}

func (p *cleanupRetryProvider) ListVehicles(context.Context, string) ([]smartcar.Vehicle, error) {
	p.listCalls++
	return nil, nil
}

func (p *cleanupRetryProvider) FetchSignals(context.Context, string, string) ([]broker.SignalProjection, error) {
	p.fetchCalls++
	return nil, errors.New("cleanup must not request vehicle signals")
}

func TestCleanupRetryThroughUIReportsFailureAndSuccessWithoutPolling(t *testing.T) {
	ctx := context.Background()
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "ui-cleanup-retry.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	vehicleID, _ := broker.ParseVehicleID("vehicle-integration")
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
	if _, err := broker.UnregisterVehicle(ctx, db, vehicleID); err == nil {
		t.Fatal("expected injected cleanup failure")
	}

	password := []byte("integration operator password")
	if err := operator.InitializePassword(ctx, db, password, password, operator.ConsolePeer{}, integrationConsoleAuthorizer{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	login, err := operator.Login(ctx, db, password, now)
	if err != nil {
		t.Fatal(err)
	}
	provider := &cleanupRetryProvider{}
	ui := operator.NewUIRoutes(operator.UIConfig{DB: db, Vehicles: provider, Now: func() time.Time { return now }})
	postCleanup := func() *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"csrf": {login.CSRFToken}, "vehicleId": {vehicleID.String()}}
		request := httptest.NewRequest(http.MethodPost, "/ui/vehicles/cleanup", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(&http.Cookie{Name: "broker_session", Value: login.SessionID})
		response := httptest.NewRecorder()
		ui.ServeHTTP(response, request)
		return response
	}
	failed := postCleanup()
	if failed.Code != http.StatusSeeOther || failed.Header().Get("Location") != "/ui?vehicle=cleanup-failed" {
		t.Fatalf("failed cleanup outcome = %d, %q", failed.Code, failed.Header().Get("Location"))
	}
	var registered int
	var state string
	if err := db.QueryRowContext(ctx, `
		SELECT registered, cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, vehicleID.String()).Scan(&registered, &state); err != nil {
		t.Fatal(err)
	}
	if registered != 0 || state != "failed" {
		t.Fatalf("failed cleanup state = registered %d, cleanup %q; want 0/failed", registered, state)
	}
	dashboard := httptest.NewRequest(http.MethodGet, "/ui", nil)
	dashboard.AddCookie(&http.Cookie{Name: "broker_session", Value: login.SessionID})
	dashboardResponse := httptest.NewRecorder()
	ui.ServeHTTP(dashboardResponse, dashboard)
	for _, expected := range []string{"failed", "storage_unavailable", "Retry cleanup"} {
		if !strings.Contains(dashboardResponse.Body.String(), expected) {
			t.Errorf("cleanup dashboard omitted %q: %s", expected, dashboardResponse.Body.String())
		}
	}
	provider.listCalls = 0

	if _, err := db.ExecContext(ctx, `DROP TRIGGER reject_cleanup_projection`); err != nil {
		t.Fatal(err)
	}
	succeeded := postCleanup()
	if succeeded.Code != http.StatusSeeOther || succeeded.Header().Get("Location") != "/ui?vehicle=cleanup-complete" {
		t.Fatalf("successful cleanup outcome = %d, %q", succeeded.Code, succeeded.Header().Get("Location"))
	}
	if err := db.QueryRowContext(ctx, `
		SELECT registered, cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, vehicleID.String()).Scan(&registered, &state); err != nil {
		t.Fatal(err)
	}
	if registered != 0 || state != "none" {
		t.Fatalf("successful cleanup re-registered or retained state: registered %d, cleanup %q", registered, state)
	}
	if provider.fetchCalls != 0 || provider.listCalls != 0 {
		t.Fatalf("cleanup called provider APIs: telemetry=%d metadata=%d", provider.fetchCalls, provider.listCalls)
	}
}

func TestStartupRetriesFailedCleanupBeforeAnyVehiclePolling(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "startup-cleanup-retry.db")
	db := openWebhookIntegrationDB(t, path)
	initializeRegisteredIntegrationVehicle(t, db)
	vehicleID, _ := broker.ParseVehicleID("vehicle-integration")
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
	if _, err := broker.UnregisterVehicle(ctx, db, vehicleID); err == nil {
		t.Fatal("expected injected cleanup failure")
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER reject_cleanup_projection`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openWebhookIntegrationDB(t, path)
	provider := &cleanupRetryProvider{}
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: provider})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(ctx); err != nil {
		t.Fatalf("startup cleanup retry failed: %v", err)
	}
	var registered int
	var state string
	if err := db.QueryRowContext(ctx, `
		SELECT registered, cleanup_state FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, vehicleID.String()).Scan(&registered, &state); err != nil {
		t.Fatal(err)
	}
	if registered != 0 || state != "none" {
		t.Fatalf("startup cleanup result = registered %d, cleanup %q; want 0/none", registered, state)
	}
	var remaining int
	if err := db.QueryRowContext(ctx, `
		SELECT count(*) FROM signal_projections WHERE vehicle_id = ?
	`, vehicleID.String()).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("startup left %d cached projections, error %v", remaining, err)
	}
	if provider.fetchCalls != 0 {
		t.Fatalf("startup cleanup fetched telemetry %d times", provider.fetchCalls)
	}
}
