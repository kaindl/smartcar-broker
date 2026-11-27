package integration_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/clientapi"
	"smartcar-broker/internal/ingress"
	"smartcar-broker/internal/storage"
)

const integrationManagementToken = "integration-management-token"

func openWebhookIntegrationDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open integration database: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close integration database: %v", err)
		}
	})
	return db
}

func initializeRegisteredIntegrationVehicle(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	connectionID, err := broker.ParseConnectionID("primary")
	if err != nil {
		t.Fatal(err)
	}
	userID, err := broker.ParseProviderUserID("provider-user-integration")
	if err != nil {
		t.Fatal(err)
	}
	appRef, err := broker.ParseSecretReference("secrets/application-id")
	if err != nil {
		t.Fatal(err)
	}
	clientSecretRef, err := broker.ParseSecretReference("secrets/client-secret")
	if err != nil {
		t.Fatal(err)
	}
	managementRef, err := broker.ParseSecretReference("secrets/management-token")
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
		ClientSecretReference:    clientSecretRef,
		ManagementTokenReference: managementRef,
		RedirectURI:              redirect,
	}); err != nil {
		t.Fatal(err)
	}
	vehicleID, err := broker.ParseVehicleID("vehicle-integration")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.RegisterVehicle(ctx, db, connectionID, vehicleID); err != nil {
		t.Fatal(err)
	}
}

func integrationEvent(eventID string, sequence uint64, unknownField string) string {
	return integrationEventWithChargeLevel(eventID, sequence, "77", 1795651199000, unknownField)
}

func integrationEventWithChargeLevel(eventID string, sequence uint64, chargeLevel string, retrievedAt int64, unknownField string) string {
	return fmt.Sprintf(
		`{"eventId":%q,"eventType":"VEHICLE_STATE","data":{"user":{"id":"provider-user-integration"},"vehicle":{"id":"vehicle-integration"},"triggers":[{"code":"VEHICLE_STATE"}],"signals":[{"code":"tractionbattery-stateofcharge","body":{"value":%s,"unit":"percent"},"meta":{"retrievedAt":%d}}],"unknown":{"value":%q}},"meta":{"version":"4.0","webhookId":"webhook-integration","deliveryId":"delivery-%s","deliveredAt":"2026-11-26T00:00:00Z","sequence":%d}}`,
		eventID, chargeLevel, retrievedAt, unknownField, eventID, sequence,
	)
}

func integrationErrorEvent(eventID, state string) string {
	return fmt.Sprintf(
		`{"eventId":%q,"eventType":"VEHICLE_ERROR","data":{"user":{"id":"provider-user-integration"},"vehicle":{"id":"vehicle-integration"},"errors":[{"type":"VEHICLE_DATA","state":%q,"message":"private provider diagnostic"}]},"meta":{"version":"4.0","webhookId":"webhook-integration","deliveryId":"delivery-%s","deliveredAt":"2026-11-26T00:00:00Z"}}`,
		eventID, state, eventID,
	)
}

func sendIntegrationWebhook(handler http.Handler, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/webhooks/smartcar", bytes.NewBufferString(body))
	mac := hmac.New(sha256.New, []byte(integrationManagementToken))
	_, _ = mac.Write([]byte(body))
	request.Header.Set("SC-Signature", hex.EncodeToString(mac.Sum(nil)))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestFakeProviderCachedReadAndDeliveryLatency(t *testing.T) {
	db := openWebhookIntegrationDB(t, filepath.Join(t.TempDir(), "latency.db"))
	initializeRegisteredIntegrationVehicle(t, db)
	label, err := broker.NewAppTokenLabel("latency-test")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := broker.CreateAppToken(context.Background(), db, label, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	webhook := ingress.NewWebhookHandler(ingress.WebhookConfig{
		ManagementToken: integrationManagementToken,
		Store:           ingress.SQLiteNotificationStore{DB: db},
	})
	api := clientapi.NewRoutes(db, nil)
	const samples = 100
	reads := make([]time.Duration, 0, samples)
	deliveries := make([]time.Duration, 0, samples)
	for i := 1; i <= samples; i++ {
		eventID := fmt.Sprintf("latency-event-%d", i)
		start := time.Now()
		if response := sendIntegrationWebhook(webhook, integrationEvent(eventID, uint64(i), "fixture")); response.Code != http.StatusOK {
			t.Fatalf("delivery returned %d", response.Code)
		}
		request := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles/vehicle-integration/raw", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		readStart := time.Now()
		api.ServeHTTP(response, request)
		reads = append(reads, time.Since(readStart))
		deliveries = append(deliveries, time.Since(start))
		if response.Code != http.StatusOK {
			t.Fatalf("cached read returned %d", response.Code)
		}
		var result struct {
			Payload struct {
				EventID string `json:"eventId"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Payload.EventID != eventID {
			t.Fatalf("accepted delivery was not visible: %v", err)
		}
	}
	sort.Slice(reads, func(i, j int) bool { return reads[i] < reads[j] })
	sort.Slice(deliveries, func(i, j int) bool { return deliveries[i] < deliveries[j] })
	read95, delivery95 := reads[94], deliveries[94]
	t.Logf("in-process fake-provider samples=%d: read p95=%s, delivery-to-visible p95=%s", samples, read95, delivery95)
	if read95 >= time.Second || delivery95 >= 5*time.Second {
		t.Fatalf("in-process p95 thresholds not met")
	}
}

func TestWebhookCacheOrderingDeduplicationRestartAndFailureRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "webhook-integration.db")
	db := openWebhookIntegrationDB(t, path)
	initializeRegisteredIntegrationVehicle(t, db)
	handler := ingress.NewWebhookHandler(ingress.WebhookConfig{
		ManagementToken: integrationManagementToken,
		Store:           ingress.SQLiteNotificationStore{DB: db},
		Now:             func() time.Time { return time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC) },
	})

	latestEvent := integrationEvent("event-sequence-2", 2, "keep-this-unknown-value")
	if response := sendIntegrationWebhook(handler, latestEvent); response.Code != http.StatusOK {
		t.Fatalf("latest event returned status %d: %s", response.Code, response.Body.String())
	}
	duplicate := integrationEvent("event-sequence-2", 999, "duplicate-must-not-overwrite")
	if response := sendIntegrationWebhook(handler, duplicate); response.Code != http.StatusOK {
		t.Fatalf("duplicate event returned status %d: %s", response.Code, response.Body.String())
	}
	olderEvent := integrationEvent("event-sequence-1", 1, "older-event")
	if response := sendIntegrationWebhook(handler, olderEvent); response.Code != http.StatusOK {
		t.Fatalf("out-of-order event returned status %d: %s", response.Code, response.Body.String())
	}

	verifyPersistedState(t, db, latestEvent, 2)
	var olderState string
	if err := db.QueryRow(`SELECT processing_state FROM notifications WHERE event_id = 'event-sequence-1'`).Scan(&olderState); err != nil {
		t.Fatal(err)
	}
	if olderState != "ignored" {
		t.Fatalf("out-of-order event state = %q, want ignored", olderState)
	}
	var notificationCount int
	if err := db.QueryRow(`SELECT count(*) FROM notifications`).Scan(&notificationCount); err != nil {
		t.Fatal(err)
	}
	if notificationCount != 2 {
		t.Fatalf("stored %d events after duplicate delivery, want 2 unique IDs", notificationCount)
	}
	verifySignalProjection(t, db, "77", 1795651199000, "")
	if response := sendIntegrationWebhook(handler, integrationErrorEvent("event-provider-error", "ERROR")); response.Code != http.StatusOK {
		t.Fatalf("provider error event returned status %d: %s", response.Code, response.Body.String())
	}
	var sanitizedCategory string
	if err := db.QueryRow(`SELECT sanitized_category FROM failure_states WHERE scope = 'vehicle:vehicle-integration'`).Scan(&sanitizedCategory); err != nil {
		t.Fatal(err)
	}
	if sanitizedCategory != "provider_unavailable" {
		t.Fatalf("stored provider failure category %q is not sanitized", sanitizedCategory)
	}
	verifyPersistedState(t, db, latestEvent, 2)

	if response := sendIntegrationWebhook(handler, integrationErrorEvent("event-provider-resolved", "RESOLVED")); response.Code != http.StatusOK {
		t.Fatalf("resolved provider event returned status %d: %s", response.Code, response.Body.String())
	}
	var resolvedFailures int
	if err := db.QueryRow(`SELECT count(*) FROM failure_states WHERE scope = 'vehicle:vehicle-integration'`).Scan(&resolvedFailures); err != nil {
		t.Fatal(err)
	}
	if resolvedFailures != 0 {
		t.Fatal("resolved provider event did not clear the sanitized failure state")
	}

	invalidSignalEvent := integrationEventWithChargeLevel("event-invalid-signal", 3, "101", 1795651201000, "raw-data-still-kept")
	if response := sendIntegrationWebhook(handler, invalidSignalEvent); response.Code != http.StatusOK {
		t.Fatalf("event with an invalid individual signal returned status %d: %s", response.Code, response.Body.String())
	}
	verifySignalProjection(t, db, "77", 1795651199000, "provider_invalid_data")
	latestEvent = invalidSignalEvent

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openWebhookIntegrationDB(t, path)
	verifyPersistedState(t, db, latestEvent, 3)
	verifySignalProjection(t, db, "77", 1795651199000, "provider_invalid_data")

	if _, err := db.Exec(`
		CREATE TRIGGER reject_test_notification
		BEFORE INSERT ON notifications
		WHEN NEW.event_id = 'event-storage-failure'
		BEGIN
			SELECT RAISE(ABORT, 'simulated storage failure');
		END;
	`); err != nil {
		t.Fatal(err)
	}
	failedEvent := integrationEvent("event-storage-failure", 4, "must-not-commit")
	if response := sendIntegrationWebhook(handlerWithDB(db), failedEvent); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("storage failure returned status %d, want 503: %s", response.Code, response.Body.String())
	}
	verifyPersistedState(t, db, latestEvent, 3)
	verifySignalProjection(t, db, "77", 1795651199000, "provider_invalid_data")
}

func handlerWithDB(db *sql.DB) http.Handler {
	return ingress.NewWebhookHandler(ingress.WebhookConfig{
		ManagementToken: integrationManagementToken,
		Store:           ingress.SQLiteNotificationStore{DB: db},
		Now:             func() time.Time { return time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC) },
	})
}

func verifyPersistedState(t *testing.T, db *sql.DB, wantRaw string, wantSequence uint64) {
	t.Helper()
	var raw []byte
	var sequence uint64
	if err := db.QueryRow(`
		SELECT raw_json, sequence FROM raw_snapshots WHERE vehicle_id = 'vehicle-integration'
	`).Scan(&raw, &sequence); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, []byte(wantRaw)) {
		t.Fatalf("raw snapshot changed or lost unknown fields:\n got: %s\nwant: %s", raw, wantRaw)
	}
	if sequence != wantSequence {
		t.Fatalf("raw snapshot sequence = %d, want %d", sequence, wantSequence)
	}
}

func verifySignalProjection(t *testing.T, db *sql.DB, wantValue string, wantRetrievedAt int64, wantError string) {
	t.Helper()
	var value, unit, source string
	var retrievedAt, observedAt int64
	var sanitizedError sql.NullString
	if err := db.QueryRow(`
		SELECT validated_value, unit, provider_retrieval_time, broker_observed_time, source, error
		FROM signal_projections
		WHERE vehicle_id = 'vehicle-integration'
		  AND signal_code = 'tractionbattery-stateofcharge'
	`).Scan(&value, &unit, &retrievedAt, &observedAt, &source, &sanitizedError); err != nil {
		t.Fatal(err)
	}
	if value != wantValue || unit != "percent" || retrievedAt != wantRetrievedAt ||
		source != "webhook" || observedAt != 1795651200000 ||
		sanitizedError.Valid && sanitizedError.String != wantError ||
		!sanitizedError.Valid && wantError != "" {
		t.Fatalf("unexpected persisted signal projection: value=%s unit=%s retrieved=%d observed=%d source=%s error=%s",
			value, unit, retrievedAt, observedAt, source, sanitizedError.String)
	}
}
