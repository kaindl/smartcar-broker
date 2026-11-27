package contract_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"smartcar-broker/internal/clientapi"
	"smartcar-broker/internal/operator"
)

func TestOpenAPIDeclaresAllHTTPRouteResponses(t *testing.T) {
	document, err := os.ReadFile(filepath.Join("..", "..", "specs", "001-smartcar-broker", "contracts", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	spec := string(document)
	routes := []struct {
		path, method, operation, security string
		statuses                          []string
	}{
		{"/webhooks/smartcar", "post", "smartcarWebhook", "", []string{"200", "400", "401", "413", "503"}},
		{"/api/v1/vehicles", "get", "listManagedVehicles", "appToken", []string{"200", "401", "503"}},
		{"/api/v1/vehicles/{vehicleId}/raw", "get", "getRawNotification", "appToken", []string{"200", "401", "404", "503"}},
		{"/api/v1/vehicles/{vehicleId}/evcc", "get", "getEvccProjection", "appToken", []string{"200", "401", "404", "503"}},
		{"/ui", "get", "operatorDashboard", "operatorSession", []string{"200", "401", "503"}},
		{"/ui/login", "get", "loginPage", "", []string{"200", "503"}},
		{"/ui/login", "post", "login", "", []string{"303", "400", "401", "403", "429", "503"}},
		{"/ui/logout", "post", "logout", "operatorSession", []string{"303", "400", "401", "403", "503"}},
		{"/ui/connect", "post", "startConnect", "operatorSession", []string{"303", "400", "401", "403", "503"}},
		{"/ui/connect/callback", "get", "connectCallback", "operatorSession", []string{"303", "400", "401", "503"}},
		{"/ui/vehicles/register", "post", "registerVehicle", "operatorSession", []string{"303", "400", "401", "403", "503"}},
		{"/ui/vehicles/unregister", "post", "unregisterVehicle", "operatorSession", []string{"303", "400", "401", "403", "503"}},
		{"/ui/tokens/create", "post", "createToken", "operatorSession", []string{"200", "400", "401", "403", "503"}},
		{"/ui/tokens/revoke", "post", "revokeToken", "operatorSession", []string{"303", "400", "401", "403", "404", "503"}},
		{"/ui/settings", "post", "updateSettings", "operatorSession", []string{"303", "400", "401", "403", "503"}},
	}
	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			pathMarker := "\n  " + route.path + ":\n"
			start := strings.Index(spec, pathMarker)
			if start < 0 {
				t.Fatal("path missing from OpenAPI")
			}
			pathSection := spec[start+len(pathMarker):]
			if end := strings.Index(pathSection, "\n  /"); end >= 0 {
				pathSection = pathSection[:end]
			}
			methodMarker := "\n    " + route.method + ":\n"
			pathSection = "\n" + pathSection
			start = strings.Index(pathSection, methodMarker)
			if start < 0 {
				t.Fatal("method missing from OpenAPI")
			}
			operation := pathSection[start+len(methodMarker):]
			for _, next := range []string{"\n    get:\n", "\n    post:\n", "\ncomponents:\n"} {
				if end := strings.Index(operation, next); end >= 0 {
					operation = operation[:end]
				}
			}
			if !strings.Contains(operation, "operationId: "+route.operation+"\n") {
				t.Errorf("missing operationId %s", route.operation)
			}
			if route.security != "" && !strings.Contains(operation, "security: [{"+route.security+": []}]") {
				t.Errorf("missing %s security", route.security)
			}
			for _, status := range route.statuses {
				if !strings.Contains(operation, "\n        '"+status+"':") {
					t.Errorf("missing response %s", status)
				}
			}
		})
	}
}

func TestHTTPErrorResponsesUsePlainText(t *testing.T) {
	ui := operator.NewUIRoutes(operator.UIConfig{})
	api := clientapi.NewRoutes(nil, nil)
	webhook := webhookTestHandler(&contractWebhookStore{}, 128)
	cases := []struct {
		name    string
		handler http.Handler
		request *http.Request
		status  int
	}{
		{"webhook invalid signature", webhook, httptest.NewRequest(http.MethodPost, "/webhooks/smartcar", nil), http.StatusUnauthorized},
		{"webhook malformed", webhook, signedWebhookRequest(http.MethodPost, "{", webhookTestSecret), http.StatusBadRequest},
		{"API unauthorized", api, httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil), http.StatusUnauthorized},
		{"UI unavailable", ui, httptest.NewRequest(http.MethodGet, "/ui", nil), http.StatusServiceUnavailable},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			tt.handler.ServeHTTP(response, tt.request)
			if response.Code != tt.status || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain") || response.Body.Len() == 0 {
				t.Fatalf("error response status/content = %d/%q", response.Code, response.Header().Get("Content-Type"))
			}
		})
	}
}

func TestOpenAPIClientRoutesDeclareBearerSecurityAndErrors(t *testing.T) {
	path := filepath.Join("..", "..", "specs", "001-smartcar-broker", "contracts", "openapi.yaml")
	document, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	spec := string(document)
	routes := []struct {
		path      string
		operation string
		errors    []string
	}{
		{"/api/v1/vehicles:", "listManagedVehicles", []string{"'401'", "'503'"}},
		{"/api/v1/vehicles/{vehicleId}/raw:", "getRawNotification", []string{"'401'", "'404'", "'503'"}},
		{"/api/v1/vehicles/{vehicleId}/evcc:", "getEvccProjection", []string{"'401'", "'404'", "'503'"}},
	}
	for _, route := range routes {
		start := strings.Index(spec, route.path)
		if start < 0 {
			t.Errorf("OpenAPI path %s is missing", route.path)
			continue
		}
		end := strings.Index(spec[start+len(route.path):], "\n  /")
		if end < 0 {
			end = len(spec)
		} else {
			end += start + len(route.path)
		}
		section := spec[start:end]
		if !strings.Contains(section, "operationId: "+route.operation) {
			t.Errorf("%s does not declare operation %s", route.path, route.operation)
		}
		if !strings.Contains(section, "security: [{appToken: []}]") {
			t.Errorf("%s is missing app-token bearer security", route.path)
		}
		for _, status := range route.errors {
			if !strings.Contains(section, status+":") {
				t.Errorf("%s is missing response %s", route.path, status)
			}
		}
	}
	if !strings.Contains(spec, "appToken: {type: http, scheme: bearer}") {
		t.Error("OpenAPI does not define HTTP bearer application-token authentication")
	}
	if !strings.Contains(spec, "enum: [available, no_data]") {
		t.Error("OpenAPI observation status does not distinguish available from no-data")
	}
}
