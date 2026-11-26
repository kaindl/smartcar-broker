package contract_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/operator"
)

type operatorConnectionHTTPContract struct {
	handler http.Handler
	session string
	csrf    string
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

	// This deliberately empty router records the expected pre-implementation
	// failures. T026 replaces it with the composed operator routes.
	return operatorConnectionHTTPContract{handler: http.NewServeMux(), session: session.SessionID, csrf: session.CSRFToken}
}

func (c operatorConnectionHTTPContract) request(method, path, cookie, csrf string, values url.Values) *httptest.ResponseRecorder {
	var body strings.Reader
	if values == nil {
		values = make(url.Values)
	}
	if csrf != "" {
		values.Set("csrf", csrf)
	}
	body = *strings.NewReader(values.Encode())
	request := httptest.NewRequest(method, path, &body)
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
	if replayed.Code != http.StatusSeeOther || strings.Contains(strings.ToLower(replayed.Header().Get("Location")), "connected") {
		t.Fatalf("replayed callback was not safely rejected: status=%d location=%q", replayed.Code, replayed.Header().Get("Location"))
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
