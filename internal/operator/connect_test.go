package operator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/storage"
)

type uiTestConsoleAuthorizer struct{}

func (uiTestConsoleAuthorizer) AuthorizeConsole(context.Context, ConsolePeer) error { return nil }

func TestOperatorLoginLogoutAndCSRFSessionFlow(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "operator-ui.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	password := []byte("ui operator password")
	if err := InitializePassword(ctx, db, password, password, ConsolePeer{}, uiTestConsoleAuthorizer{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 0, 10, 0, 0, time.UTC)
	handler := NewUIRoutes(UIConfig{DB: db, Now: func() time.Time { return now }})

	loginPage := httptest.NewRecorder()
	handler.ServeHTTP(loginPage, httptest.NewRequest(http.MethodGet, "/ui/login", nil))
	if loginPage.Code != http.StatusOK || !strings.Contains(loginPage.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("login page returned %d: %s", loginPage.Code, loginPage.Body.String())
	}
	preLoginCookie := findCookie(t, loginPage.Result().Cookies(), preLoginCookie)
	csrf := hiddenCSRF(t, loginPage.Body.String())

	form := url.Values{"password": {string(password)}, "csrf": {csrf}}
	login := httptest.NewRequest(http.MethodPost, "/ui/login", strings.NewReader(form.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login.AddCookie(preLoginCookie)
	loginResponse := httptest.NewRecorder()
	handler.ServeHTTP(loginResponse, login)
	if loginResponse.Code != http.StatusSeeOther || loginResponse.Header().Get("Location") != "/ui" {
		t.Fatalf("valid login returned %d: %s", loginResponse.Code, loginResponse.Body.String())
	}
	sessionCookie := findCookie(t, loginResponse.Result().Cookies(), operatorSessionCookie)
	if sessionCookie.Value == "" || !sessionCookie.HttpOnly || !sessionCookie.Secure ||
		sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie lacks secure browser attributes: %+v", sessionCookie)
	}

	dashboard := httptest.NewRequest(http.MethodGet, "/ui", nil)
	dashboard.AddCookie(sessionCookie)
	dashboardResponse := httptest.NewRecorder()
	handler.ServeHTTP(dashboardResponse, dashboard)
	if dashboardResponse.Code != http.StatusOK || !strings.Contains(dashboardResponse.Body.String(), "Connection state: incomplete") {
		t.Fatalf("authenticated dashboard returned %d: %s", dashboardResponse.Code, dashboardResponse.Body.String())
	}
	logoutCSRF := hiddenCSRF(t, dashboardResponse.Body.String())
	logoutForm := url.Values{"csrf": {logoutCSRF}}
	logout := httptest.NewRequest(http.MethodPost, "/ui/logout", strings.NewReader(logoutForm.Encode()))
	logout.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	logout.AddCookie(sessionCookie)
	logoutResponse := httptest.NewRecorder()
	handler.ServeHTTP(logoutResponse, logout)
	if logoutResponse.Code != http.StatusSeeOther || logoutResponse.Header().Get("Location") != "/ui/login" {
		t.Fatalf("logout returned %d: %s", logoutResponse.Code, logoutResponse.Body.String())
	}

	afterLogout := httptest.NewRequest(http.MethodGet, "/ui", nil)
	afterLogout.AddCookie(sessionCookie)
	afterLogoutResponse := httptest.NewRecorder()
	handler.ServeHTTP(afterLogoutResponse, afterLogout)
	if afterLogoutResponse.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out session returned status %d, want 401", afterLogoutResponse.Code)
	}
}

func TestLoginRejectsInvalidAndExpiredPreAuthenticationCSRF(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "operator-login-csrf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 11, 26, 0, 10, 0, 0, time.UTC)
	handler := NewUIRoutes(UIConfig{DB: db, Now: func() time.Time { return now }})
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/ui/login", nil))
	cookie := findCookie(t, page.Result().Cookies(), preLoginCookie)
	csrf := hiddenCSRF(t, page.Body.String())

	for _, test := range []struct {
		name string
		now  time.Time
		csrf string
	}{
		{name: "tampered", now: now, csrf: csrf + "x"},
		{name: "expired", now: now.Add(preLoginLifetime + time.Second), csrf: csrf},
	} {
		t.Run(test.name, func(t *testing.T) {
			now = test.now
			form := url.Values{"password": {"irrelevant"}, "csrf": {test.csrf}}
			request := httptest.NewRequest(http.MethodPost, "/ui/login", strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden {
				t.Fatalf("invalid pre-authentication CSRF returned %d, want 403", response.Code)
			}
		})
	}
}

func findCookie(t *testing.T, cookies []*http.Cookie, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	t.Fatalf("cookie %q was not set", name)
	return nil
}

func hiddenCSRF(t *testing.T, html string) string {
	t.Helper()
	matches := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(html)
	if len(matches) != 2 {
		t.Fatalf("could not find CSRF token in page: %s", html)
	}
	return matches[1]
}
