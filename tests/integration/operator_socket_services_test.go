//go:build linux

package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/operator"
	"smartcar-broker/internal/smartcar"
)

type integrationOperatorVehicleProvider struct {
	vehicles []smartcar.Vehicle
	err      error
}

func (p integrationOperatorVehicleProvider) ListVehicles(context.Context, string) ([]smartcar.Vehicle, error) {
	return p.vehicles, p.err
}

func TestOperatorSocketDispatchesSharedServicesWithoutLeakingTokenSecrets(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "operator-services.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	vehicleID, err := broker.ParseVehicleID("vehicle-integration")
	if err != nil {
		t.Fatal(err)
	}
	provider := integrationOperatorVehicleProvider{vehicles: []smartcar.Vehicle{{
		ID: vehicleID, Make: "Example", Model: "Car", Year: 2024,
		PowertrainType: "BEV", Mode: "live",
	}}}
	now := time.Date(2026, 11, 26, 0, 10, 0, 0, time.UTC)
	path := startOperatorIntegrationSocketWithConfig(t, operator.OperatorSocketConfig{
		DB: db, Path: filepath.Join(t.TempDir(), "operator.sock"), GroupID: os.Getgid(),
		Authorizer: integrationConsoleAuthorizer{}, Vehicles: provider, Now: func() time.Time { return now },
	})

	listed := sendOperatorSocketRequest(t, path, map[string]any{"operation": "vehicles.list"})
	vehicles, ok := listed["vehicles"].([]any)
	if listed["ok"] != true || !ok || len(vehicles) != 1 {
		t.Fatalf("vehicle discovery response = %#v", listed)
	}
	vehicle, ok := vehicles[0].(map[string]any)
	if !ok || vehicle["id"] != vehicleID.String() || vehicle["registered"] != true {
		t.Fatalf("discovered vehicle response = %#v", vehicles[0])
	}

	unregistered := sendOperatorSocketRequest(t, path, map[string]any{
		"operation": "vehicles.unregister", "vehicleId": vehicleID.String(),
	})
	if unregistered["ok"] != true || unregistered["message"] != "vehicle unregistered" {
		t.Fatalf("vehicle unregister response = %#v", unregistered)
	}
	registered := sendOperatorSocketRequest(t, path, map[string]any{
		"operation": "vehicles.register", "vehicleId": vehicleID.String(),
	})
	if registered["ok"] != true || registered["message"] != "vehicle registered" {
		t.Fatalf("vehicle register response = %#v", registered)
	}

	created := sendOperatorSocketRequest(t, path, map[string]any{
		"operation": "tokens.create", "label": "integration-client",
	})
	secret, ok := created["tokenSecret"].(string)
	if created["ok"] != true || !ok || !strings.HasPrefix(secret, "scb_") {
		t.Fatalf("token creation response = %#v", created)
	}
	tokenRows := sendOperatorSocketRequest(t, path, map[string]any{"operation": "tokens.list"})
	tokenJSON, err := json.Marshal(tokenRows)
	if err != nil {
		t.Fatal(err)
	}
	if tokenRows["ok"] != true || strings.Contains(string(tokenJSON), secret) {
		t.Fatalf("token listing leaked secret or failed: %#v", tokenRows)
	}
	tokenList, ok := tokenRows["tokens"].([]any)
	if !ok || len(tokenList) != 1 {
		t.Fatalf("token listing response = %#v", tokenRows)
	}
	token, ok := tokenList[0].(map[string]any)
	if !ok {
		t.Fatalf("token metadata response = %#v", tokenList[0])
	}
	tokenID, ok := token["id"].(string)
	if !ok {
		t.Fatalf("token metadata omitted ID: %#v", token)
	}
	revoked := sendOperatorSocketRequest(t, path, map[string]any{
		"operation": "tokens.revoke", "tokenId": tokenID,
	})
	if revoked["ok"] != true {
		t.Fatalf("token revoke response = %#v", revoked)
	}
	valid, err := broker.VerifyAppToken(context.Background(), db, secret)
	if err != nil || valid {
		t.Fatalf("revoked socket-created token remained valid: valid=%v err=%v", valid, err)
	}

	settings := sendOperatorSocketRequest(t, path, map[string]any{
		"operation": "settings.set", "freshnessThresholdSeconds": 600,
	})
	status, ok := settings["status"].(map[string]any)
	if settings["ok"] != true || !ok || status["freshnessThresholdSeconds"] != float64(600) {
		t.Fatalf("freshness update response = %#v", settings)
	}
	connect := sendOperatorSocketRequest(t, path, map[string]any{"operation": "connect"})
	connectError, _ := connect["error"].(string)
	if connect["ok"] == true || !strings.Contains(strings.ToLower(connectError), "ui") {
		t.Fatalf("unsupported Connect response did not direct operator to UI: %#v", connect)
	}
}

func startOperatorIntegrationSocketWithConfig(t *testing.T, config operator.OperatorSocketConfig) string {
	t.Helper()
	parent := filepath.Dir(config.Path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	socket, err := operator.ListenOperatorSocket(config)
	if err != nil {
		t.Fatalf("listen on operator socket: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- socket.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve operator socket: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("operator socket did not stop after cancellation")
		}
	})
	return config.Path
}
