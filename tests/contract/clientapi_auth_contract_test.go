package contract_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/clientapi"
	"smartcar-broker/internal/operator"
)

func TestAppTokenMiddlewareAcceptsOnlyActiveBearerTokens(t *testing.T) {
	ctx := context.Background()
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "client-api-auth.db"))
	label, err := broker.NewAppTokenLabel("contract-test")
	if err != nil {
		t.Fatal(err)
	}
	token, secret, err := broker.CreateAppToken(ctx, db, label, time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	nextCalled := false
	handler := clientapi.AppTokenAuth(db)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
	request.Header.Set("Authorization", "Bearer "+secret)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !nextCalled {
		t.Fatalf("valid application token was denied: status %d", response.Code)
	}

	if err := broker.RevokeAppToken(ctx, db, token.ID, time.Date(2026, 11, 26, 0, 1, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for _, authorization := range []string{
		"",
		"Basic " + secret,
		"Bearer invalid",
		"Bearer " + secret,
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles?access_token="+secret, nil)
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("authorization %q was not rejected with a bearer challenge: status %d", authorization, response.Code)
		}
	}
}

func TestAppTokenMiddlewareDoesNotAcceptOperatorSessionCredentials(t *testing.T) {
	ctx := context.Background()
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "client-api-operator-auth.db"))
	password := []byte("correct horse battery staple")
	if err := operator.InitializePassword(ctx, db, password, password, operator.ConsolePeer{}, contractConsoleAuthorizer{}); err != nil {
		t.Fatal(err)
	}
	session, err := operator.Login(ctx, db, password, time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	handler := clientapi.AppTokenAuth(db)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
	request.Header.Set("Authorization", "Bearer "+session.SessionID)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("operator-like bearer value was accepted: status %d", response.Code)
	}
}

func TestAppTokenMiddlewareFailsClosedWhenTokenStorageIsUnavailable(t *testing.T) {
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "client-api-storage-error.db"))
	label, err := broker.NewAppTokenLabel("storage-error-test")
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := broker.CreateAppToken(context.Background(), db, label, time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	handler := clientapi.AppTokenAuth(db)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("request reached handler while token storage was unavailable")
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
	request.Header.Set("Authorization", "Bearer "+secret)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("storage error did not fail closed: status %d", response.Code)
	}
}
