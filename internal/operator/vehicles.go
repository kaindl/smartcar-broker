package operator

import (
	"context"
	"errors"
	"net/http"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/smartcar"
)

// VehicleDiscoverer retrieves provider-connected vehicle metadata without
// requesting vehicle telemetry.
type VehicleDiscoverer interface {
	ListVehicles(context.Context, string) ([]smartcar.Vehicle, error)
}

type vehiclePageRow struct {
	ID             string
	Make           string
	Model          string
	Year           int
	PowertrainType string
	Registered     bool
}

func (u *uiRoutes) registerVehicle(w http.ResponseWriter, r *http.Request) {
	if _, ok := u.authenticate(w, r); !ok {
		return
	}
	if err := parseOperatorForm(w, r); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !u.validFormCSRF(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	vehicleID, err := parseVehicleFormID(r)
	if err != nil {
		http.Error(w, "invalid vehicle ID", http.StatusBadRequest)
		return
	}
	connection, err := broker.GetConnection(r.Context(), u.db)
	if err != nil || connection.State != broker.ConnectionActive {
		u.recordVehicleFailure(r.Context(), "vehicle_management", broker.FailureAuthenticationFailed)
		http.Redirect(w, r, "/ui?vehicle=error", http.StatusSeeOther)
		return
	}
	providerVehicles, err := u.discoverVehicles(r.Context(), connection.ProviderUserID.String())
	if err != nil {
		http.Redirect(w, r, "/ui?vehicle=error", http.StatusSeeOther)
		return
	}
	connected := false
	for _, vehicle := range providerVehicles {
		if vehicle.ID == vehicleID {
			connected = true
			break
		}
	}
	if !connected {
		u.recordVehicleFailure(r.Context(), "vehicle_management", broker.FailureProviderInvalidData)
		http.Redirect(w, r, "/ui?vehicle=error", http.StatusSeeOther)
		return
	}
	if _, err := broker.RegisterVehicle(r.Context(), u.db, connection.ID, vehicleID); err != nil {
		u.recordVehicleFailure(r.Context(), "vehicle_management", broker.FailureStorageUnavailable)
		http.Redirect(w, r, "/ui?vehicle=error", http.StatusSeeOther)
		return
	}
	u.clearVehicleFailure(r.Context(), "vehicle_management")
	http.Redirect(w, r, "/ui?vehicle=registered", http.StatusSeeOther)
}

func (u *uiRoutes) unregisterVehicle(w http.ResponseWriter, r *http.Request) {
	if _, ok := u.authenticate(w, r); !ok {
		return
	}
	if err := parseOperatorForm(w, r); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !u.validFormCSRF(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	vehicleID, err := parseVehicleFormID(r)
	if err != nil {
		http.Error(w, "invalid vehicle ID", http.StatusBadRequest)
		return
	}
	if _, err := broker.UnregisterVehicle(r.Context(), u.db, vehicleID); err != nil {
		u.recordVehicleFailure(r.Context(), "vehicle_management", broker.FailureStorageUnavailable)
		http.Redirect(w, r, "/ui?vehicle=error", http.StatusSeeOther)
		return
	}
	u.clearVehicleFailure(r.Context(), "vehicle_management")
	http.Redirect(w, r, "/ui?vehicle=unregistered", http.StatusSeeOther)
}

func (u *uiRoutes) validFormCSRF(r *http.Request) bool {
	cookie, err := r.Cookie(operatorSessionCookie)
	return err == nil && ValidateCSRF(r.Context(), u.db, cookie.Value, r.Form.Get("csrf"), u.now()) == nil
}

func (u *uiRoutes) discoverVehicles(ctx context.Context, userID string) ([]smartcar.Vehicle, error) {
	if u.vehicles == nil {
		u.recordVehicleFailure(ctx, "vehicle_discovery", broker.FailureProviderUnavailable)
		return nil, errors.New("provider vehicle discovery is unavailable")
	}
	vehicles, err := u.vehicles.ListVehicles(ctx, userID)
	if err != nil {
		u.recordVehicleFailure(ctx, "vehicle_discovery", broker.FailureProviderUnavailable)
		return nil, errors.New("provider vehicle discovery failed")
	}
	u.clearVehicleFailure(ctx, "vehicle_discovery")
	return vehicles, nil
}

func (u *uiRoutes) recordVehicleFailure(ctx context.Context, scopeName string, category broker.FailureCategory) {
	scope, err := broker.ParseFailureScope(scopeName)
	if err != nil {
		return
	}
	_ = broker.RecordFailure(ctx, u.db, broker.FailureState{
		Scope: scope, SanitizedCategory: category, OccurredAt: u.now().UTC(),
	})
}

func (u *uiRoutes) clearVehicleFailure(ctx context.Context, scopeName string) {
	scope, err := broker.ParseFailureScope(scopeName)
	if err == nil {
		_ = broker.ClearFailure(ctx, u.db, scope)
	}
}

func (u *uiRoutes) failureCategory(ctx context.Context, scopeName string) string {
	scope, err := broker.ParseFailureScope(scopeName)
	if err != nil {
		return ""
	}
	failure, err := broker.GetFailure(ctx, u.db, scope)
	if err != nil {
		return ""
	}
	return string(failure.SanitizedCategory)
}

func (u *uiRoutes) providerVehicleRows(vehicles []smartcar.Vehicle) []vehiclePageRow {
	rows := make([]vehiclePageRow, 0, len(vehicles))
	seen := make(map[string]struct{}, len(vehicles))
	for _, vehicle := range vehicles {
		id, err := broker.ParseVehicleID(vehicle.ID.String())
		if err != nil {
			continue
		}
		if _, exists := seen[id.String()]; exists || !validDiscoveredVehicle(vehicle) {
			continue
		}
		seen[id.String()] = struct{}{}
		rows = append(rows, vehiclePageRow{
			ID: id.String(), Make: vehicle.Make, Model: vehicle.Model, Year: vehicle.Year,
			PowertrainType: vehicle.PowertrainType,
		})
	}
	return rows
}

func validDiscoveredVehicle(vehicle smartcar.Vehicle) bool {
	return len(vehicle.Make) > 0 && len(vehicle.Make) <= 100 &&
		len(vehicle.Model) > 0 && len(vehicle.Model) <= 100 &&
		vehicle.Year >= 1886 && vehicle.Year <= 2200 &&
		len(vehicle.PowertrainType) <= 40 &&
		(vehicle.Mode == "live" || vehicle.Mode == "simulated")
}

func markRegisteredVehicles(rows []vehiclePageRow, registered map[string]struct{}) []vehiclePageRow {
	for index := range rows {
		_, rows[index].Registered = registered[rows[index].ID]
	}
	return rows
}

func parseVehicleFormID(r *http.Request) (broker.VehicleID, error) {
	values := r.PostForm["vehicleId"]
	if len(values) != 1 {
		return broker.VehicleID{}, errors.New("vehicle ID is required")
	}
	return broker.ParseVehicleID(values[0])
}

func safeVehicleOperationMessage(code string) string {
	switch code {
	case "registered":
		return "Vehicle registered."
	case "unregistered":
		return "Vehicle unregistered."
	case "error":
		return "Vehicle operation failed. The latest failure is shown below."
	default:
		return ""
	}
}
