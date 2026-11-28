package operator

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"html/template"
	"io"
	"net/http"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/web"
)

const (
	operatorSessionCookie = "broker_session"
	preLoginCookie        = "broker_prelogin"
	maxOperatorFormBytes  = 4096
	preLoginLifetime      = 5 * time.Minute
)

// UIConfig composes authenticated operator routes around the shared session
// and Connect domain services.
type UIConfig struct {
	DB       *sql.DB
	Connect  *broker.ConnectService
	Vehicles VehicleDiscoverer
	Now      func() time.Time
}

// VehicleDiscoverer retrieves provider-connected vehicle metadata without
// requesting vehicle telemetry.
type uiRoutes struct {
	db           *sql.DB
	connect      *broker.ConnectService
	vehicles     VehicleDiscoverer
	now          func() time.Time
	tmpl         *template.Template
	loginCSRFKey [32]byte
}

type connectPage struct {
	CSRFToken                 string
	ConnectionState           string
	ConnectionActive          bool
	LastFailure               string
	ProviderVehicles          []vehiclePageRow
	ManagedVehicles           []vehiclePageRow
	CleanupVehicles           []vehiclePageRow
	VehicleDiscoveryAvailable bool
	VehicleFailure            string
	ManagementFailure         string
	OperationMessage          string
	Tokens                    []broker.AppTokenSummary
	FreshnessSeconds          int64
}

// NewUIRoutes serves the authenticated operator dashboard, Connect flow, and
// vehicle management routes.
func NewUIRoutes(config UIConfig) http.Handler {
	now := config.Now
	if now == nil {
		now = time.Now
	}
	tmpl, err := web.ParseTemplates()
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		})
	}
	routes := &uiRoutes{db: config.DB, connect: config.Connect, vehicles: config.Vehicles, now: now, tmpl: tmpl}
	if _, err := io.ReadFull(rand.Reader, routes.loginCSRFKey[:]); err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ui/login", routes.loginPage)
	mux.HandleFunc("POST /ui/login", routes.login)
	mux.HandleFunc("POST /ui/logout", routes.logout)
	mux.HandleFunc("GET /ui", routes.dashboard)
	mux.HandleFunc("POST /ui/connect", routes.startConnect)
	mux.HandleFunc("GET /ui/connect/callback", routes.connectCallback)
	mux.HandleFunc("POST /ui/vehicles/register", routes.registerVehicle)
	mux.HandleFunc("POST /ui/vehicles/unregister", routes.unregisterVehicle)
	mux.HandleFunc("POST /ui/vehicles/cleanup", routes.retryVehicleCleanup)
	mux.HandleFunc("POST /ui/tokens/create", routes.createToken)
	mux.HandleFunc("POST /ui/tokens/revoke", routes.revokeToken)
	mux.HandleFunc("POST /ui/settings", routes.updateSettings)
	return mux
}

func (u *uiRoutes) loginPage(w http.ResponseWriter, r *http.Request) {
	if u.db == nil {
		writeOperatorUnavailable(w)
		return
	}
	nowMillis, err := validatedMillis(u.now())
	if err != nil {
		writeOperatorUnavailable(w)
		return
	}
	preLogin := make([]byte, 8+32)
	binary.BigEndian.PutUint64(preLogin[:8], uint64(nowMillis))
	if _, err := io.ReadFull(rand.Reader, preLogin[8:]); err != nil {
		writeOperatorUnavailable(w)
		return
	}
	cookieValue := base64.RawURLEncoding.EncodeToString(preLogin)
	csrf := loginCSRFToken(u.loginCSRFKey[:], cookieValue)
	http.SetCookie(w, &http.Cookie{
		Name: preLoginCookie, Value: cookieValue, Path: "/ui/login",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
		MaxAge: int(preLoginLifetime.Seconds()),
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := u.tmpl.ExecuteTemplate(w, "login.html", struct{ CSRFToken string }{CSRFToken: csrf}); err != nil {
		writeOperatorUnavailable(w)
	}
}

func (u *uiRoutes) login(w http.ResponseWriter, r *http.Request) {
	if u.db == nil {
		writeOperatorUnavailable(w)
		return
	}
	if err := parseOperatorForm(w, r); err != nil || len(r.Form["password"]) != 1 {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	cookie, err := r.Cookie(preLoginCookie)
	if err != nil || !validLoginCSRF(u.loginCSRFKey[:], cookie.Value, r.Form.Get("csrf"), u.now()) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	password := []byte(r.Form.Get("password"))
	defer clear(password)
	session, err := Login(r.Context(), u.db, password, u.now())
	if errors.Is(err, ErrLoginRateLimited) {
		http.Error(w, "login temporarily unavailable", http.StatusTooManyRequests)
		return
	}
	if err != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: operatorSessionCookie, Value: session.SessionID, Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
		Expires: session.ExpiresAt, MaxAge: int(session.ExpiresAt.Sub(u.now()).Seconds()),
	})
	http.SetCookie(w, &http.Cookie{
		Name: preLoginCookie, Value: "", Path: "/ui/login",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
		MaxAge: -1,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/ui", http.StatusSeeOther)
}

func (u *uiRoutes) logout(w http.ResponseWriter, r *http.Request) {
	if _, ok := u.authenticate(w, r); !ok {
		return
	}
	if err := parseOperatorForm(w, r); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	cookie, err := r.Cookie(operatorSessionCookie)
	if err != nil || ValidateCSRF(r.Context(), u.db, cookie.Value, r.Form.Get("csrf"), u.now()) != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := Logout(r.Context(), u.db, cookie.Value); err != nil {
		writeOperatorUnavailable(w)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: operatorSessionCookie, Value: "", Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
	http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
}

func (u *uiRoutes) dashboard(w http.ResponseWriter, r *http.Request) {
	session, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	page := connectPage{CSRFToken: csrfTokenString(session), ConnectionState: "incomplete"}
	if u.db == nil {
		writeOperatorUnavailable(w)
		return
	}
	page.OperationMessage = safeVehicleOperationMessage(r.URL.Query().Get("vehicle"))
	connection, err := broker.GetConnection(r.Context(), u.db)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Initial installation has no persisted connection yet.
	case err != nil:
		writeOperatorUnavailable(w)
		return
	default:
		page.ConnectionState = string(connection.State)
		page.ConnectionActive = connection.State == broker.ConnectionActive
		if connection.LastError != "" {
			page.LastFailure = string(connection.LastError)
		}
		if connection.State == broker.ConnectionActive {
			vehicles, err := u.discoverVehicles(r.Context(), connection.ProviderUserID.String())
			if err != nil {
				page.VehicleFailure = u.failureCategory(r.Context(), "vehicle_discovery")
			} else {
				page.VehicleDiscoveryAvailable = true
				page.ProviderVehicles = u.providerVehicleRows(vehicles)
			}
		}
	}
	page.ManagementFailure = u.failureCategory(r.Context(), "vehicle_management")
	registered, err := broker.ListRegisteredVehicles(r.Context(), u.db)
	if err != nil {
		writeOperatorUnavailable(w)
		return
	}
	registeredIDs := make(map[string]struct{}, len(registered))
	for _, vehicle := range registered {
		id := vehicle.ProviderVehicleID.String()
		registeredIDs[id] = struct{}{}
		page.ManagedVehicles = append(page.ManagedVehicles, vehiclePageRow{ID: id})
	}
	cleanupVehicles, err := broker.ListVehiclesRequiringCleanup(r.Context(), u.db)
	if err != nil {
		writeOperatorUnavailable(w)
		return
	}
	cleanupBlockedIDs := make(map[string]struct{}, len(cleanupVehicles))
	for _, vehicle := range cleanupVehicles {
		id := vehicle.ProviderVehicleID.String()
		cleanupBlockedIDs[id] = struct{}{}
		row := vehiclePageRow{
			ID: id, CleanupState: string(vehicle.CleanupState),
			CleanupFailure: string(vehicle.CleanupFailure),
		}
		if vehicle.CleanupAttemptedAt != nil {
			row.CleanupAttempt = vehicle.CleanupAttemptedAt.UTC().Format(time.RFC3339)
		}
		page.CleanupVehicles = append(page.CleanupVehicles, row)
	}
	if page.VehicleDiscoveryAvailable {
		page.ProviderVehicles = markRegisteredVehicles(page.ProviderVehicles, registeredIDs, cleanupBlockedIDs)
	}
	tokens, err := broker.ListAppTokens(r.Context(), u.db)
	if err != nil {
		writeOperatorUnavailable(w)
		return
	}
	page.Tokens = tokens
	settings, err := broker.GetStartupRefreshConfiguration(r.Context(), u.db)
	if err != nil {
		writeOperatorUnavailable(w)
		return
	}
	page.FreshnessSeconds = int64(settings.FreshnessThresholdSeconds)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := u.tmpl.ExecuteTemplate(w, "connect.html", page); err != nil {
		writeOperatorUnavailable(w)
	}
}

func (u *uiRoutes) startConnect(w http.ResponseWriter, r *http.Request) {
	session, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	if err := parseOperatorForm(w, r); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	cookie, err := r.Cookie(operatorSessionCookie)
	if err != nil || ValidateCSRF(r.Context(), u.db, cookie.Value, r.Form.Get("csrf"), u.now()) != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if u.connect == nil {
		writeOperatorUnavailable(w)
		return
	}
	connectURL, err := u.connect.Start(r.Context(), session)
	if err != nil {
		writeOperatorUnavailable(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, connectURL, http.StatusSeeOther)
}

func (u *uiRoutes) connectCallback(w http.ResponseWriter, r *http.Request) {
	session, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	state := r.URL.Query().Get("state")
	if state == "" || u.connect == nil {
		http.Error(w, "invalid callback", http.StatusBadRequest)
		return
	}
	outcome, err := u.connect.Complete(
		r.Context(),
		session,
		state,
		r.URL.Query().Get("user_id"),
		r.URL.Query().Get("error"),
	)
	if errors.Is(err, broker.ErrInvalidConnectAttempt) {
		http.Error(w, "invalid callback state", http.StatusBadRequest)
		return
	}
	if err != nil {
		writeOperatorUnavailable(w)
		return
	}
	destination := "/ui?connection=error"
	if outcome.Succeeded {
		destination = "/ui?connection=active"
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

func (u *uiRoutes) authenticate(w http.ResponseWriter, r *http.Request) (broker.OperatorSession, bool) {
	if u.db == nil {
		writeOperatorUnavailable(w)
		return broker.OperatorSession{}, false
	}
	cookie, err := r.Cookie(operatorSessionCookie)
	if err != nil || cookie.Value == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return broker.OperatorSession{}, false
	}
	session, err := ValidateSession(r.Context(), u.db, cookie.Value, u.now())
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return broker.OperatorSession{}, false
	}
	return session, true
}

func parseOperatorForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxOperatorFormBytes)
	if err := r.ParseForm(); err != nil {
		return err
	}
	if len(r.Form["csrf"]) > 1 {
		return errors.New("invalid operator form")
	}
	return nil
}

func csrfTokenString(session broker.OperatorSession) string {
	return base64.RawURLEncoding.EncodeToString(session.CSRFSecret[:])
}

func loginCSRFToken(key []byte, cookieValue string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(cookieValue))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func validLoginCSRF(key []byte, cookieValue, token string, now time.Time) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(cookieValue)
	if err != nil || len(decoded) != 8+32 {
		return false
	}
	createdMillis := binary.BigEndian.Uint64(decoded[:8])
	if createdMillis > uint64(now.UnixMilli()) ||
		uint64(now.UnixMilli())-createdMillis > uint64(preLoginLifetime.Milliseconds()) {
		return false
	}
	expected, err := base64.RawURLEncoding.DecodeString(loginCSRFToken(key, cookieValue))
	if err != nil {
		return false
	}
	provided, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil && hmac.Equal(provided, expected)
}

func writeOperatorUnavailable(w http.ResponseWriter) {
	http.Error(w, "service unavailable", http.StatusServiceUnavailable)
}
