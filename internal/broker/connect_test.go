package broker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/storage"
)

type connectTestProvider struct {
	verifyErr   error
	redirectURL string
	verifyCount int
}

func (p *connectTestProvider) BuildConnectURL(_ context.Context, redirect RedirectURI, state string) (string, error) {
	if p.redirectURL != "" {
		return p.redirectURL, nil
	}
	query := url.Values{
		"application_id": {"test-application"},
		"redirect_uri":   {redirect.String()},
		"response_type":  {"none"},
		"state":          {state},
	}
	return "https://connect.smartcar.com/oauth/authorize?" + query.Encode(), nil
}

func (p *connectTestProvider) VerifyConnection(_ context.Context, userID string) error {
	p.verifyCount++
	if userID != "provider-user-connect" {
		return errors.New("unexpected user ID")
	}
	return p.verifyErr
}

func newConnectTestService(t *testing.T, now func() time.Time, provider *connectTestProvider) (*ConnectService, *sql.DB) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "connect.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close Connect test database: %v", err)
		}
	})
	appRef, _ := ParseSecretReference("file:/run/credentials/app-id")
	clientRef, _ := ParseSecretReference("file:/run/credentials/client-secret")
	managementRef, _ := ParseSecretReference("file:/run/credentials/management-token")
	redirect, _ := ParseRedirectURI("https://broker.example.invalid/ui/connect/callback")
	service, err := NewConnectService(ConnectConfig{
		DB: db, Provider: provider,
		ApplicationIDReference:   appRef,
		ClientSecretReference:    clientRef,
		ManagementTokenReference: managementRef,
		RedirectURI:              redirect,
		Now:                      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return service, db
}

func connectTestSession(fill byte) OperatorSession {
	var hash SessionIDHash
	for index := range hash {
		hash[index] = fill
	}
	return OperatorSession{SessionIDHash: hash}
}

func TestConnectStartBindsOnlyStateDigestToOperatorSessionAndCompletesOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	provider := &connectTestProvider{}
	service, db := newConnectTestService(t, func() time.Time { return now }, provider)
	session := connectTestSession(0x31)

	connectURL, err := service.Start(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(connectURL)
	if err != nil {
		t.Fatal(err)
	}
	state := parsed.Query().Get("state")
	if len(state) != 43 || parsed.Query().Get("response_type") != "none" ||
		parsed.Query().Get("redirect_uri") != "https://broker.example.invalid/ui/connect/callback" {
		t.Fatalf("unexpected Smartcar Connect redirect: %s", connectURL)
	}
	digest := sha256.Sum256([]byte(state))
	var storedDigest, storedSession []byte
	var expires int64
	var consumed int
	if err := db.QueryRow(`
		SELECT state_digest, initiating_session_id, expires_at, consumed FROM connect_attempts
	`).Scan(&storedDigest, &storedSession, &expires, &consumed); err != nil {
		t.Fatal(err)
	}
	if string(storedDigest) != string(digest[:]) || strings.Contains(string(storedDigest), state) ||
		string(storedSession) != string(session.SessionIDHash[:]) ||
		expires != now.Add(connectAttemptLifetime).UnixMilli() || consumed != 0 {
		t.Fatal("Connect attempt did not persist only a session-bound state digest and expiry")
	}
	connection, err := GetConnection(ctx, db)
	if err != nil || connection.State != ConnectionIncomplete ||
		connection.ApplicationIDReference.String() != "file:/run/credentials/app-id" ||
		connection.ClientSecretReference.String() != "file:/run/credentials/client-secret" ||
		connection.ManagementTokenReference.String() != "file:/run/credentials/management-token" ||
		connection.RedirectURI.String() != "https://broker.example.invalid/ui/connect/callback" {
		t.Fatalf("incomplete connection was not durably initialized: %+v, %v", connection, err)
	}

	if _, err := service.Complete(ctx, connectTestSession(0x32), state, "provider-user-connect", ""); !errors.Is(err, ErrInvalidConnectAttempt) {
		t.Fatalf("cross-session callback error = %v, want invalid attempt", err)
	}
	outcome, err := service.Complete(ctx, session, state, "provider-user-connect", "")
	if err != nil || !outcome.Succeeded || outcome.Connection.State != ConnectionActive {
		t.Fatalf("valid provider-confirmed callback = %+v, %v", outcome, err)
	}
	if provider.verifyCount != 1 || outcome.Connection.ProviderUserID.String() != "provider-user-connect" ||
		outcome.Connection.LastError != "" || outcome.Connection.LastErrorTime != nil {
		t.Fatalf("unexpected active connection outcome: %+v, verifies=%d", outcome.Connection, provider.verifyCount)
	}
	if _, err := service.Complete(ctx, session, state, "provider-user-connect", ""); !errors.Is(err, ErrInvalidConnectAttempt) {
		t.Fatalf("replayed callback error = %v, want invalid attempt", err)
	}
	if err := db.QueryRow(`SELECT consumed FROM connect_attempts WHERE state_digest = ?`, digest[:]).Scan(&consumed); err != nil || consumed != 1 {
		t.Fatalf("Connect attempt consumed=%d, err=%v", consumed, err)
	}
}

func TestConnectCallbackPersistsSanitizedProviderFailures(t *testing.T) {
	for _, test := range []struct {
		name        string
		providerErr error
		userID      string
		errorCode   string
		wantFailure FailureCategory
	}{
		{name: "authorization denied", errorCode: "access_denied with private text", wantFailure: FailureAuthenticationFailed},
		{name: "provider confirmation failed", providerErr: errors.New("token=secret and diagnostic"), userID: "provider-user-connect", wantFailure: FailureProviderUnavailable},
		{name: "invalid returned user", userID: " padded ", wantFailure: FailureProviderInvalidData},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
			provider := &connectTestProvider{verifyErr: test.providerErr}
			service, db := newConnectTestService(t, func() time.Time { return now }, provider)
			session := connectTestSession(0x47)
			connectURL, err := service.Start(ctx, session)
			if err != nil {
				t.Fatal(err)
			}
			state := connectStateFromURL(t, connectURL)
			outcome, err := service.Complete(ctx, session, state, test.userID, test.errorCode)
			if err != nil || outcome.Succeeded || outcome.Connection.State != ConnectionError ||
				outcome.Connection.LastError != test.wantFailure ||
				outcome.Connection.LastErrorTime == nil || !outcome.Connection.LastErrorTime.Equal(now) {
				t.Fatalf("failure outcome = %+v, %v", outcome, err)
			}
			stored, err := GetConnection(ctx, db)
			if err != nil || stored.LastError != test.wantFailure {
				t.Fatalf("stored failure = %+v, %v", stored, err)
			}
			if strings.Contains(string(stored.LastError), "secret") || strings.Contains(string(stored.LastError), "private") {
				t.Fatalf("provider diagnostic leaked into stored category: %q", stored.LastError)
			}
		})
	}
}

func TestConnectStateExpiresAndMalformedProviderURLIsRejected(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	provider := &connectTestProvider{}
	service, _ := newConnectTestService(t, func() time.Time { return now }, provider)
	session := connectTestSession(0x51)
	connectURL, err := service.Start(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	state := connectStateFromURL(t, connectURL)
	now = now.Add(connectAttemptLifetime + time.Millisecond)
	if _, err := service.Complete(ctx, session, state, "provider-user-connect", ""); !errors.Is(err, ErrInvalidConnectAttempt) {
		t.Fatalf("expired callback error = %v, want invalid attempt", err)
	}

	badProvider := &connectTestProvider{redirectURL: "https://attacker.example.invalid/?state=state"}
	badService, badDB := newConnectTestService(t, func() time.Time { return now }, badProvider)
	if _, err := badService.Start(ctx, session); err == nil {
		t.Fatal("untrusted Connect URL was accepted")
	}
	var attempts int
	if err := badDB.QueryRow(`SELECT count(*) FROM connect_attempts`).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("invalid redirect persisted %d Connect attempts, err=%v", attempts, err)
	}
}

func connectStateFromURL(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query().Get("state")
}
