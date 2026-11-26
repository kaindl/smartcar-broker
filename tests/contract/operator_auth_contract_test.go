package contract_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"smartcar-broker/internal/operator"
	"smartcar-broker/internal/storage"
)

type contractConsoleAuthorizer struct {
	err error
}

func (a contractConsoleAuthorizer) AuthorizeConsole(context.Context, operator.ConsolePeer) error {
	return a.err
}

func openOperatorContractStore(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open operator contract store: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close operator contract store: %v", err)
		}
	})
	return db
}

func TestPasswordInitializationRequiresPhysicalConsoleAndIsOneTime(t *testing.T) {
	ctx := context.Background()
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "operator-init.db"))
	password := "correct horse battery staple"

	denied := contractConsoleAuthorizer{err: errors.New("not a physical local console")}
	if err := operator.InitializePassword(ctx, db, []byte(password), []byte(password), operator.ConsolePeer{}, denied); err == nil {
		t.Fatal("remote/non-console bootstrap was accepted")
	}
	var credentials int
	if err := db.QueryRow(`SELECT count(*) FROM operator_credentials`).Scan(&credentials); err != nil {
		t.Fatal(err)
	}
	if credentials != 0 {
		t.Fatal("failed console authorization initialized credentials")
	}

	allowed := contractConsoleAuthorizer{}
	if err := operator.InitializePassword(ctx, db, []byte(password), []byte("different confirmation"), operator.ConsolePeer{}, allowed); err == nil {
		t.Fatal("password confirmation mismatch was accepted")
	}
	if err := operator.InitializePassword(ctx, db, []byte(password), []byte(password), operator.ConsolePeer{}, allowed); err != nil {
		t.Fatalf("initialize from authorized physical console: %v", err)
	}
	if err := operator.InitializePassword(ctx, db, []byte(password), []byte(password), operator.ConsolePeer{}, allowed); err == nil {
		t.Fatal("operator credential was initialized more than once")
	}

	var hash, salt []byte
	if err := db.QueryRow(`SELECT password_hash, password_salt FROM operator_credentials WHERE id = 1`).Scan(&hash, &salt); err != nil {
		t.Fatal(err)
	}
	if len(hash) < 16 || len(salt) < 16 {
		t.Fatalf("stored credential hash/salt are too short: %d/%d", len(hash), len(salt))
	}
	if string(hash) == password || string(salt) == password {
		t.Fatal("password was stored in recoverable plaintext")
	}
}

func TestLoginSessionCSRFExpiryAndLogoutLifecycle(t *testing.T) {
	ctx := context.Background()
	db := openOperatorContractStore(t, filepath.Join(t.TempDir(), "operator-session.db"))
	password := "correct horse battery staple"
	if err := operator.InitializePassword(ctx, db, []byte(password), []byte(password), operator.ConsolePeer{}, contractConsoleAuthorizer{}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	if _, err := operator.Login(ctx, db, []byte("wrong password"), now); err == nil {
		t.Fatal("invalid password authenticated")
	}
	session, err := operator.Login(ctx, db, []byte(password), now)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if session.SessionID == "" || session.CSRFToken == "" || !session.ExpiresAt.After(now) {
		t.Fatalf("invalid session credentials returned: %+v", session)
	}

	if _, err := operator.ValidateSession(ctx, db, session.SessionID, now.Add(time.Minute)); err != nil {
		t.Fatalf("valid session rejected: %v", err)
	}
	if err := operator.ValidateCSRF(ctx, db, session.SessionID, session.CSRFToken, now.Add(time.Minute)); err != nil {
		t.Fatalf("valid CSRF token rejected: %v", err)
	}
	if err := operator.ValidateCSRF(ctx, db, session.SessionID, "attacker-controlled", now.Add(time.Minute)); err == nil {
		t.Fatal("invalid CSRF token accepted")
	}
	if _, err := operator.ValidateSession(ctx, db, session.SessionID, session.ExpiresAt.Add(time.Second)); err == nil {
		t.Fatal("expired operator session accepted")
	}

	var storedSessionHash []byte
	if err := db.QueryRow(`SELECT session_id_hash FROM operator_sessions WHERE expires_at = ?`, session.ExpiresAt.UnixMilli()).Scan(&storedSessionHash); err != nil {
		t.Fatal(err)
	}
	if string(storedSessionHash) == session.SessionID {
		t.Fatal("raw operator session ID was persisted")
	}

	if err := operator.Logout(ctx, db, session.SessionID); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if _, err := operator.ValidateSession(ctx, db, session.SessionID, now.Add(time.Minute)); err == nil {
		t.Fatal("logged-out session remained valid")
	}
}
