package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"time"
)

type projectionDefinition struct {
	valueField string
	unit       string
	kind       projectionValueKind
}

type projectionValueKind uint8

const (
	projectionNumber projectionValueKind = iota
	projectionBoolean
)

var webhookProjectionDefinitions = map[string]projectionDefinition{
	"tractionbattery-stateofcharge": {valueField: "value", unit: "percent", kind: projectionNumber},
	"tractionbattery-range":         {valueField: "value", unit: "km", kind: projectionNumber},
	"charge-ischarging":             {valueField: "value", kind: projectionBoolean},
	"charge-chargelimits":           {valueField: "activeLimit", unit: "percent", kind: projectionNumber},
}

// ValidateStartupProjection checks a typed provider result before it reaches
// durable storage. The broker supplies the vehicle ID and observation time.
func ValidateStartupProjection(vehicleID VehicleID, projection SignalProjection) error {
	definition, ok := webhookProjectionDefinitions[projection.SignalCode.String()]
	if !ok || vehicleID.IsZero() || projection.VehicleID != vehicleID ||
		projection.Source != SignalSourceStartupRefresh || projection.Unit != definition.unit {
		return errors.New("startup signal has an invalid identity, source, or unit")
	}
	if projection.BrokerObservedTime.IsZero() || projection.BrokerObservedTime.Before(time.Unix(0, 0)) ||
		(projection.ProviderRetrievalTime != nil && projection.ProviderRetrievalTime.Before(time.Unix(0, 0))) {
		return errors.New("startup signal has an invalid observation time")
	}
	if projection.Error != "" {
		if _, err := ParseFailureCategory(string(projection.Error)); err != nil || projection.ValidatedValue != nil {
			return errors.New("startup signal has an invalid error")
		}
		return nil
	}
	if projection.ValidatedValue == nil ||
		!validProjectionValue(projection.ValidatedValue.Bytes(), definition.kind, projection.SignalCode.String()) {
		return errors.New("startup signal has an invalid value")
	}
	return nil
}

// ProjectStartupSignal maps a supported Smartcar v3 signal using the same
// value and unit rules as webhook projections. Unsupported codes are ignored.
func ProjectStartupSignal(vehicleID VehicleID, codeText, status string, body json.RawMessage, retrievedAt *time.Time, observedAt time.Time) (SignalProjection, bool) {
	definition, recognized := webhookProjectionDefinitions[codeText]
	if !recognized {
		return SignalProjection{}, false
	}
	code, err := ParseSignalCode(codeText)
	if err != nil {
		return SignalProjection{}, false
	}
	projection := SignalProjection{
		VehicleID: vehicleID, SignalCode: code, Unit: definition.unit,
		ProviderRetrievalTime: retrievedAt, BrokerObservedTime: observedAt.UTC(),
		Source: SignalSourceStartupRefresh,
	}
	if status == "ERROR" || status == "UNAVAILABLE" {
		projection.Error = FailureProviderUnavailable
		return projection, true
	}
	if status != "SUCCESS" {
		projection.Error = FailureProviderInvalidData
		return projection, true
	}
	fields, ok := decodeObject(body)
	if !ok {
		projection.Error = FailureProviderInvalidData
		return projection, true
	}
	if definition.kind == projectionNumber {
		unit, valid := decodeString(fields["unit"])
		if !valid || unit != definition.unit {
			projection.Error = FailureProviderInvalidData
			return projection, true
		}
	} else if _, present := fields["unit"]; present {
		projection.Error = FailureProviderInvalidData
		return projection, true
	}
	raw := fields[definition.valueField]
	if !validProjectionValue(raw, definition.kind, codeText) {
		projection.Error = FailureProviderInvalidData
		return projection, true
	}
	value, err := ParseValidatedValue(raw)
	if err != nil {
		projection.Error = FailureProviderInvalidData
		return projection, true
	}
	projection.ValidatedValue = &value
	return projection, true
}

// ProjectWebhookSignals extracts only the documented core telemetry fields
// from an authenticated VEHICLE_STATE event. Invalid individual signal values
// are omitted without modifying the original event JSON.
func ProjectWebhookSignals(notification Notification) ([]SignalProjection, error) {
	if notification.VehicleID.IsZero() {
		return nil, errors.New("signal projection requires a vehicle ID")
	}
	if notification.ReceivedAt.IsZero() || notification.ReceivedAt.Before(time.Unix(0, 0)) {
		return nil, errors.New("signal projection requires a valid broker observation time")
	}
	event := notification.JSONBytes.Bytes()
	if len(event) == 0 || !json.Valid(event) {
		return nil, errors.New("signal projection requires a valid raw event")
	}
	var envelope struct {
		EventType string `json:"eventType"`
		Data      struct {
			Vehicle struct {
				ID string `json:"id"`
			} `json:"vehicle"`
			Signals []json.RawMessage `json:"signals"`
		} `json:"data"`
	}
	if err := json.Unmarshal(event, &envelope); err != nil || envelope.EventType != "VEHICLE_STATE" {
		return nil, errors.New("signal projection requires a VEHICLE_STATE event")
	}
	if envelope.Data.Vehicle.ID != notification.VehicleID.String() {
		return nil, errors.New("signal projection vehicle does not match the event")
	}
	if envelope.Data.Signals == nil {
		return nil, errors.New("state event has no signal array")
	}

	selected := make(map[string]SignalProjection)
	for _, rawSignal := range envelope.Data.Signals {
		projection, ok := projectWebhookSignal(notification, rawSignal)
		if !ok {
			continue
		}
		code := projection.SignalCode.String()
		existing, found := selected[code]
		if !found || preferSignalProjection(projection, existing) {
			selected[code] = projection
		}
	}

	codes := make([]string, 0, len(selected))
	for code := range selected {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	result := make([]SignalProjection, 0, len(codes))
	for _, code := range codes {
		result = append(result, selected[code])
	}
	return result, nil
}

func projectWebhookSignal(notification Notification, rawSignal json.RawMessage) (SignalProjection, bool) {
	signal, ok := decodeObject(rawSignal)
	if !ok {
		return SignalProjection{}, false
	}
	codeText, ok := decodeString(signal["code"])
	if !ok {
		return SignalProjection{}, false
	}
	definition, recognized := webhookProjectionDefinitions[codeText]
	if !recognized {
		return SignalProjection{}, false
	}
	code, err := ParseSignalCode(codeText)
	if err != nil {
		return SignalProjection{}, false
	}
	projection := SignalProjection{
		VehicleID:          notification.VehicleID,
		SignalCode:         code,
		Unit:               definition.unit,
		BrokerObservedTime: notification.ReceivedAt.UTC(),
		Source:             SignalSourceWebhook,
	}
	providerTime, validTime := webhookSignalRetrievalTime(signal["meta"])
	if validTime {
		projection.ProviderRetrievalTime = providerTime
	}
	invalid := func() (SignalProjection, bool) {
		projection.Error = FailureProviderInvalidData
		return projection, true
	}
	if !validTime {
		return invalid()
	}
	body, ok := decodeObject(signal["body"])
	if !ok {
		return invalid()
	}
	// A status object represents a signal-level provider error. The raw event
	// is retained by the notification store, but it must not replace good data.
	if _, hasStatus := signal["status"]; hasStatus {
		return invalid()
	}
	if definition.kind == projectionNumber {
		unit, ok := decodeString(body["unit"])
		if !ok || unit != definition.unit {
			return invalid()
		}
	} else if _, hasUnit := body["unit"]; hasUnit {
		return invalid()
	}

	valueBytes, ok := body[definition.valueField]
	if !ok {
		return invalid()
	}
	if !validProjectionValue(valueBytes, definition.kind, codeText) {
		return invalid()
	}
	value, err := ParseValidatedValue(valueBytes)
	if err != nil {
		return invalid()
	}
	projection.ValidatedValue = &value
	return projection, true
}

func validProjectionValue(raw json.RawMessage, kind projectionValueKind, code string) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return false
	}
	switch kind {
	case projectionBoolean:
		_, ok := value.(bool)
		return ok
	case projectionNumber:
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		float, err := strconv.ParseFloat(string(number), 64)
		if err != nil || math.IsNaN(float) || math.IsInf(float, 0) {
			return false
		}
		switch code {
		case "tractionbattery-stateofcharge", "charge-chargelimits":
			return float >= 0 && float <= 100
		case "tractionbattery-range":
			return float >= 0
		default:
			return false
		}
	default:
		return false
	}
}

func webhookSignalRetrievalTime(raw json.RawMessage) (*time.Time, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	meta, ok := decodeObject(raw)
	if !ok {
		return nil, false
	}
	value, exists := meta["retrievedAt"]
	if !exists {
		return nil, true
	}
	millis, err := strconv.ParseInt(string(bytes.TrimSpace(value)), 10, 64)
	if err != nil || millis < 0 {
		return nil, false
	}
	result := time.UnixMilli(millis).UTC()
	return &result, true
}

func signalObservationTime(projection SignalProjection) time.Time {
	if projection.ProviderRetrievalTime != nil {
		return projection.ProviderRetrievalTime.UTC()
	}
	return projection.BrokerObservedTime.UTC()
}

func preferSignalProjection(candidate, existing SignalProjection) bool {
	candidateValid := candidate.ValidatedValue != nil
	existingValid := existing.ValidatedValue != nil
	if candidateValid != existingValid {
		return candidateValid
	}
	return signalObservationTime(candidate).After(signalObservationTime(existing))
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &result); err != nil || result == nil {
		return nil, false
	}
	return result, true
}

func decodeString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || value == "" {
		return "", false
	}
	return value, true
}
