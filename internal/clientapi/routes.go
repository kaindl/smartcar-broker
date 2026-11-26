package clientapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"time"

	"smartcar-broker/internal/broker"
)

type apiRoutes struct {
	db  *sql.DB
	now func() time.Time
}

var errVehicleNotRegistered = errors.New("vehicle is not registered")

type observationResponse struct {
	VehicleID   string           `json:"vehicleId"`
	Status      string           `json:"status"`
	ObservedAt  *time.Time       `json:"observedAt"`
	AgeSeconds  *int64           `json:"ageSeconds"`
	Stale       *bool            `json:"stale"`
	LastFailure *failureResponse `json:"lastFailure"`
}

type failureResponse struct {
	Category string    `json:"category"`
	At       time.Time `json:"at"`
}

type rawResponse struct {
	observationResponse
	Payload json.RawMessage `json:"payload"`
}

type numberSignalResponse struct {
	Value      float64   `json:"value"`
	ObservedAt time.Time `json:"observedAt"`
	AgeSeconds int64     `json:"ageSeconds"`
	Stale      bool      `json:"stale"`
	Source     string    `json:"source"`
}

type booleanSignalResponse struct {
	Value      bool      `json:"value"`
	ObservedAt time.Time `json:"observedAt"`
	AgeSeconds int64     `json:"ageSeconds"`
	Stale      bool      `json:"stale"`
	Source     string    `json:"source"`
}

type evccResponse struct {
	observationResponse
	ChargeLevelPercent *numberSignalResponse  `json:"chargeLevelPercent"`
	RangeKM            *numberSignalResponse  `json:"rangeKm"`
	Charging           *booleanSignalResponse `json:"charging"`
	ChargeLimitPercent *numberSignalResponse  `json:"chargeLimitPercent"`
}

// NewRoutes returns cached-read API routes protected by application bearer
// tokens. It performs no provider requests.
func NewRoutes(db *sql.DB, now func() time.Time) http.Handler {
	if now == nil {
		now = time.Now
	}
	routes := &apiRoutes{db: db, now: now}
	mux := http.NewServeMux()
	auth := AppTokenAuth(db)
	mux.Handle("GET /api/v1/vehicles", auth(http.HandlerFunc(routes.listVehicles)))
	mux.Handle("GET /api/v1/vehicles/{vehicleId}/raw", auth(http.HandlerFunc(routes.rawVehicle)))
	mux.Handle("GET /api/v1/vehicles/{vehicleId}/evcc", auth(http.HandlerFunc(routes.evccVehicle)))
	return mux
}

func (a *apiRoutes) listVehicles(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `
		SELECT provider_vehicle_id FROM managed_vehicles
		WHERE registered = 1 ORDER BY provider_vehicle_id
	`)
	if err != nil {
		writeUnavailable(w)
		return
	}
	defer rows.Close()
	vehicles := make([]struct {
		ID string `json:"id"`
	}, 0)
	for rows.Next() {
		var rawID string
		if err := rows.Scan(&rawID); err != nil {
			writeUnavailable(w)
			return
		}
		id, err := broker.ParseVehicleID(rawID)
		if err != nil {
			writeUnavailable(w)
			return
		}
		vehicles = append(vehicles, struct {
			ID string `json:"id"`
		}{ID: id.String()})
	}
	if err := rows.Err(); err != nil {
		writeUnavailable(w)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Vehicles any `json:"vehicles"`
	}{Vehicles: vehicles})
}

func (a *apiRoutes) rawVehicle(w http.ResponseWriter, r *http.Request) {
	vehicleID, err := a.registeredVehicleID(r)
	if errors.Is(err, errVehicleNotRegistered) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeUnavailable(w)
		return
	}
	threshold, err := freshnessThreshold(r.Context(), a.db)
	if err != nil {
		writeUnavailable(w)
		return
	}
	failure, err := lastVehicleFailure(r.Context(), a.db, vehicleID)
	if err != nil {
		writeUnavailable(w)
		return
	}
	response := rawResponse{observationResponse: observationResponse{
		VehicleID:   vehicleID,
		Status:      "no_data",
		LastFailure: failure,
	}}
	var receipt sql.NullInt64
	var rawJSON []byte
	err = a.db.QueryRowContext(r.Context(), `
		SELECT receipt_time, raw_json FROM raw_snapshots WHERE vehicle_id = ?
	`, vehicleID).Scan(&receipt, &rawJSON)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, http.StatusOK, response)
		return
	case err != nil:
		writeUnavailable(w)
		return
	}
	if !receipt.Valid || receipt.Int64 < 0 || !json.Valid(rawJSON) {
		writeUnavailable(w)
		return
	}
	observedAt := time.UnixMilli(receipt.Int64).UTC()
	ageSeconds, stale, err := observationAge(a.now(), observedAt, threshold)
	if err != nil {
		writeUnavailable(w)
		return
	}
	response.Status = "available"
	response.ObservedAt = &observedAt
	response.AgeSeconds = &ageSeconds
	response.Stale = &stale
	response.Payload = json.RawMessage(rawJSON)
	writeJSON(w, http.StatusOK, response)
}

func (a *apiRoutes) evccVehicle(w http.ResponseWriter, r *http.Request) {
	vehicleID, err := a.registeredVehicleID(r)
	if errors.Is(err, errVehicleNotRegistered) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeUnavailable(w)
		return
	}
	threshold, err := freshnessThreshold(r.Context(), a.db)
	if err != nil {
		writeUnavailable(w)
		return
	}
	failure, err := lastVehicleFailure(r.Context(), a.db, vehicleID)
	if err != nil {
		writeUnavailable(w)
		return
	}
	result := evccResponse{observationResponse: observationResponse{
		VehicleID:   vehicleID,
		Status:      "no_data",
		LastFailure: failure,
	}}
	rows, err := a.db.QueryContext(r.Context(), `
		SELECT signal_code, validated_value, provider_retrieval_time,
		       broker_observed_time, source, error
		FROM signal_projections WHERE vehicle_id = ?
	`, vehicleID)
	if err != nil {
		writeUnavailable(w)
		return
	}
	defer rows.Close()
	now := a.now()
	for rows.Next() {
		var (
			code           string
			validatedValue sql.NullString
			providerAt     sql.NullInt64
			brokerAt       int64
			source         string
			signalError    sql.NullString
		)
		if err := rows.Scan(&code, &validatedValue, &providerAt, &brokerAt, &source, &signalError); err != nil {
			writeUnavailable(w)
			return
		}
		if !validatedValue.Valid || brokerAt < 0 || source != "webhook" && source != "startup_refresh" {
			continue
		}
		observedAt := time.UnixMilli(brokerAt).UTC()
		if providerAt.Valid {
			if providerAt.Int64 < 0 {
				continue
			}
			observedAt = time.UnixMilli(providerAt.Int64).UTC()
		}
		ageSeconds, stale, err := observationAge(now, observedAt, threshold)
		if err != nil {
			writeUnavailable(w)
			return
		}
		switch code {
		case "tractionbattery-stateofcharge":
			value, ok := decodeNumberSignal(validatedValue.String)
			if ok {
				result.ChargeLevelPercent = &numberSignalResponse{value, observedAt, ageSeconds, stale, source}
			}
		case "tractionbattery-range":
			value, ok := decodeNumberSignal(validatedValue.String)
			if ok {
				result.RangeKM = &numberSignalResponse{value, observedAt, ageSeconds, stale, source}
			}
		case "charge-ischarging":
			value, ok := decodeBooleanSignal(validatedValue.String)
			if ok {
				result.Charging = &booleanSignalResponse{value, observedAt, ageSeconds, stale, source}
			}
		case "charge-chargelimits":
			value, ok := decodeNumberSignal(validatedValue.String)
			if ok {
				result.ChargeLimitPercent = &numberSignalResponse{value, observedAt, ageSeconds, stale, source}
			}
		}
	}
	if err := rows.Err(); err != nil {
		writeUnavailable(w)
		return
	}
	if result.ChargeLevelPercent != nil || result.RangeKM != nil ||
		result.Charging != nil || result.ChargeLimitPercent != nil {
		result.Status = "available"
		observedAt := newestSignalTime(result)
		ageSeconds, stale, err := observationAge(now, observedAt, threshold)
		if err != nil {
			writeUnavailable(w)
			return
		}
		result.ObservedAt = &observedAt
		result.AgeSeconds = &ageSeconds
		result.Stale = &stale
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *apiRoutes) registeredVehicleID(r *http.Request) (string, error) {
	id, err := broker.ParseVehicleID(r.PathValue("vehicleId"))
	if err != nil {
		return "", errVehicleNotRegistered
	}
	if a.db == nil {
		return "", errors.New("client API storage is unavailable")
	}
	var registered int
	err = a.db.QueryRowContext(r.Context(), `
		SELECT registered FROM managed_vehicles WHERE provider_vehicle_id = ?
	`, id.String()).Scan(&registered)
	if errors.Is(err, sql.ErrNoRows) || err == nil && registered != 1 {
		return "", errVehicleNotRegistered
	}
	if err != nil {
		return "", errors.New("client API storage is unavailable")
	}
	return id.String(), nil
}

func freshnessThreshold(ctx context.Context, db *sql.DB) (int64, error) {
	if db == nil {
		return 0, errors.New("client API storage is unavailable")
	}
	var threshold int64
	if err := db.QueryRowContext(ctx, `
		SELECT freshness_threshold_seconds
		FROM startup_refresh_configuration WHERE id = 1
	`).Scan(&threshold); err != nil || threshold <= 0 {
		return 0, errors.New("freshness threshold is unavailable")
	}
	return threshold, nil
}

func observationAge(now, observedAt time.Time, threshold int64) (int64, bool, error) {
	if now.IsZero() || now.Before(time.Unix(0, 0)) ||
		observedAt.IsZero() || observedAt.Before(time.Unix(0, 0)) || threshold <= 0 {
		return 0, false, errors.New("invalid observation metadata")
	}
	age := now.Sub(observedAt)
	if age < 0 {
		age = 0
	}
	seconds := int64(age / time.Second)
	return seconds, seconds > threshold, nil
}

func lastVehicleFailure(ctx context.Context, db *sql.DB, vehicleID string) (*failureResponse, error) {
	scope := "vehicle:" + vehicleID
	if len(scope) > 120 {
		digest := sha256.Sum256([]byte(vehicleID))
		scope = "vehicle:sha256:" + hex.EncodeToString(digest[:])
	}
	var category string
	var occurredAt int64
	err := db.QueryRowContext(ctx, `
		SELECT sanitized_category, occurred_at FROM failure_states WHERE scope = ?
	`, scope).Scan(&category, &occurredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || occurredAt < 0 {
		return nil, errors.New("vehicle failure state is unavailable")
	}
	if _, err := broker.ParseFailureCategory(category); err != nil {
		return nil, errors.New("vehicle failure state is invalid")
	}
	at := time.UnixMilli(occurredAt).UTC()
	return &failureResponse{Category: category, At: at}, nil
}

func decodeNumberSignal(raw string) (float64, bool) {
	var value float64
	if err := json.Unmarshal([]byte(raw), &value); err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

func decodeBooleanSignal(raw string) (bool, bool) {
	var value bool
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return false, false
	}
	return value, true
}

func newestSignalTime(response evccResponse) time.Time {
	var newest time.Time
	for _, observed := range []*time.Time{
		signalTime(response.ChargeLevelPercent),
		signalTime(response.RangeKM),
		boolSignalTime(response.Charging),
		signalTime(response.ChargeLimitPercent),
	} {
		if observed != nil && observed.After(newest) {
			newest = *observed
		}
	}
	return newest.UTC()
}

func signalTime(signal *numberSignalResponse) *time.Time {
	if signal == nil {
		return nil
	}
	value := signal.ObservedAt
	return &value
}

func boolSignalTime(signal *booleanSignalResponse) *time.Time {
	if signal == nil {
		return nil
	}
	value := signal.ObservedAt
	return &value
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeUnavailable(w http.ResponseWriter) {
	http.Error(w, "service unavailable", http.StatusServiceUnavailable)
}
