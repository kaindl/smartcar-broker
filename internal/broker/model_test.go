package broker

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestParseVehicleIDValidatesBoundaryInput(t *testing.T) {
	if _, err := ParseVehicleID("vehicle_123"); err != nil {
		t.Fatalf("valid provider ID rejected: %v", err)
	}
	for _, value := range []string{"", " vehicle_123", "vehicle\n123"} {
		if _, err := ParseVehicleID(value); err == nil {
			t.Errorf("ParseVehicleID(%q) succeeded, want validation error", value)
		}
	}
}

func TestConnectionIDIsRestrictedToSingleton(t *testing.T) {
	id, err := ParseConnectionID("primary")
	if err != nil {
		t.Fatal(err)
	}
	if id.String() != "primary" {
		t.Fatalf("connection ID = %q, want primary", id.String())
	}
	if _, err := ParseConnectionID("second-connection"); err == nil {
		t.Fatal("unexpected second provider connection accepted")
	}
}

func TestParseRedirectURIRequiresPrivateHTTPSForm(t *testing.T) {
	if _, err := ParseRedirectURI("https://broker.example.invalid/ui/connect/callback"); err != nil {
		t.Fatalf("valid HTTPS redirect rejected: %v", err)
	}
	for _, value := range []string{
		"http://broker.example.invalid/callback",
		"https://user:password@broker.example.invalid/callback",
		"https://broker.example.invalid/callback#fragment",
		"/relative/callback",
	} {
		if _, err := ParseRedirectURI(value); err == nil {
			t.Errorf("ParseRedirectURI(%q) succeeded, want validation error", value)
		}
	}
}

func TestRawJSONPreservesBytesAndOwnsItsBuffer(t *testing.T) {
	input := []byte(`{"number":1.2300,"unknown":{"kept":true}}`)
	raw, err := NewRawJSON(input)
	if err != nil {
		t.Fatal(err)
	}
	input[0] = '['

	if got := raw.Bytes(); !bytes.Equal(got, []byte(`{"number":1.2300,"unknown":{"kept":true}}`)) {
		t.Fatalf("raw JSON changed after caller buffer mutation: %s", got)
	}
	got, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte(`{"number":1.2300,"unknown":{"kept":true}}`)) {
		t.Fatalf("marshaled raw JSON = %s", got)
	}
}

func TestParseValidatedValueAcceptsOnlyJSONScalars(t *testing.T) {
	for _, input := range []string{"82.5", "true", `"READY"`} {
		value, err := ParseValidatedValue([]byte(input))
		if err != nil {
			t.Errorf("ParseValidatedValue(%s): %v", input, err)
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(encoded, []byte(input)) {
			t.Errorf("round trip = %s, want %s", encoded, input)
		}
	}
	for _, input := range []string{`null`, `[]`, `{"value":1}`, `1e10000`, `not-json`} {
		if _, err := ParseValidatedValue([]byte(input)); err == nil {
			t.Errorf("ParseValidatedValue(%s) succeeded, want validation error", input)
		}
	}
}

func TestFreshnessThresholdMustBePositive(t *testing.T) {
	if _, err := NewFreshnessThresholdSeconds(300); err != nil {
		t.Fatalf("valid threshold rejected: %v", err)
	}
	for _, value := range []int64{0, -1} {
		if _, err := NewFreshnessThresholdSeconds(value); err == nil {
			t.Errorf("threshold %d succeeded, want validation error", value)
		}
	}
}

func TestFailureCategoryRejectsUntrustedText(t *testing.T) {
	if _, err := ParseFailureCategory("provider_unavailable"); err != nil {
		t.Fatalf("known category rejected: %v", err)
	}
	for _, value := range []string{"", "provider token=secret", "unknown remote error"} {
		if _, err := ParseFailureCategory(value); err == nil {
			t.Errorf("ParseFailureCategory(%q) succeeded, want validation error", value)
		}
	}
}
