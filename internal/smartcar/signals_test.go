package smartcar

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestFetchSignalsFollowsValidatedPagesAndProjectsCoreTelemetry(t *testing.T) {
	var pages []string
	client, _ := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			_, _ = w.Write([]byte(`{"access_token":"token","token_type":"Bearer","expires_in":3600}`))
			return
		}
		if r.URL.Path != "/v3/vehicles/vehicle-1/signals" || r.Header.Get("sc-user-id") != "user-1" ||
			r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("unexpected signal request: %s %s", r.Method, r.URL.Path)
		}
		page := r.URL.Query().Get("page[number]")
		pages = append(pages, page)
		signals := []map[string]any{}
		switch page {
		case "1":
			signals = append(signals,
				testSignal("tractionbattery-stateofcharge", map[string]any{"value": 78, "unit": "percent"}, "SUCCESS"),
				testSignal("tractionbattery-range", map[string]any{"value": 220, "unit": "km"}, "SUCCESS"))
		case "2":
			signals = append(signals,
				testSignal("charge-ischarging", map[string]any{"value": true}, "SUCCESS"),
				testSignal("charge-chargelimits", map[string]any{"activeLimit": 80, "unit": "percent"}, "SUCCESS"))
		default:
			t.Errorf("unexpected page %q", page)
		}
		_ = json.NewEncoder(w).Encode(signalPage("vehicle-1", page, 2, 4, signals))
	}))
	projections, err := client.FetchSignals(context.Background(), "user-1", "vehicle-1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pages, ",") != "1,2" || len(projections) != 4 {
		t.Fatalf("unexpected pages or projection count: pages=%v count=%d", pages, len(projections))
	}
	values := map[string]string{}
	for _, projection := range projections {
		if projection.ValidatedValue == nil || projection.ProviderRetrievalTime == nil ||
			projection.Source != "startup_refresh" {
			t.Fatalf("invalid projection: %+v", projection)
		}
		values[projection.SignalCode.String()] = string(projection.ValidatedValue.Bytes())
	}
	for code, want := range map[string]string{
		"tractionbattery-stateofcharge": "78", "tractionbattery-range": "220",
		"charge-ischarging": "true", "charge-chargelimits": "80",
	} {
		if values[code] != want {
			t.Errorf("%s = %q, want %q", code, values[code], want)
		}
	}
}

func TestFetchSignalsRejectsInvalidPagesAndReportsInvalidSignals(t *testing.T) {
	badTime := testSignal("tractionbattery-stateofcharge", map[string]any{"value": 50, "unit": "percent"}, "SUCCESS")
	badTime["meta"] = map[string]any{"retrievedAt": "not-a-time"}
	for _, tt := range []struct {
		name        string
		page        map[string]any
		wantFailure bool
	}{
		{"wrong vehicle", signalPage("other", "1", 1, 1, []map[string]any{testSignal("tractionbattery-stateofcharge", map[string]any{"value": 50, "unit": "percent"}, "SUCCESS")}), true},
		{"invalid pagination", signalPage("vehicle-1", "2", 1, 1, []map[string]any{testSignal("tractionbattery-stateofcharge", map[string]any{"value": 50, "unit": "percent"}, "SUCCESS")}), true},
		{"invalid retrieval time", signalPage("vehicle-1", "1", 1, 1, []map[string]any{badTime}), true},
		{"invalid value", signalPage("vehicle-1", "1", 1, 1, []map[string]any{testSignal("tractionbattery-stateofcharge", map[string]any{"value": 101, "unit": "percent"}, "SUCCESS")}), false},
		{"invalid unit", signalPage("vehicle-1", "1", 1, 1, []map[string]any{testSignal("tractionbattery-range", map[string]any{"value": 100, "unit": "miles"}, "SUCCESS")}), false},
		{"unavailable signal", signalPage("vehicle-1", "1", 1, 1, []map[string]any{testSignal("tractionbattery-stateofcharge", nil, "UNAVAILABLE")}), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, _ := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					_, _ = w.Write([]byte(`{"access_token":"token","token_type":"Bearer","expires_in":3600}`))
					return
				}
				_ = json.NewEncoder(w).Encode(tt.page)
			}))
			projections, err := client.FetchSignals(context.Background(), "user-1", "vehicle-1")
			if tt.wantFailure {
				if err == nil {
					t.Fatal("invalid provider page was accepted")
				}
			} else if err != nil || len(projections) != 1 || projections[0].ValidatedValue != nil || projections[0].Error == "" {
				t.Fatalf("individual signal failure was not represented safely: %+v, %v", projections, err)
			}
		})
	}
}

func TestFetchSignalsRejectsPathLikeVehicleIDsBeforeRequests(t *testing.T) {
	requests := 0
	client, _ := testClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests++
	}))
	for _, id := range []string{"..", "../other", "nested/vehicle", `nested\vehicle`} {
		if _, err := client.FetchSignals(context.Background(), "user-1", id); err == nil {
			t.Errorf("accepted unsafe vehicle ID %q", id)
		}
	}
	if requests != 0 {
		t.Fatal("sent provider requests for invalid vehicle IDs")
	}
}

func testSignal(code string, body map[string]any, status string) map[string]any {
	return map[string]any{
		"id": code, "type": "signal",
		"attributes": map[string]any{"code": code, "name": code, "group": "test", "status": map[string]any{"value": status}, "body": body},
		"meta":       map[string]any{"retrievedAt": "2026-11-26T12:00:00Z"},
		"links":      map[string]any{"self": "https://example.invalid/signal"},
	}
}

func signalPage(vehicleID, page string, size, total int, signals []map[string]any) map[string]any {
	var pageNumber int
	_, _ = fmt.Sscan(page, &pageNumber)
	return map[string]any{
		"data":  signals,
		"meta":  map[string]any{"pageNumber": pageNumber, "pageSize": size, "totalCount": total},
		"links": map[string]any{"self": "https://example.invalid/signals"},
		"included": map[string]any{"vehicle": map[string]any{
			"id": vehicleID, "type": "vehicle", "attributes": map[string]any{"make": "test", "model": "test", "year": 2024},
			"links": map[string]any{"self": "https://example.invalid/vehicle"},
		}},
	}
}
