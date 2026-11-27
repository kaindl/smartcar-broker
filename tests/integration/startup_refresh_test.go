package integration_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/clientapi"
	"smartcar-broker/internal/ingress"
	"smartcar-broker/internal/startup"
)

type startupIntegrationProvider struct {
	calls []string
	fetch func(context.Context, string) ([]broker.SignalProjection, error)
}

func (p *startupIntegrationProvider) FetchSignals(ctx context.Context, userID, vehicleID string) ([]broker.SignalProjection, error) {
	p.calls = append(p.calls, vehicleID)
	if userID != "provider-user-integration" {
		return nil, errors.New("unexpected provider user")
	}
	return p.fetch(ctx, vehicleID)
}

func integrationStartupProjection(t *testing.T, vehicleID string, value string, observed, retrieved time.Time) broker.SignalProjection {
	t.Helper()
	vehicle, err := broker.ParseVehicleID(vehicleID)
	if err != nil {
		t.Fatal(err)
	}
	code, err := broker.ParseSignalCode("tractionbattery-stateofcharge")
	if err != nil {
		t.Fatal(err)
	}
	validated, err := broker.ParseValidatedValue([]byte(value))
	if err != nil {
		t.Fatal(err)
	}
	return broker.SignalProjection{
		VehicleID: vehicle, SignalCode: code, ValidatedValue: &validated, Unit: "percent",
		ProviderRetrievalTime: &retrieved, BrokerObservedTime: observed, Source: broker.SignalSourceStartupRefresh,
	}
}

func TestStartupRestartPreservesFreshnessAndNewerWebhookObservations(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "startup-restart.db")
	db := openWebhookIntegrationDB(t, path)
	initializeRegisteredIntegrationVehicle(t, db)
	connection, _ := broker.ParseConnectionID("primary")
	emptyVehicle, _ := broker.ParseVehicleID("empty-vehicle")
	if _, err := broker.RegisterVehicle(ctx, db, connection, emptyVehicle); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	now := old.Add(601 * time.Second)
	oldHandler := ingress.NewWebhookHandler(ingress.WebhookConfig{
		ManagementToken: integrationManagementToken, Store: ingress.SQLiteNotificationStore{DB: db},
		Now: func() time.Time { return old },
	})
	if response := sendIntegrationWebhook(oldHandler, integrationEventWithChargeLevel("startup-old", 1, "60", old.UnixMilli(), "preserved")); response.Code != http.StatusOK {
		t.Fatalf("seed webhook returned %d", response.Code)
	}
	threshold, _ := broker.NewFreshnessThresholdSeconds(600)
	if err := broker.SetStartupRefreshThreshold(ctx, db, threshold); err != nil {
		t.Fatal(err)
	}
	label, _ := broker.NewAppTokenLabel("startup-test")
	_, token, err := broker.CreateAppToken(ctx, db, label, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openWebhookIntegrationDB(t, path)
	if settings, err := broker.GetStartupRefreshConfiguration(ctx, db); err != nil || settings.FreshnessThresholdSeconds != 600 {
		t.Fatalf("restart lost threshold: %+v, %v", settings, err)
	}
	provider := &startupIntegrationProvider{fetch: func(_ context.Context, vehicleID string) ([]broker.SignalProjection, error) {
		if vehicleID == "vehicle-integration" {
			recent := now.Add(-time.Second)
			handler := ingress.NewWebhookHandler(ingress.WebhookConfig{
				ManagementToken: integrationManagementToken, Store: ingress.SQLiteNotificationStore{DB: db},
				Now: func() time.Time { return recent },
			})
			if response := sendIntegrationWebhook(handler, integrationEventWithChargeLevel("startup-new", 2, "90", recent.UnixMilli(), "latest")); response.Code != http.StatusOK {
				t.Fatalf("concurrent webhook returned %d", response.Code)
			}
		}
		return []broker.SignalProjection{integrationStartupProjection(t, vehicleID, "50", now, now.Add(-2*time.Second))}, nil
	}}
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: provider, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(provider.calls, []string{"empty-vehicle", "vehicle-integration"}) {
		t.Fatalf("unexpected startup calls: %v", provider.calls)
	}
	var value, source string
	var retrievedAt int64
	if err := db.QueryRow(`SELECT validated_value, source, provider_retrieval_time FROM signal_projections
		WHERE vehicle_id='vehicle-integration' AND signal_code='tractionbattery-stateofcharge'`).Scan(&value, &source, &retrievedAt); err != nil {
		t.Fatal(err)
	}
	if value != "90" || source != "webhook" || retrievedAt != now.Add(-time.Second).UnixMilli() {
		t.Fatalf("older startup data overwrote the newer webhook: value=%s source=%s time=%d", value, source, retrievedAt)
	}
	var observedAt int64
	if err := db.QueryRow(`SELECT latest_cached_data_observation_time FROM managed_vehicles WHERE provider_vehicle_id='vehicle-integration'`).Scan(&observedAt); err != nil {
		t.Fatal(err)
	}
	if observedAt != now.Add(-time.Second).UnixMilli() {
		t.Fatalf("ignored older startup signal changed observation time: %d", observedAt)
	}
	api := clientapi.NewRoutes(db, func() time.Time { return now })
	for _, tt := range []struct {
		path string
		want int
	}{
		{"/api/v1/vehicles/empty-vehicle/evcc", http.StatusOK},
		{"/api/v1/vehicles/empty-vehicle/raw", http.StatusOK},
		{"/api/v1/vehicles/vehicle-integration/evcc", http.StatusOK},
	} {
		request := httptest.NewRequest(http.MethodGet, tt.path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		if response.Code != tt.want {
			t.Errorf("%s returned %d", tt.path, response.Code)
		}
		if tt.path == "/api/v1/vehicles/empty-vehicle/raw" &&
			!strings.Contains(response.Body.String(), `"status":"no_data"`) {
			t.Errorf("startup-only data incorrectly created a raw snapshot: %s", response.Body.String())
		}
		if tt.path == "/api/v1/vehicles/empty-vehicle/evcc" &&
			!strings.Contains(response.Body.String(), `"source":"startup_refresh"`) {
			t.Errorf("startup-only evcc data is missing: %s", response.Body.String())
		}
	}
	if len(provider.calls) != 2 {
		t.Fatalf("cached reads triggered provider calls: %v", provider.calls)
	}
}

func TestStartupDropsResultsForVehiclesUnregisteredDuringFetch(t *testing.T) {
	ctx := context.Background()
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "startup-unregister.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	provider := &startupIntegrationProvider{fetch: func(ctx context.Context, id string) ([]broker.SignalProjection, error) {
		vehicle, _ := broker.ParseVehicleID(id)
		if _, err := broker.UnregisterVehicle(ctx, db, vehicle); err != nil {
			return nil, err
		}
		return []broker.SignalProjection{integrationStartupProjection(t, id, "75", now, now)}, nil
	}}
	runner, err := startup.NewRunner(startup.Config{DB: db, Provider: provider, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM signal_projections`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("in-flight refresh was persisted after unregister: count=%d, error=%v", count, err)
	}
}
