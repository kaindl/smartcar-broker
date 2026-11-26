package ingress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"smartcar-broker/internal/broker"
)

const defaultMaxWebhookBodyBytes = 50 * 1024

// NotificationStore persists only validated, signature-authenticated events.
type NotificationStore interface {
	PersistNotification(context.Context, broker.Notification) error
}

// WebhookConfig contains the runtime dependencies for a Smartcar webhook
// endpoint. ManagementToken must be loaded from a protected secret source.
type WebhookConfig struct {
	ManagementToken string
	Store           NotificationStore
	MaxBodyBytes    int64
	Now             func() time.Time
}

type webhookHandler struct {
	managementToken []byte
	store           NotificationStore
	maxBodyBytes    int64
	now             func() time.Time
}

// NewWebhookHandler creates an HTTP handler for verified Smartcar v4 events.
func NewWebhookHandler(config WebhookConfig) http.Handler {
	maxBodyBytes := config.MaxBodyBytes
	if maxBodyBytes <= 0 || maxBodyBytes > defaultMaxWebhookBodyBytes {
		maxBodyBytes = defaultMaxWebhookBodyBytes
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	return &webhookHandler{
		managementToken: []byte(config.ManagementToken),
		store:           config.Store,
		maxBodyBytes:    maxBodyBytes,
		now:             now,
	}
}

func (h *webhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if len(h.managementToken) == 0 {
		http.Error(w, "webhook unavailable", http.StatusServiceUnavailable)
		return
	}
	signatures := r.Header.Values("SC-Signature")
	if len(signatures) != 1 {
		http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, h.maxBodyBytes+1))
	if err != nil {
		http.Error(w, "invalid webhook request", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > h.maxBodyBytes {
		http.Error(w, "webhook request too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !verifySignature(h.managementToken, body, signatures[0]) {
		http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
		return
	}

	receivedAt := h.now().UTC()
	if receivedAt.IsZero() || receivedAt.Before(time.Unix(0, 0)) {
		http.Error(w, "webhook unavailable", http.StatusServiceUnavailable)
		return
	}
	notification, eventType, challenge, err := parseWebhookEvent(body, receivedAt)
	if err != nil {
		http.Error(w, "malformed webhook event", http.StatusBadRequest)
		return
	}
	if eventType == "VERIFY" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Challenge string `json:"challenge"`
		}{Challenge: challengeSignature(h.managementToken, challenge)})
		return
	}
	if h.store == nil {
		http.Error(w, "webhook storage unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := h.store.PersistNotification(r.Context(), notification); err != nil {
		http.Error(w, "webhook storage unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func parseWebhookEvent(body []byte, receivedAt time.Time) (broker.Notification, string, string, error) {
	if !json.Valid(body) {
		return broker.Notification{}, "", "", errors.New("invalid JSON")
	}
	envelope, err := decodeJSONObject(body)
	if err != nil {
		return broker.Notification{}, "", "", err
	}
	eventIDText, err := requiredString(envelope, "eventId")
	if err != nil {
		return broker.Notification{}, "", "", err
	}
	eventID, err := broker.ParseEventID(eventIDText)
	if err != nil {
		return broker.Notification{}, "", "", err
	}
	eventType, err := requiredString(envelope, "eventType")
	if err != nil {
		return broker.Notification{}, "", "", err
	}
	data, err := requiredObject(envelope, "data")
	if err != nil {
		return broker.Notification{}, "", "", err
	}
	meta, err := requiredObject(envelope, "meta")
	if err != nil {
		return broker.Notification{}, "", "", err
	}
	if err := validateMetadata(meta); err != nil {
		return broker.Notification{}, "", "", err
	}
	rawJSON, err := broker.NewRawJSON(body)
	if err != nil {
		return broker.Notification{}, "", "", err
	}
	notification := broker.Notification{
		EventID:    eventID,
		ReceivedAt: receivedAt,
		JSONBytes:  rawJSON,
	}

	switch eventType {
	case "VERIFY":
		challenge, err := requiredString(data, "challenge")
		if err != nil {
			return broker.Notification{}, "", "", err
		}
		return notification, eventType, challenge, nil
	case "VEHICLE_STATE":
		if err := validateStateData(data); err != nil {
			return broker.Notification{}, "", "", err
		}
		vehicleID, err := requiredVehicleID(data)
		if err != nil {
			return broker.Notification{}, "", "", err
		}
		sequence, err := requiredSequence(meta)
		if err != nil {
			return broker.Notification{}, "", "", err
		}
		notification.VehicleID = vehicleID
		notification.Sequence = &sequence
		notification.ProcessingState = broker.NotificationAccepted
		return notification, eventType, "", nil
	case "VEHICLE_ERROR":
		if err := validateErrorData(data); err != nil {
			return broker.Notification{}, "", "", err
		}
		vehicleID, err := requiredVehicleID(data)
		if err != nil {
			return broker.Notification{}, "", "", err
		}
		notification.VehicleID = vehicleID
		notification.ProcessingState = broker.NotificationProviderError
		return notification, eventType, "", nil
	default:
		return broker.Notification{}, "", "", errors.New("unsupported webhook event type")
	}
}

func validateMetadata(meta map[string]json.RawMessage) error {
	version, err := requiredString(meta, "version")
	if err != nil || version != "4.0" {
		return errors.New("unsupported webhook version")
	}
	for _, field := range []string{"webhookId", "deliveryId"} {
		value, err := requiredString(meta, field)
		if err != nil {
			return err
		}
		if _, err := broker.ParseEventID(value); err != nil {
			return err
		}
	}
	raw, ok := meta["deliveredAt"]
	if !ok {
		return errors.New("missing delivery timestamp")
	}
	return validateDeliveredAt(raw)
}

func validateDeliveredAt(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("missing delivery timestamp")
	}
	if trimmed[0] == '"' {
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return err
		}
		if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
			return errors.New("invalid delivery timestamp")
		}
		return nil
	}
	value, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil || value < 0 {
		return errors.New("invalid delivery timestamp")
	}
	return nil
}

func validateStateData(data map[string]json.RawMessage) error {
	if _, err := requiredProviderUserID(data); err != nil {
		return err
	}
	if _, err := requiredVehicleID(data); err != nil {
		return err
	}
	triggers, err := requiredArray(data, "triggers")
	if err != nil {
		return err
	}
	for _, rawTrigger := range triggers {
		trigger, err := decodeJSONObject(rawTrigger)
		if err != nil {
			return err
		}
		code, err := requiredString(trigger, "code")
		if err != nil {
			return err
		}
		if _, err := broker.ParseSignalCode(code); err != nil {
			return err
		}
	}
	signals, err := requiredArray(data, "signals")
	if err != nil {
		return err
	}
	for _, rawSignal := range signals {
		signal, err := decodeJSONObject(rawSignal)
		if err != nil {
			return err
		}
		code, err := requiredString(signal, "code")
		if err != nil {
			return err
		}
		if _, err := broker.ParseSignalCode(code); err != nil {
			return err
		}
		for _, field := range []string{"body", "status", "meta"} {
			if raw, ok := signal[field]; ok {
				if _, err := decodeJSONObject(raw); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateErrorData(data map[string]json.RawMessage) error {
	if _, err := requiredProviderUserID(data); err != nil {
		return err
	}
	if _, err := requiredVehicleID(data); err != nil {
		return err
	}
	eventErrors, err := requiredArray(data, "errors")
	if err != nil {
		return err
	}
	for _, rawItem := range eventErrors {
		item, err := decodeJSONObject(rawItem)
		if err != nil {
			return err
		}
		if _, err := requiredString(item, "type"); err != nil {
			return err
		}
		state, err := requiredString(item, "state")
		if err != nil || (state != "ERROR" && state != "RESOLVED") {
			return errors.New("invalid provider error state")
		}
	}
	return nil
}

func requiredProviderUserID(data map[string]json.RawMessage) (broker.ProviderUserID, error) {
	user, err := requiredObject(data, "user")
	if err != nil {
		return broker.ProviderUserID{}, err
	}
	value, err := requiredString(user, "id")
	if err != nil {
		return broker.ProviderUserID{}, err
	}
	return broker.ParseProviderUserID(value)
}

func requiredVehicleID(data map[string]json.RawMessage) (broker.VehicleID, error) {
	vehicle, err := requiredObject(data, "vehicle")
	if err != nil {
		return broker.VehicleID{}, err
	}
	value, err := requiredString(vehicle, "id")
	if err != nil {
		return broker.VehicleID{}, err
	}
	return broker.ParseVehicleID(value)
}

func requiredSequence(meta map[string]json.RawMessage) (uint64, error) {
	raw, ok := meta["sequence"]
	if !ok {
		return 0, errors.New("missing event sequence")
	}
	value, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
	if err != nil || value < 0 {
		return 0, errors.New("invalid event sequence")
	}
	return uint64(value), nil
}

func requiredArray(values map[string]json.RawMessage, key string) ([]json.RawMessage, error) {
	raw, ok := values[key]
	if !ok {
		return nil, errors.New("missing event array")
	}
	var result []json.RawMessage
	if err := json.Unmarshal(raw, &result); err != nil || result == nil {
		return nil, errors.New("invalid event array")
	}
	return result, nil
}

func requiredObject(values map[string]json.RawMessage, key string) (map[string]json.RawMessage, error) {
	raw, ok := values[key]
	if !ok {
		return nil, errors.New("missing event object")
	}
	return decodeJSONObject(raw)
}

func decodeJSONObject(raw []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("expected JSON object")
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &result); err != nil || result == nil {
		return nil, errors.New("invalid JSON object")
	}
	return result, nil
}

func requiredString(values map[string]json.RawMessage, key string) (string, error) {
	raw, ok := values[key]
	if !ok {
		return "", errors.New("missing required string")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || strings.TrimSpace(value) == "" {
		return "", errors.New("invalid required string")
	}
	return value, nil
}
