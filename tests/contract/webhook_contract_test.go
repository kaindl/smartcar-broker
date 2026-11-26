package contract_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/ingress"
)

const webhookTestSecret = "contract-management-token"

type contractWebhookStore struct {
	notifications []broker.Notification
	err           error
}

func (s *contractWebhookStore) PersistNotification(_ context.Context, notification broker.Notification) error {
	if s.err != nil {
		return s.err
	}
	s.notifications = append(s.notifications, notification)
	return nil
}

func signedWebhookRequest(method, body string, secret string) *http.Request {
	request := httptest.NewRequest(method, "/webhooks/smartcar", bytes.NewBufferString(body))
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(body))
	request.Header.Set("SC-Signature", hex.EncodeToString(mac.Sum(nil)))
	return request
}

func webhookTestHandler(store *contractWebhookStore, maxBodyBytes int64) http.Handler {
	return ingress.NewWebhookHandler(ingress.WebhookConfig{
		ManagementToken: webhookTestSecret,
		Store:           store,
		MaxBodyBytes:    maxBodyBytes,
		Now:             func() time.Time { return time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC) },
	})
}

func TestWebhookAcceptsSignedStateAndPreservesUnknownFields(t *testing.T) {
	const event = `{"eventId":"event-1","eventType":"VEHICLE_STATE","data":{"user":{"id":"user-1"},"vehicle":{"id":"vehicle-1"},"triggers":[{"code":"VEHICLE_STATE"}],"signals":[],"futureData":{"integer":9007199254740993,"flag":true}},"meta":{"version":"4.0","webhookId":"webhook-1","deliveryId":"delivery-1","deliveredAt":"2026-11-26T00:00:00Z","sequence":1},"providerExtension":{"preserve":"me"}}`
	store := &contractWebhookStore{}
	handler := webhookTestHandler(store, 50*1024)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, signedWebhookRequest(http.MethodPost, event, webhookTestSecret))

	if response.Code != http.StatusOK {
		t.Fatalf("valid signed webhook returned status %d: %s", response.Code, response.Body.String())
	}
	if len(store.notifications) != 1 {
		t.Fatalf("persisted %d notifications, want 1", len(store.notifications))
	}
	notification := store.notifications[0]
	if notification.EventID.String() != "event-1" || notification.VehicleID.String() != "vehicle-1" ||
		notification.Sequence == nil || *notification.Sequence != 1 {
		t.Fatalf("persisted notification fields are incorrect: %+v", notification)
	}
	if !bytes.Equal(notification.JSONBytes.Bytes(), []byte(event)) {
		t.Fatal("unknown fields or raw event bytes were not preserved")
	}
}

func TestWebhookRejectsInvalidSignatureAndMalformedEnvelope(t *testing.T) {
	store := &contractWebhookStore{}
	handler := webhookTestHandler(store, 50*1024)
	const event = `{"eventId":"event-2","eventType":"VEHICLE_STATE","data":{},"meta":{}}`

	request := signedWebhookRequest(http.MethodPost, event, webhookTestSecret)
	request.Header.Set("SC-Signature", "00")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("invalid signature returned status %d, want 401", response.Code)
	}

	malformed := `{"eventId":"event-3","eventType":"VEHICLE_STATE","data":`
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, signedWebhookRequest(http.MethodPost, malformed, webhookTestSecret))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("malformed signed envelope returned status %d, want 400", response.Code)
	}
	if len(store.notifications) != 0 {
		t.Fatal("invalid or malformed event was persisted")
	}
}

func TestWebhookEnforcesRequestLimitAndAcknowledgesDuplicateDelivery(t *testing.T) {
	store := &contractWebhookStore{}
	handler := webhookTestHandler(store, 128)
	oversized := `{"padding":"` + string(bytes.Repeat([]byte("x"), 256)) + `"}`
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, signedWebhookRequest(http.MethodPost, oversized, webhookTestSecret))
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request returned status %d, want 413", response.Code)
	}

	handler = webhookTestHandler(store, 50*1024)
	const event = `{"eventId":"duplicate-1","eventType":"VEHICLE_STATE","data":{"user":{"id":"user-1"},"vehicle":{"id":"vehicle-1"},"triggers":[{"code":"VEHICLE_STATE"}],"signals":[]},"meta":{"version":"4.0","webhookId":"webhook-1","deliveryId":"delivery-1","deliveredAt":1795651200000,"sequence":5}}`
	for i := 0; i < 2; i++ {
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, signedWebhookRequest(http.MethodPost, event, webhookTestSecret))
		if response.Code != http.StatusOK {
			t.Fatalf("duplicate delivery %d returned status %d", i+1, response.Code)
		}
	}
}

func TestWebhookVerifiesChallengeBeforeReturningChallengeHMAC(t *testing.T) {
	store := &contractWebhookStore{}
	handler := webhookTestHandler(store, 50*1024)
	const event = `{"eventId":"verify-1","eventType":"VERIFY","data":{"challenge":"challenge-value"},"meta":{"version":"4.0","webhookId":"webhook-1","deliveryId":"delivery-1","deliveredAt":1795651200000}}`
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, signedWebhookRequest(http.MethodPost, event, webhookTestSecret))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("VERIFY returned status/content type %d/%q", response.Code, response.Header().Get("Content-Type"))
	}
	var result struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(webhookTestSecret))
	_, _ = mac.Write([]byte("challenge-value"))
	if result.Challenge != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("VERIFY challenge HMAC = %q; want signed challenge", result.Challenge)
	}
	if len(store.notifications) != 0 {
		t.Fatal("VERIFY event was persisted as vehicle telemetry")
	}
}

func TestWebhookDoesNotAcknowledgeStorageFailure(t *testing.T) {
	store := &contractWebhookStore{err: errors.New("disk unavailable")}
	handler := webhookTestHandler(store, 50*1024)
	const event = `{"eventId":"storage-failure-1","eventType":"VEHICLE_STATE","data":{"user":{"id":"user-1"},"vehicle":{"id":"vehicle-1"},"triggers":[{"code":"VEHICLE_STATE"}],"signals":[]},"meta":{"version":"4.0","webhookId":"webhook-1","deliveryId":"delivery-1","deliveredAt":1795651200000,"sequence":1}}`
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, signedWebhookRequest(http.MethodPost, event, webhookTestSecret))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("storage failure returned status %d, want 503", response.Code)
	}
}
