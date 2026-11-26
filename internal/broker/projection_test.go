package broker

import (
	"bytes"
	"testing"
	"time"
)

func TestProjectWebhookSignalsValidatesAndMapsCoreTelemetry(t *testing.T) {
	const payload = `{"eventId":"projection-event","eventType":"VEHICLE_STATE","data":{"vehicle":{"id":"projection-vehicle"},"signals":[{"code":"tractionbattery-stateofcharge","body":{"value":81.25,"unit":"percent"},"meta":{"retrievedAt":1795651199000}},{"code":"tractionbattery-range","body":{"value":340,"unit":"km"},"meta":{"retrievedAt":1795651198000}},{"code":"charge-ischarging","body":{"value":true},"meta":{"retrievedAt":1795651197000}},{"code":"charge-chargelimits","body":{"activeLimit":90,"unit":"percent"}},{"code":"unknown-signal","body":{"value":"preserve"}}]}}`
	vehicleID, err := ParseVehicleID("projection-vehicle")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := NewRawJSON([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	receivedAt := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	projections, err := ProjectWebhookSignals(Notification{
		VehicleID:  vehicleID,
		ReceivedAt: receivedAt,
		JSONBytes:  raw,
	})
	if err != nil {
		t.Fatalf("project valid event: %v", err)
	}
	if len(projections) != 4 {
		t.Fatalf("got %d projections, want 4 recognized telemetry signals", len(projections))
	}
	want := map[string]string{
		"tractionbattery-stateofcharge": "81.25",
		"tractionbattery-range":         "340",
		"charge-ischarging":             "true",
		"charge-chargelimits":           "90",
	}
	for _, projection := range projections {
		code := projection.SignalCode.String()
		if got := string(projection.ValidatedValue.Bytes()); got != want[code] {
			t.Errorf("%s value = %s, want %s", code, got, want[code])
		}
		if projection.Source != SignalSourceWebhook || projection.BrokerObservedTime != receivedAt {
			t.Errorf("%s source or broker observation time is incorrect: %+v", code, projection)
		}
		if code == "charge-chargelimits" && projection.ProviderRetrievalTime != nil {
			t.Errorf("signal without retrieval time unexpectedly has one: %+v", projection.ProviderRetrievalTime)
		}
		if code == "tractionbattery-stateofcharge" {
			wantTime := time.UnixMilli(1795651199000).UTC()
			if projection.ProviderRetrievalTime == nil || !projection.ProviderRetrievalTime.Equal(wantTime) {
				t.Errorf("provider retrieval time = %v, want %v", projection.ProviderRetrievalTime, wantTime)
			}
		}
	}
	if !bytes.Equal(raw.Bytes(), []byte(payload)) {
		t.Fatal("projection modified the authenticated raw event")
	}
}

func TestProjectWebhookSignalsRejectsInvalidKnownValuesWithoutFailingRawEvent(t *testing.T) {
	const payload = `{"eventId":"projection-event-invalid","eventType":"VEHICLE_STATE","data":{"vehicle":{"id":"projection-vehicle"},"signals":[{"code":"tractionbattery-stateofcharge","body":{"value":101,"unit":"percent"}},{"code":"tractionbattery-range","body":{"value":10,"unit":"miles"}},{"code":"charge-ischarging","body":{"value":"true"}},{"code":"charge-chargelimits","body":{"activeLimit":80,"unit":"percent"},"status":{"value":"ERROR"}}]}}`
	vehicleID, _ := ParseVehicleID("projection-vehicle")
	raw, err := NewRawJSON([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	projections, err := ProjectWebhookSignals(Notification{
		VehicleID:  vehicleID,
		ReceivedAt: time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC),
		JSONBytes:  raw,
	})
	if err != nil {
		t.Fatalf("invalid individual signals should not invalidate raw event: %v", err)
	}
	if len(projections) != 4 {
		t.Fatalf("got %d invalid-signal records, want 4 sanitized per-signal errors", len(projections))
	}
	for _, projection := range projections {
		if projection.ValidatedValue != nil || projection.Error != FailureProviderInvalidData {
			t.Errorf("invalid signal did not produce a sanitized unavailable record: %+v", projection)
		}
	}
	if !bytes.Contains(raw.Bytes(), []byte(`"value":101`)) {
		t.Fatal("invalid signal data was removed from the original raw event")
	}
}

func TestProjectWebhookSignalsFallsBackToReceiptTimeAndRejectsMismatchedVehicle(t *testing.T) {
	const payload = `{"eventId":"projection-event-time","eventType":"VEHICLE_STATE","data":{"vehicle":{"id":"projection-vehicle"},"signals":[{"code":"charge-ischarging","body":{"value":false}}]}}`
	vehicleID, _ := ParseVehicleID("projection-vehicle")
	raw, err := NewRawJSON([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	receivedAt := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	projections, err := ProjectWebhookSignals(Notification{
		VehicleID:  vehicleID,
		ReceivedAt: receivedAt,
		JSONBytes:  raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(projections) != 1 || projections[0].ProviderRetrievalTime != nil ||
		projections[0].BrokerObservedTime != receivedAt {
		t.Fatalf("missing provider timestamp did not fall back to receipt time: %+v", projections)
	}

	otherVehicleID, _ := ParseVehicleID("other-vehicle")
	if _, err := ProjectWebhookSignals(Notification{
		VehicleID:  otherVehicleID,
		ReceivedAt: receivedAt,
		JSONBytes:  raw,
	}); err == nil {
		t.Fatal("event vehicle ID mismatch was accepted")
	}
}
