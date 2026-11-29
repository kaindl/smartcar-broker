package smartcar

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"smartcar-broker/internal/broker"
)

type testSecretResolver struct {
	values map[string][]byte
	err    error
}

type failingTransport struct{ err error }

func (t failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, t.err
}

func (r testSecretResolver) ResolveSecret(_ context.Context, reference broker.SecretReference) ([]byte, error) {
	if r.err != nil {
		return nil, r.err
	}
	value, ok := r.values[reference.String()]
	if !ok {
		return nil, errors.New("secret reference not found")
	}
	return append([]byte(nil), value...), nil
}

func testClient(t *testing.T, handler http.Handler) (*Client, *httptest.Server) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	appRef, err := broker.ParseSecretReference("file:/run/credentials/application-id")
	if err != nil {
		t.Fatal(err)
	}
	secretRef, err := broker.ParseSecretReference("file:/run/credentials/client-secret")
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{
		HTTPClient: server.Client(),
		Secrets: testSecretResolver{values: map[string][]byte{
			appRef.String():    []byte("application-id"),
			secretRef.String(): []byte("client-secret-value"),
		}},
		ApplicationIDReference: appRef,
		ClientSecretReference:  secretRef,
	})
	if err != nil {
		t.Fatal(err)
	}
	client.iamEndpoint = server.URL + "/oauth2/token"
	client.vehicleEndpoint = server.URL + "/v3"
	return client, server
}

func TestConnectVerificationDebugDiagnostics(t *testing.T) {
	tests := []struct {
		name, tokenBody, connectionsBody string
		tokenStatus, connectionsStatus   int
		want                             string
	}{
		{"authentication rejected", "secret-sentinel", "", 401, 200, "authentication failed with HTTP status 401"},
		{"invalid token", "secret-sentinel", "", 200, 200, "invalid application token response"},
		{"connections rejected", `{"access_token":"secret-sentinel","token_type":"Bearer","expires_in":3600}`, "secret-sentinel", 200, 403, "API returned HTTP status 403"},
		{"invalid response", `{"access_token":"secret-sentinel","token_type":"Bearer","expires_in":3600}`, "secret-sentinel", 200, 200, "invalid API response"},
		{"invalid pagination", `{"access_token":"secret-sentinel","token_type":"Bearer","expires_in":3600}`, `{"data":[],"meta":{"pageNumber":2,"pageSize":50,"totalCount":0}}`, 200, 200, "invalid connection pagination"},
		{"no active vehicles", `{"access_token":"secret-sentinel","token_type":"Bearer","expires_in":3600}`, `{"data":[],"meta":{"pageNumber":1,"pageSize":50,"totalCount":0}}`, 200, 200, "no active connections"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					w.WriteHeader(tt.tokenStatus)
					_, _ = w.Write([]byte(tt.tokenBody))
					return
				}
				w.WriteHeader(tt.connectionsStatus)
				_, _ = w.Write([]byte(tt.connectionsBody))
			}))
			defer server.Close()
			appRef, _ := broker.ParseSecretReference("file:/app")
			secretRef, _ := broker.ParseSecretReference("file:/secret")
			config := Config{
				HTTPClient: server.Client(),
				Secrets: testSecretResolver{values: map[string][]byte{
					appRef.String(): []byte("secret-sentinel"), secretRef.String(): []byte("secret-sentinel"),
				}},
				ApplicationIDReference: appRef, ClientSecretReference: secretRef,
			}
			var messages []string
			config.DebugLog = func(message string) { messages = append(messages, message) }
			client, err := NewClient(config)
			if err != nil {
				t.Fatal(err)
			}
			client.iamEndpoint = server.URL + "/oauth2/token"
			client.vehicleEndpoint = server.URL + "/v3"
			if err := client.VerifyConnection(context.Background(), "secret-sentinel"); err == nil {
				t.Fatal("expected verification failure")
			}
			output := strings.Join(messages, "\n")
			if !strings.Contains(output, tt.want) || strings.Contains(output, "secret-sentinel") {
				t.Fatalf("unsafe or missing diagnostics: %q", output)
			}
		})
	}
}

func TestConnectVerificationTransportDiagnosticsAreSanitized(t *testing.T) {
	appRef, _ := broker.ParseSecretReference("file:/app")
	secretRef, _ := broker.ParseSecretReference("file:/secret")
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"DNS", &net.DNSError{Err: "secret-sentinel", Name: "secret-sentinel"}, "DNS failure"},
		{"timeout", context.DeadlineExceeded, "timeout"},
		{"TLS", x509.UnknownAuthorityError{}, "TLS failure"},
		{"other", errors.New("secret-sentinel"), "network or TLS failure"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var messages []string
			client, err := NewClient(Config{
				HTTPClient: &http.Client{Transport: failingTransport{err: tt.err}},
				Secrets: testSecretResolver{values: map[string][]byte{
					appRef.String(): []byte("app"), secretRef.String(): []byte("secret"),
				}},
				ApplicationIDReference: appRef,
				ClientSecretReference:  secretRef,
				DebugLog:               func(message string) { messages = append(messages, message) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := client.VerifyConnection(context.Background(), "user"); err == nil {
				t.Fatal("expected transport failure")
			}
			output := strings.Join(messages, "\n")
			if !strings.Contains(output, "authentication request failed ("+tt.want+")") || strings.Contains(output, "secret-sentinel") {
				t.Fatalf("unsafe or missing diagnostics: %q", output)
			}
		})
	}
}

func TestBuildConnectURLUsesOnlyValidatedReferenceAndBrowserState(t *testing.T) {
	appRef, _ := broker.ParseSecretReference("file:/run/credentials/application-id")
	secretRef, _ := broker.ParseSecretReference("file:/run/credentials/client-secret")
	client, err := NewClient(Config{
		Secrets:                testSecretResolver{values: map[string][]byte{appRef.String(): []byte("app-id")}},
		ApplicationIDReference: appRef,
		ClientSecretReference:  secretRef,
	})
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := broker.ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
	if err != nil {
		t.Fatal(err)
	}
	const state = "abcdefghijklmnopqrstuvwxyz0123456789_-"
	connectURL, err := client.BuildConnectURL(context.Background(), redirect, state)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(connectURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if parsed.Scheme != "https" || parsed.Host != "connect.smartcar.com" ||
		query.Get("application_id") != "app-id" ||
		query.Get("redirect_uri") != redirect.String() ||
		query.Get("response_type") != "none" || query.Get("state") != state {
		t.Fatalf("unexpected Smartcar Connect URL: %s", connectURL)
	}
	for _, invalid := range []string{"short", strings.Repeat("x", 257), "state with spaces"} {
		if _, err := client.BuildConnectURL(context.Background(), redirect, invalid); err == nil {
			t.Errorf("invalid state %q was accepted", invalid)
		}
	}
}

func TestListVehiclesUsesClientCredentialsAndValidatesProviderResults(t *testing.T) {
	var mu sync.Mutex
	tokenCalls := 0
	apiCalls := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			mu.Lock()
			tokenCalls++
			mu.Unlock()
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Errorf("unexpected token request: %s %s", r.Method, r.URL)
			}
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse client credentials request: %v", err)
			}
			if r.Form.Get("grant_type") != "client_credentials" ||
				r.Form.Get("client_id") != "application-id" ||
				r.Form.Get("client_secret") != "client-secret-value" {
				t.Errorf("unexpected client credentials form: %v", r.Form)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"access-token","token_type":"Bearer","expires_in":3600}`))
		case "/v3/connections":
			mu.Lock()
			apiCalls++
			mu.Unlock()
			if r.URL.Query().Get("filter[userId]") != "provider-user-1" ||
				r.URL.Query().Get("page[number]") == "" ||
				r.URL.Query().Get("page[size]") != strconv.Itoa(providerPageSize) {
				t.Errorf("unexpected connections query: %s", r.URL.RawQuery)
			}
			if r.Header.Get("Authorization") != "Bearer access-token" {
				t.Error("API request omitted application bearer token")
			}
			response := map[string]any{
				"data": []any{
					testConnectionRecord("vehicle-1", "provider-user-1", "ACTIVE", "Tesla", "Model 3", 2024),
					testConnectionRecord("vehicle-2", "provider-user-1", "DISABLED", "Volvo", "EX30", 2025),
				},
				"meta": map[string]any{"pageNumber": 1, "pageSize": providerPageSize, "totalCount": 2},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(response)
		default:
			http.NotFound(w, r)
		}
	})
	client, _ := testClient(t, handler)
	vehicles, err := client.ListVehicles(context.Background(), "provider-user-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(vehicles) != 1 || vehicles[0].ID.String() != "vehicle-1" ||
		vehicles[0].Make != "Tesla" || vehicles[0].Model != "Model 3" ||
		vehicles[0].Year != 2024 {
		t.Fatalf("unexpected active vehicles: %+v", vehicles)
	}
	if err := client.VerifyConnection(context.Background(), "provider-user-1"); err != nil {
		t.Fatalf("active provider connection was not confirmed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if tokenCalls != 1 || apiCalls != 2 {
		t.Fatalf("token/API requests = %d/%d, want one cached token and two API requests", tokenCalls, apiCalls)
	}
}

func TestListVehiclesRejectsMismatchedUserAndMalformedPages(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
	}{
		{
			name: "unexpected user",
			body: fmt.Sprintf(`{"data":[%s],"meta":{"pageNumber":1,"pageSize":50,"totalCount":1}}`,
				mustJSON(t, testConnectionRecord("vehicle-1", "other-user", "ACTIVE", "Tesla", "Model 3", 2024))),
		},
		{
			name: "invalid vehicle ID",
			body: fmt.Sprintf(`{"data":[%s],"meta":{"pageNumber":1,"pageSize":50,"totalCount":1}}`,
				mustJSON(t, testConnectionRecord(" vehicle-1 ", "provider-user-1", "ACTIVE", "Tesla", "Model 3", 2024))),
		},
		{
			name: "invalid pagination",
			body: `{"data":[],"meta":{"pageNumber":2,"pageSize":50,"totalCount":0}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					_, _ = w.Write([]byte(`{"access_token":"token","token_type":"Bearer","expires_in":3600}`))
					return
				}
				_, _ = w.Write([]byte(test.body))
			})
			client, _ := testClient(t, handler)
			if _, err := client.ListVehicles(context.Background(), "provider-user-1"); err == nil {
				t.Fatal("invalid provider response was accepted")
			}
		})
	}
}

func testConnectionRecord(id, user, status, make, model string, year int) map[string]any {
	return map[string]any{
		"attributes": map[string]any{
			"user":   map[string]any{"id": user},
			"status": map[string]any{"name": status},
			"vehicle": map[string]any{
				"make": make, "model": model, "year": year, "mode": "live", "powertrainType": "BEV",
			},
		},
		"relationships": map[string]any{
			"vehicle": map[string]any{"data": map[string]any{"id": id, "type": "vehicle"}},
		},
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
