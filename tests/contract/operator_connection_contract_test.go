package contract_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/operator"
	"smartcar-broker/internal/smartcar"
)

type operatorConnectionHTTPContract struct {
	handler http.Handler
	db      *sql.DB
	session string
	csrf    string
}

type operatorContractConnectProvider struct{}

func (operatorContractConnectProvider) BuildConnectURL(_ context.Context, redirect broker.RedirectURI, state string) (string, error) {
	query := url.Values{
		"application_id": {"contract-app"},
		"redirect_uri":   {redirect.String()},
		"response_type":  {"none"},
		"state":          {state},
	}
	return "https://connect.smartcar.com/oauth/authorize?" + query.Encode(), nil
}

func (operatorContractConnectProvider) VerifyConnection(_ context.Context, userID string) error {
	if userID != "provider-user-1" {
		return errors.New("provider did not confirm user")
	}
	return nil
}

func (operatorContractConnectProvider) ListVehicles(context.Context, string) ([]smartcar.Vehicle, error) {
	vehicleID, _ := broker.ParseVehicleID("vehicle-1")
	return []smartcar.Vehicle{{
		ID: vehicleID, Make: "Tesla", Model: "Model 3", Year: 2024,
		PowertrainType: "BEV", Mode: "live",
	}}, nil
}

func newOperatorConnectionHTTPContract(t *testing.T) operatorConnectionHTTPContract {
	t.Helper()
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "operator-connection.db"))
	password := []byte("contract operator password")
	if err := operator.InitializePassword(context.Background(), db, password, password, operator.ConsolePeer{}, contractConsoleAuthorizer{}); err != nil {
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
	connectService, err := broker.NewConnectService(broker.ConnectConfig{
		DB: db, Provider: operatorContractConnectProvider{},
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
		DB: db, Connect: connectService, Vehicles: operatorContractConnectProvider{}, Now: func() time.Time { return now },
	})
	return operatorConnectionHTTPContract{handler: handler, db: db, session: session.SessionID, csrf: session.CSRFToken}
}

func (c operatorConnectionHTTPContract) request(method, path, cookie, csrf string, values url.Values) *httptest.ResponseRecorder {
	if values == nil {
		values = make(url.Values)
	}
	if csrf != "" {
		values.Set("csrf", csrf)
	}
	request := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != "" {
		request.AddCookie(&http.Cookie{Name: "broker_session", Value: cookie})
	}
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, request)
	return response
}

func TestOperatorConnectionAndVehicleFormsRequireAuthenticationAndCSRF(t *testing.T) {
	contract := newOperatorConnectionHTTPContract(t)
	mutations := []string{
		"/ui/connect",
		"/ui/vehicles/register",
		"/ui/vehicles/unregister",
	}
	for _, path := range mutations {
		t.Run("unauthenticated "+path, func(t *testing.T) {
			response := contract.request(http.MethodPost, path, "", "", nil)
			if response.Code != http.StatusUnauthorized {
				t.Errorf("unauthenticated POST %s returned %d, want 401", path, response.Code)
			}
		})
		t.Run("missing CSRF "+path, func(t *testing.T) {
			response := contract.request(http.MethodPost, path, contract.session, "", nil)
			if response.Code != http.StatusForbidden {
				t.Errorf("POST %s without CSRF returned %d, want 403", path, response.Code)
			}
		})
	}

	t.Run("unauthenticated callback", func(t *testing.T) {
		response := contract.request(http.MethodGet, "/ui/connect/callback?state=contract-state", "", "", nil)
		if response.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated callback returned %d, want 401", response.Code)
		}
	})
}

func TestAuthenticatedConnectStartAndCallbackContract(t *testing.T) {
	contract := newOperatorConnectionHTTPContract(t)
	response := contract.request(http.MethodPost, "/ui/connect", contract.session, contract.csrf, nil)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("authenticated Connect start returned %d, want 303: %s", response.Code, response.Body.String())
	}
	location, err := url.Parse(response.Header().Get("Location"))
	if err != nil || location == nil {
		t.Fatalf("Connect start returned invalid redirect: %q", response.Header().Get("Location"))
	}
	state := location.Query().Get("state")
	if state == "" || location.Query().Get("redirect_uri") == "" {
		t.Fatalf("Connect redirect omitted session-bound state or redirect URI: %s", location)
	}

	callback := contract.request(http.MethodGet, "/ui/connect/callback?state="+url.QueryEscape(state)+"&user_id=provider-user-1", contract.session, "", nil)
	if callback.Code != http.StatusSeeOther {
		t.Fatalf("valid callback returned %d, want 303: %s", callback.Code, callback.Body.String())
	}
	replayed := contract.request(http.MethodGet, "/ui/connect/callback?state="+url.QueryEscape(state)+"&user_id=provider-user-1", contract.session, "", nil)
	if replayed.Code != http.StatusBadRequest {
		t.Fatalf("replayed callback was not safely rejected: status=%d location=%q", replayed.Code, replayed.Header().Get("Location"))
	}

	dashboard := contract.request(http.MethodGet, "/ui", contract.session, "", nil)
	if dashboard.Code != http.StatusOK || !strings.Contains(dashboard.Body.String(), "vehicle-1") ||
		!strings.Contains(dashboard.Body.String(), "Register") {
		t.Fatalf("provider discovery was not rendered on the authenticated dashboard: %d %s", dashboard.Code, dashboard.Body.String())
	}
	register := contract.request(http.MethodPost, "/ui/vehicles/register", contract.session, contract.csrf, url.Values{"vehicleId": {"vehicle-1"}})
	if register.Code != http.StatusSeeOther {
		t.Fatalf("provider-connected vehicle registration returned %d: %s", register.Code, register.Body.String())
	}
	managed := contract.request(http.MethodGet, "/ui?vehicle=registered", contract.session, "", nil)
	if !strings.Contains(managed.Body.String(), "Unregister") || !strings.Contains(managed.Body.String(), "Vehicle registered.") {
		t.Fatalf("registration state was not reflected in dashboard: %s", managed.Body.String())
	}
	unregister := contract.request(http.MethodPost, "/ui/vehicles/unregister", contract.session, contract.csrf, url.Values{"vehicleId": {"vehicle-1"}})
	if unregister.Code != http.StatusSeeOther {
		t.Fatalf("vehicle unregister returned %d: %s", unregister.Code, unregister.Body.String())
	}
	if response := contract.request(http.MethodGet, "/ui?vehicle=unregistered", contract.session, "", nil); !strings.Contains(response.Body.String(), "Vehicle unregistered.") {
		t.Fatalf("unregister outcome was not rendered: %s", response.Body.String())
	}
	unconnected := contract.request(http.MethodPost, "/ui/vehicles/register", contract.session, contract.csrf, url.Values{"vehicleId": {"vehicle-other"}})
	if unconnected.Code != http.StatusSeeOther || unconnected.Header().Get("Location") != "/ui?vehicle=error" {
		t.Fatalf("unconnected vehicle registration returned %d, location %q", unconnected.Code, unconnected.Header().Get("Location"))
	}
	failedDashboard := contract.request(http.MethodGet, "/ui?vehicle=error", contract.session, "", nil)
	if !strings.Contains(failedDashboard.Body.String(), "Vehicle management failed: provider_invalid_data") {
		t.Fatalf("unregistered provider vehicle failure was not sanitized: %s", failedDashboard.Body.String())
	}
}

func TestVehicleCleanupRetryRouteRequiresAuthenticationAndCSRF(t *testing.T) {
	contract := newOperatorConnectionHTTPContract(t)
	for _, test := range []struct {
		name   string
		cookie string
		csrf   string
		want   int
	}{
		{name: "unauthenticated", want: http.StatusUnauthorized},
		{name: "missing csrf", cookie: contract.session, want: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := contract.request(
				http.MethodPost, "/ui/vehicles/cleanup", test.cookie, test.csrf,
				url.Values{"vehicleId": {"vehicle-1"}},
			)
			if response.Code != test.want {
				t.Fatalf("cleanup retry returned %d, want %d", response.Code, test.want)
			}
		})
	}
}

func TestOpenAPIConnectionAndVehicleManagementContract(t *testing.T) {
	path := filepath.Join("..", "..", "specs", "001-smartcar-broker", "contracts", "openapi.yaml")
	document, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	spec := string(document)
	for _, expected := range []string{
		"operationId: startConnect",
		"operationId: connectCallback",
		"verify connection with Smartcar before success",
		"provider-discovered vehicles",
		"operationId: registerVehicle",
		"operationId: unregisterVehicle",
	} {
		if !strings.Contains(spec, expected) {
			t.Errorf("OpenAPI connection/vehicle contract is missing %q", expected)
		}
	}
}
