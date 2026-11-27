package contract_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/operator"
	"smartcar-broker/internal/storage"
)

type tokenSettingsConsole struct{}

func (tokenSettingsConsole) AuthorizeConsole(context.Context, operator.ConsolePeer) error { return nil }

type tokenSettingsFixture struct {
	db      *sql.DB
	handler http.Handler
	session string
	csrf    string
}

func newTokenSettingsFixture(t *testing.T) tokenSettingsFixture {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "ui.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	password := []byte("operator fixture password")
	if err := operator.InitializePassword(context.Background(), db, password, password, operator.ConsolePeer{}, tokenSettingsConsole{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	session, err := operator.Login(context.Background(), db, password, now)
	if err != nil {
		t.Fatal(err)
	}
	return tokenSettingsFixture{
		db: db, handler: operator.NewUIRoutes(operator.UIConfig{DB: db, Now: func() time.Time { return now }}),
		session: session.SessionID, csrf: session.CSRFToken,
	}
}

func (f tokenSettingsFixture) request(method, path, session, csrf string, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = make(url.Values)
	}
	if csrf != "" {
		form.Set("csrf", csrf)
	}
	request := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if session != "" {
		request.AddCookie(&http.Cookie{Name: "broker_session", Value: session})
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func TestTokenSettingsFormsRequireOperatorSessionAndCSRF(t *testing.T) {
	fixture := newTokenSettingsFixture(t)
	for _, path := range []string{"/ui/tokens/create", "/ui/tokens/revoke", "/ui/settings"} {
		if got := fixture.request(http.MethodPost, path, "", "", nil).Code; got != http.StatusUnauthorized {
			t.Errorf("%s without session: got %d, want 401", path, got)
		}
		if got := fixture.request(http.MethodPost, path, fixture.session, "", nil).Code; got != http.StatusForbidden {
			t.Errorf("%s without CSRF: got %d, want 403", path, got)
		}
	}
}

func TestTokenCreationShowsSecretOnceAndRevocationTakesEffect(t *testing.T) {
	fixture := newTokenSettingsFixture(t)
	response := fixture.request(http.MethodPost, "/ui/tokens/create", fixture.session, fixture.csrf, url.Values{"label": {"evcc"}})
	if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("token creation status/cache = %d/%q", response.Code, response.Header().Get("Cache-Control"))
	}
	secret := regexp.MustCompile(`scb_[A-Za-z0-9_-]+`).FindString(response.Body.String())
	if secret == "" || strings.Count(response.Body.String(), secret) != 1 {
		t.Fatal("creation did not show one token secret exactly once")
	}
	valid, err := broker.VerifyAppToken(context.Background(), fixture.db, secret)
	if err != nil || !valid {
		t.Fatalf("created token was not usable: valid=%v error=%v", valid, err)
	}
	dashboard := fixture.request(http.MethodGet, "/ui", fixture.session, "", nil)
	if dashboard.Code != http.StatusOK || strings.Contains(dashboard.Body.String(), secret) {
		t.Fatal("subsequent dashboard failed or revealed the creation secret")
	}
	tokens, err := broker.ListAppTokens(context.Background(), fixture.db)
	if err != nil || len(tokens) != 1 || !strings.Contains(dashboard.Body.String(), tokens[0].ID) {
		t.Fatalf("token listing omitted created token: %v", err)
	}
	response = fixture.request(http.MethodPost, "/ui/tokens/revoke", fixture.session, fixture.csrf, url.Values{"tokenId": {tokens[0].ID}})
	if response.Code != http.StatusSeeOther {
		t.Fatalf("token revocation returned %d", response.Code)
	}
	valid, err = broker.VerifyAppToken(context.Background(), fixture.db, secret)
	if err != nil || valid {
		t.Fatalf("revoked token remained usable: valid=%v error=%v", valid, err)
	}
}

func TestFreshnessFormValidatesAndPersistsSettings(t *testing.T) {
	fixture := newTokenSettingsFixture(t)
	dashboard := fixture.request(http.MethodGet, "/ui", fixture.session, "", nil)
	if dashboard.Code != http.StatusOK || !strings.Contains(dashboard.Body.String(), "300") {
		t.Fatal("dashboard omitted default five-minute threshold")
	}
	if got := fixture.request(http.MethodPost, "/ui/settings", fixture.session, fixture.csrf, url.Values{"freshnessSeconds": {"0"}}).Code; got != http.StatusBadRequest {
		t.Fatalf("invalid threshold returned %d, want 400", got)
	}
	if got := fixture.request(http.MethodPost, "/ui/settings", fixture.session, fixture.csrf, url.Values{"freshnessSeconds": {"600"}}).Code; got != http.StatusSeeOther {
		t.Fatalf("valid threshold returned %d, want 303", got)
	}
	settings, err := broker.GetStartupRefreshConfiguration(context.Background(), fixture.db)
	if err != nil || settings.FreshnessThresholdSeconds != 600 {
		t.Fatalf("threshold not persisted: %+v, %v", settings, err)
	}
}

func TestTokenCreationSanitizesStorageFailures(t *testing.T) {
	fixture := newTokenSettingsFixture(t)
	_, err := fixture.db.Exec(`CREATE TRIGGER reject_test_token BEFORE INSERT ON app_tokens
		BEGIN SELECT RAISE(ABORT, 'private storage diagnostic'); END`)
	if err != nil {
		t.Fatal(err)
	}
	response := fixture.request(http.MethodPost, "/ui/tokens/create", fixture.session, fixture.csrf, url.Values{"label": {"evcc"}})
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "private storage diagnostic") {
		t.Fatalf("storage failure was not safely reported: status %d", response.Code)
	}
}
