package contract_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/clientapi"
)

type clientAPIContract struct {
	db     *sql.DB
	token  string
	now    time.Time
	router http.Handler
}

func newClientAPIContract(t *testing.T) clientAPIContract {
	t.Helper()
	ctx := context.Background()
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "client-api-contract.db"))
	connectionID, err := broker.ParseConnectionID("primary")
	if err != nil {
		t.Fatal(err)
	}
	userID, err := broker.ParseProviderUserID("provider-user-1")
	if err != nil {
		t.Fatal(err)
	}
	appRef, err := broker.ParseSecretReference("secrets/smartcar-app-id")
	if err != nil {
		t.Fatal(err)
	}
	secretRef, err := broker.ParseSecretReference("secrets/smartcar-client-secret")
	if err != nil {
		t.Fatal(err)
	}
	managementRef, err := broker.ParseSecretReference("secrets/smartcar-management-token")
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := broker.ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.SaveConnection(ctx, db, broker.Connection{
		ID:                       connectionID,
		State:                    broker.ConnectionActive,
		ProviderUserID:           userID,
		ApplicationIDReference:   appRef,
		ClientSecretReference:    secretRef,
		ManagementTokenReference: managementRef,
		RedirectURI:              redirect,
	}); err != nil {
		t.Fatal(err)
	}
	vehicleID, err := broker.ParseVehicleID("vehicle-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.RegisterVehicle(ctx, db, connectionID, vehicleID); err != nil {
		t.Fatal(err)
	}
	label, err := broker.NewAppTokenLabel("client-api-contract")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 0, 10, 0, 0, time.UTC)
	_, token, err := broker.CreateAppToken(ctx, db, label, now)
	if err != nil {
		t.Fatal(err)
	}
	return clientAPIContract{
		db:     db,
		token:  token,
		now:    now,
		router: clientapi.NewRoutes(db, func() time.Time { return now }),
	}
}

func (c clientAPIContract) get(path string, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	c.router.ServeHTTP(response, request)
	return response
}

func decodeAPIObject(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode API response: %v; body: %s", err, response.Body.String())
	}
	return result
}

func TestClientAPIVehicleListAndNoDataResponses(t *testing.T) {
	api := newClientAPIContract(t)
	list := api.get("/api/v1/vehicles", api.token)
	if list.Code != http.StatusOK {
		t.Fatalf("vehicle list returned status %d: %s", list.Code, list.Body.String())
	}
	var vehicles struct {
		Vehicles []struct {
			ID string `json:"id"`
		} `json:"vehicles"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &vehicles); err != nil {
		t.Fatal(err)
	}
	if len(vehicles.Vehicles) != 1 || vehicles.Vehicles[0].ID != "vehicle-1" {
		t.Fatalf("unexpected managed vehicle list: %+v", vehicles.Vehicles)
	}

	raw := api.get("/api/v1/vehicles/vehicle-1/raw", api.token)
	if raw.Code != http.StatusOK {
		t.Fatalf("raw no-data response returned status %d: %s", raw.Code, raw.Body.String())
	}
	rawResult := decodeAPIObject(t, raw)
	if rawResult["status"] != "no_data" || rawResult["payload"] != nil || rawResult["vehicleId"] != "vehicle-1" {
		t.Fatalf("unexpected raw no-data response: %#v", rawResult)
	}
	if rawResult["observedAt"] != nil || rawResult["ageSeconds"] != nil || rawResult["stale"] != nil {
		t.Fatalf("no-data raw response fabricated observation metadata: %#v", rawResult)
	}

	evcc := api.get("/api/v1/vehicles/vehicle-1/evcc", api.token)
	if evcc.Code != http.StatusOK {
		t.Fatalf("evcc no-data response returned status %d: %s", evcc.Code, evcc.Body.String())
	}
	evccResult := decodeAPIObject(t, evcc)
	if evccResult["status"] != "no_data" || evccResult["chargeLevelPercent"] != nil ||
		evccResult["rangeKm"] != nil || evccResult["charging"] != nil || evccResult["chargeLimitPercent"] != nil {
		t.Fatalf("unexpected evcc no-data response: %#v", evccResult)
	}
}

func TestClientAPIRejectsMissingAuthAndUnregisteredVehicles(t *testing.T) {
	api := newClientAPIContract(t)
	if response := api.get("/api/v1/vehicles", ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("missing authentication returned status %d", response.Code)
	}
	if response := api.get("/api/v1/vehicles/vehicle-not-registered/raw", api.token); response.Code != http.StatusNotFound {
		t.Fatalf("unregistered raw vehicle returned status %d: %s", response.Code, response.Body.String())
	}
	if response := api.get("/api/v1/vehicles/vehicle-not-registered/evcc", api.token); response.Code != http.StatusNotFound {
		t.Fatalf("unregistered evcc vehicle returned status %d: %s", response.Code, response.Body.String())
	}
}

func TestClientAPIStaleRawAndEvccResponses(t *testing.T) {
	api := newClientAPIContract(t)
	observed := api.now.Add(-6 * time.Minute).UnixMilli()
	raw := []byte(`{"eventId":"event-stale","eventType":"VEHICLE_STATE","data":{"vehicle":{"id":"vehicle-1"},"unknown":"preserve-me"}}`)
	if _, err := api.db.Exec(`
		INSERT INTO notifications(event_id, vehicle_id, sequence, received_at, json_bytes, processing_state)
		VALUES('event-stale', 'vehicle-1', 7, ?, ?, 'accepted')
	`, observed, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := api.db.Exec(`
		INSERT INTO raw_snapshots(vehicle_id, event_id, receipt_time, sequence, raw_json)
		VALUES('vehicle-1', 'event-stale', ?, 7, ?)
	`, observed, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := api.db.Exec(`
		INSERT INTO signal_projections(
			vehicle_id, signal_code, validated_value, unit, provider_retrieval_time,
			broker_observed_time, source, error
		) VALUES('vehicle-1', 'tractionbattery-stateofcharge', '81.5', 'percent', ?, ?, 'webhook', NULL)
	`, observed, observed); err != nil {
		t.Fatal(err)
	}

	rawResponse := api.get("/api/v1/vehicles/vehicle-1/raw", api.token)
	if rawResponse.Code != http.StatusOK {
		t.Fatalf("stale raw response returned status %d: %s", rawResponse.Code, rawResponse.Body.String())
	}
	rawResult := decodeAPIObject(t, rawResponse)
	if rawResult["status"] != "available" || rawResult["stale"] != true || rawResult["ageSeconds"] != float64(360) {
		t.Fatalf("stale raw metadata is incorrect: %#v", rawResult)
	}
	payload, ok := rawResult["payload"].(map[string]any)
	if !ok {
		t.Fatalf("raw response payload is not an object: %#v", rawResult["payload"])
	}
	payloadData, ok := payload["data"].(map[string]any)
	if !ok || payloadData["unknown"] != "preserve-me" {
		t.Fatalf("raw response omitted unknown event data: %#v", payload)
	}

	evccResponse := api.get("/api/v1/vehicles/vehicle-1/evcc", api.token)
	if evccResponse.Code != http.StatusOK {
		t.Fatalf("stale evcc response returned status %d: %s", evccResponse.Code, evccResponse.Body.String())
	}
	evccResult := decodeAPIObject(t, evccResponse)
	signal, ok := evccResult["chargeLevelPercent"].(map[string]any)
	if !ok || signal["value"] != 81.5 || signal["stale"] != true || evccResult["status"] != "available" {
		t.Fatalf("stale evcc projection is incorrect: %#v", evccResult)
	}
}
