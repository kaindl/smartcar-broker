//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/storage"
)

type startupTestProvider struct {
	calls int
	fetch func(string) ([]broker.SignalProjection, error)
}

func (p *startupTestProvider) FetchSignals(_ context.Context, _, vehicle string) ([]broker.SignalProjection, error) {
	p.calls++
	return p.fetch(vehicle)
}

func TestInitializeStartupReportsProviderFailureAndKeepsCachedData(t *testing.T) {
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "broker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO connections
		(id,state,provider_user_id,application_id_reference,client_secret_reference,management_token_reference,redirect_uri)
		VALUES ('primary','active','user','file:/app','file:/secret','file:/management','https://broker.example/ui/connect/callback')`)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).UnixMilli()
	_, err = db.Exec(`INSERT INTO managed_vehicles
		(provider_vehicle_id,connection_id,registered,registration_generation,latest_cached_data_observation_time)
		VALUES ('vehicle','primary',1,1,?)`, old)
	if err != nil {
		t.Fatal(err)
	}
	provider := &startupTestProvider{fetch: func(string) ([]broker.SignalProjection, error) {
		return nil, errors.New("sensitive provider details")
	}}
	var report bytes.Buffer
	if err := initializeStartup(context.Background(), db, provider, &report); err != nil {
		t.Fatalf("provider failure must not prevent service: %v", err)
	}
	if provider.calls != 1 || report.String() != "startup refresh incomplete; see operator failure status\n" {
		t.Fatalf("unexpected calls or report: %d %q", provider.calls, report.String())
	}
	var observed int64
	var category string
	if err := db.QueryRow(`SELECT latest_cached_data_observation_time FROM managed_vehicles WHERE provider_vehicle_id='vehicle'`).Scan(&observed); err != nil || observed != old {
		t.Fatalf("cached observation changed: %d, %v", observed, err)
	}
	if err := db.QueryRow(`SELECT sanitized_category FROM failure_states WHERE scope='startup_initialization'`).Scan(&category); err != nil || category != "provider_unavailable" {
		t.Fatalf("startup failure not recorded: %q, %v", category, err)
	}
}

func TestInitializeStartupRejectsStorageFailure(t *testing.T) {
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "broker.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	provider := &startupTestProvider{fetch: func(string) ([]broker.SignalProjection, error) {
		t.Fatal("provider called after storage failure")
		return nil, nil
	}}
	var report bytes.Buffer
	if err := initializeStartup(context.Background(), db, provider, &report); err == nil {
		t.Fatal("storage failure must prevent service")
	}
	if report.Len() != 0 {
		t.Fatalf("storage failure reported as a recoverable provider failure: %q", report.String())
	}
}

func TestInitializeStartupFetchesEligibleVehicle(t *testing.T) {
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "broker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO connections
		(id,state,provider_user_id,application_id_reference,client_secret_reference,management_token_reference,redirect_uri)
		VALUES ('primary','active','user','file:/app','file:/secret','file:/management','https://broker.example/ui/connect/callback')`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO managed_vehicles
		(provider_vehicle_id,connection_id,registered,registration_generation)
		VALUES ('vehicle','primary',1,1)`)
	if err != nil {
		t.Fatal(err)
	}
	provider := &startupTestProvider{fetch: func(vehicle string) ([]broker.SignalProjection, error) {
		id, err := broker.ParseVehicleID(vehicle)
		if err != nil {
			return nil, err
		}
		code, err := broker.ParseSignalCode("tractionbattery-stateofcharge")
		if err != nil {
			return nil, err
		}
		value, err := broker.ParseValidatedValue([]byte("50"))
		if err != nil {
			return nil, err
		}
		return []broker.SignalProjection{{VehicleID: id, SignalCode: code, ValidatedValue: &value,
			Unit: "percent", BrokerObservedTime: time.Now().UTC(), Source: broker.SignalSourceStartupRefresh}}, nil
	}}
	var report bytes.Buffer
	if err := initializeStartup(context.Background(), db, provider, &report); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := db.QueryRow(`SELECT validated_value FROM signal_projections WHERE vehicle_id='vehicle'`).Scan(&value); err != nil || value != "50" {
		t.Fatalf("startup data not persisted: %q, %v", value, err)
	}
	if provider.calls != 1 || report.Len() != 0 {
		t.Fatalf("unexpected calls or report: %d %q", provider.calls, report.String())
	}
}

func TestDaemonHTTPRouteSeparation(t *testing.T) {
	webhook, private := newHTTPHandlers(nil, "fixture-management-token", nil, nil)
	for _, tt := range []struct {
		handler http.Handler
		method  string
		path    string
		want    int
	}{
		{webhook, http.MethodGet, "/api/v1/vehicles", http.StatusNotFound},
		{webhook, http.MethodGet, "/ui", http.StatusNotFound},
		{webhook, http.MethodPost, "/webhooks/smartcar", http.StatusUnauthorized},
		{private, http.MethodPost, "/webhooks/smartcar", http.StatusNotFound},
		{private, http.MethodGet, "/api/v1/vehicles", http.StatusUnauthorized},
	} {
		response := httptest.NewRecorder()
		tt.handler.ServeHTTP(response, httptest.NewRequest(tt.method, tt.path, nil))
		if response.Code != tt.want {
			t.Errorf("%s %s: got %d, want %d", tt.method, tt.path, response.Code, tt.want)
		}
	}
}

func TestDebugRequestsRecordsStatusWithoutRequestData(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNoContent} {
		var output bytes.Buffer
		logger := log.New(&output, "debug: ", 0)
		handler := debugRequests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if status == http.StatusOK {
				_, _ = w.Write([]byte("response"))
			} else {
				w.WriteHeader(status)
			}
		}), "private API/UI", logger)
		request := httptest.NewRequest(http.MethodGet, "/secret-sentinel?secret-sentinel", nil)
		request.Header.Set("Authorization", "secret-sentinel")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status || !strings.Contains(output.String(), fmt.Sprintf("status %d", status)) ||
			strings.Contains(output.String(), "secret-sentinel") {
			t.Fatalf("unexpected response or diagnostics: status=%d log=%q", response.Code, output.String())
		}
	}
}

func TestFileSecretsRequireProtectedRegularFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("example-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ref, err := broker.ParseSecretReference("file:" + path)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := (fileSecrets{}).ResolveSecret(context.Background(), ref)
	if err != nil || string(secret) != "example-secret" {
		t.Fatalf("cannot read protected secret: %v", err)
	}
	clear(secret)

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (fileSecrets{}).ResolveSecret(context.Background(), ref); err == nil {
		t.Fatal("accepted a secret readable by other users")
	}
	link := filepath.Join(t.TempDir(), "secret-link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	linkRef, err := broker.ParseSecretReference("file:" + link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (fileSecrets{}).ResolveSecret(context.Background(), linkRef); err == nil {
		t.Fatal("accepted a symlink secret")
	}
}

func TestCredentialYAMLResolution(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials#test.yaml")
	valid := "application_id: application-example\nclient_secret: secret-example\nmanagement_token: token-example\n"
	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"application_id": "application-example", "client_secret": "secret-example", "management_token": "token-example",
	} {
		ref, err := broker.ParseSecretReference("yaml-file:" + path + "#" + field)
		if err != nil {
			t.Fatal(err)
		}
		secret, err := (fileSecrets{}).ResolveSecret(context.Background(), ref)
		if err != nil || string(secret) != want {
			t.Fatalf("%s resolution failed: %v", field, err)
		}
		clear(secret)
	}
	for name, input := range map[string]string{
		"missing":    "application_id: secret-sentinel\nclient_secret: secret-example\n",
		"duplicate":  valid + "client_secret: secret-sentinel\n",
		"unknown":    valid + "secret-sentinel: value\n",
		"wrong type": "application_id: 123\nclient_secret: secret-sentinel\nmanagement_token: token\n",
		"empty":      "application_id: ''\nclient_secret: secret-sentinel\nmanagement_token: token\n",
		"multiline":  "application_id: app\nclient_secret: \"secret-sentinel\\nvalue\"\nmanagement_token: token\n",
		"alias":      "application_id: &x secret-sentinel\nclient_secret: *x\nmanagement_token: token\n",
		"tag":        "application_id: !!str secret-sentinel\nclient_secret: value\nmanagement_token: token\n",
		"documents":  valid + "---\nsecret-sentinel\n",
		"too long":   "application_id: " + strings.Repeat("x", 4097) + "\nclient_secret: secret-sentinel\nmanagement_token: token\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
			ref, err := broker.ParseSecretReference("yaml-file:" + path + "#application_id")
			if err != nil {
				t.Fatal(err)
			}
			_, err = (fileSecrets{}).ResolveSecret(context.Background(), ref)
			if err == nil || strings.Contains(err.Error(), "secret-sentinel") {
				t.Fatalf("invalid credential YAML not rejected safely: %v", err)
			}
		})
	}
	boundary := "application_id: " + strings.Repeat("x", 4096) + "\nclient_secret: secret\nmanagement_token: token\n#"
	boundary += strings.Repeat("x", 32768-len(boundary))
	if err := os.WriteFile(path, []byte(boundary), 0o600); err != nil {
		t.Fatal(err)
	}
	ref, err := broker.ParseSecretReference("yaml-file:" + path + "#application_id")
	if err != nil {
		t.Fatal(err)
	}
	secret, err := (fileSecrets{}).ResolveSecret(context.Background(), ref)
	if err != nil || len(secret) != 4096 {
		t.Fatalf("inclusive credential size limits rejected: %v", err)
	}
	clear(secret)
}

func TestRunServerSeparatesRoutesAndShutsDown(t *testing.T) {
	dir := t.TempDir()
	socketDir := filepath.Join(dir, "socket")
	if err := os.Mkdir(socketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(dir, "credentials.yaml")
	if err := os.WriteFile(credentials, []byte("application_id: example-app\nclient_secret: example-secret\nmanagement_token: example-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ports := make([]int, 2)
	leases := make([]net.Listener, 2)
	for i := range ports {
		var err error
		leases[i], err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = leases[i].Addr().(*net.TCPAddr).Port
	}
	for _, lease := range leases {
		lease.Close()
	}
	socketPath := filepath.Join(socketDir, "operator.sock")
	configPath := filepath.Join(dir, "config.yaml")
	yaml := fmt.Sprintf("webhook: {addresses: [127.0.0.1], port: %d, trusted_terminator: true}\n"+
		"api: {addresses: [127.0.0.1], port: %d, trusted_terminator: true}\n"+
		"database: {path: %q}\noperator: {socket_path: %q}\n"+
		"provider: {credentials_file: %q, redirect_uri: 'https://127.0.0.1/ui/connect/callback'}\n",
		ports[0], ports[1], filepath.Join(dir, "broker.db"), socketPath, credentials)
	if err := os.WriteFile(configPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "broker.db")
	db, err := storage.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE startup_refresh_configuration SET freshness_threshold_seconds = 900 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO connections (id, state, application_id_reference, client_secret_reference, management_token_reference, redirect_uri)
		VALUES ('primary', 'incomplete', 'file:/original-app', 'file:/original-secret', 'file:/original-token', 'https://old.example/ui/connect/callback')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO managed_vehicles (provider_vehicle_id, connection_id, registered) VALUES ('preserved', 'primary', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO app_tokens (id, label, created_at, secret_hash) VALUES ('existing-token', 'existing', 1, zeroblob(32))`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO signal_projections (vehicle_id, signal_code, validated_value, broker_observed_time, source)
		VALUES ('preserved', 'test-signal', '50', 1, 'webhook')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"SMARTCAR_BROKER_WEBHOOK_ADDRESSES":          "not-an-address",
		"SMARTCAR_BROKER_WEBHOOK_PORT":               "1",
		"SMARTCAR_BROKER_WEBHOOK_TLS_CERT":           "/missing-webhook-cert",
		"SMARTCAR_BROKER_WEBHOOK_TLS_KEY":            "/missing-webhook-key",
		"SMARTCAR_BROKER_WEBHOOK_TRUSTED_TERMINATOR": "false",
		"SMARTCAR_BROKER_API_ADDRESSES":              "not-an-address",
		"SMARTCAR_BROKER_API_PORT":                   "1",
		"SMARTCAR_BROKER_API_TLS_CERT":               "/missing-api-cert",
		"SMARTCAR_BROKER_API_TLS_KEY":                "/missing-api-key",
		"SMARTCAR_BROKER_API_TRUSTED_TERMINATOR":     "false",
		"SMARTCAR_BROKER_DATABASE":                   filepath.Join(dir, "wrong.db"),
		"SMARTCAR_BROKER_SOCKET":                     filepath.Join(dir, "wrong.sock"),
		"SMARTCAR_BROKER_OPERATOR_GROUP_ID":          "invalid",
		"SMARTCAR_BROKER_APPLICATION_ID_FILE":        "/missing-app",
		"SMARTCAR_BROKER_CLIENT_SECRET_FILE":         "/missing-secret",
		"SMARTCAR_BROKER_MANAGEMENT_TOKEN_FILE":      "/missing-token",
		"SMARTCAR_BROKER_REDIRECT_URI":               "invalid",
	} {
		t.Setenv(key, value)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runCommand(ctx, []string{"--config", configPath, "serve"}) }()
	defer cancel()
	client := &http.Client{Timeout: time.Second}
	url := fmt.Sprintf("http://127.0.0.1:%d/api/v1/vehicles", ports[1])
	deadline := time.Now().Add(5 * time.Second)
	for {
		response, err := client.Get(url)
		if err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("private API returned %d, want unauthorized", response.StatusCode)
			}
			break
		}
		select {
		case err := <-done:
			t.Fatalf("daemon stopped before serving: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not become ready: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/vehicles", ports[0]))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("public interface exposed API: %d", response.StatusCode)
	}
	status, err := sendCLIRequest(ctx, socketPath, cliRequest{Operation: "status"})
	if err != nil || !status.OK || status.Status == nil || status.Status.FreshnessThresholdSeconds != 900 {
		t.Fatalf("preexisting threshold not exposed on selected socket: %+v %v", status, err)
	}
	update, err := sendCLIRequest(ctx, socketPath, cliRequest{Operation: "settings.set", FreshnessThresholdSeconds: 1200})
	if err != nil || !update.OK {
		t.Fatalf("updating threshold through selected socket failed: %+v %v", update, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not shut down")
	}
	restart, stopRestart := context.WithCancel(context.Background())
	defer stopRestart()
	restarted := make(chan error, 1)
	go func() { restarted <- runCommand(restart, []string{"--config", configPath, "serve"}) }()
	deadline = time.Now().Add(5 * time.Second)
	for {
		status, err = sendCLIRequest(restart, socketPath, cliRequest{Operation: "status"})
		if err == nil {
			break
		}
		select {
		case err := <-restarted:
			t.Fatalf("daemon stopped during restart: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon restart did not become ready: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !status.OK || status.Status == nil || status.Status.FreshnessThresholdSeconds != 1200 {
		t.Fatalf("updated threshold not preserved after restart: %+v", status)
	}
	stopRestart()
	select {
	case err := <-restarted:
		if err != nil {
			t.Fatalf("daemon restart shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restarted daemon did not shut down")
	}
	db, err = storage.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var app, secret, token, redirect string
	if err := db.QueryRow(`SELECT application_id_reference, client_secret_reference, management_token_reference, redirect_uri FROM connections WHERE id = 'primary'`).Scan(&app, &secret, &token, &redirect); err != nil {
		t.Fatal(err)
	}
	if app != "file:/original-app" || secret != "file:/original-secret" || token != "file:/original-token" || redirect != "https://old.example/ui/connect/callback" {
		t.Fatal("config loading replaced existing connection references")
	}
	var vehicles int
	if err := db.QueryRow(`SELECT count(*) FROM managed_vehicles WHERE provider_vehicle_id = 'preserved'`).Scan(&vehicles); err != nil || vehicles != 1 {
		t.Fatalf("managed vehicle not preserved: %d, %v", vehicles, err)
	}
	var tokenCount, projectionCount int
	if err := db.QueryRow(`SELECT count(*) FROM app_tokens WHERE id = 'existing-token'`).Scan(&tokenCount); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM signal_projections WHERE vehicle_id = 'preserved' AND validated_value = '50'`).Scan(&projectionCount); err != nil {
		t.Fatal(err)
	}
	if tokenCount != 1 || projectionCount != 1 {
		t.Fatalf("token or cached observation not preserved: %d, %d", tokenCount, projectionCount)
	}
}
