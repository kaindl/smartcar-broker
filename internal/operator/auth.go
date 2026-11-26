// Package operator implements the shared operator authentication boundary.
package operator

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"smartcar-broker/internal/broker"
	"smartcar-broker/internal/storage"
)

const (
	operatorPasswordMinBytes  = 12
	operatorPasswordMaxBytes  = 1024
	operatorPasswordSaltSize  = 16
	operatorPasswordHashSize  = 32
	operatorSessionSecretSize = 32
	operatorSessionDuration   = 8 * time.Hour
	argon2MemoryKiB           = 64 * 1024
	argon2Iterations          = 3
	argon2Threads             = 1
	loginFailureLimit         = 5
	loginFailureWindow        = 15 * time.Minute
)

var (
	ErrInvalidCredentials = errors.New("invalid operator credentials")
	ErrInvalidSession     = errors.New("invalid or expired operator session")
	ErrAlreadyInitialized = errors.New("operator credentials are already initialized")
	ErrLoginRateLimited   = errors.New("operator login temporarily rate-limited")
)

var loginLimiter = struct {
	sync.Mutex
	failures    int
	windowStart time.Time
	blockedTill time.Time
}{}

// ConsoleAuthorizer proves that bootstrap is being requested from an allowed
// physical local console. The Linux implementation is supplied by the
// bootstrap/socket boundary, not by an HTTP handler.
type ConsoleAuthorizer interface {
	AuthorizeConsole(context.Context, ConsolePeer) error
}

// ConsolePeer identifies the operating-system process authenticated by the
// Unix socket's kernel peer-credential mechanism.
type ConsolePeer struct {
	PID int
	UID uint32
	GID uint32
}

// SessionCredentials contains the one-time session bearer and CSRF token
// returned after successful login.
type SessionCredentials struct {
	SessionID string
	CSRFToken string
	ExpiresAt time.Time
}

// InitializePassword stores the first operator password only after a physical
// console authorization and matching confirmation. It does not create user or
// role records.
func InitializePassword(ctx context.Context, db *sql.DB, password, confirmation []byte, peer ConsolePeer, console ConsoleAuthorizer) error {
	if ctx == nil || db == nil {
		return errors.New("password initialization requires a context and database")
	}
	if console == nil {
		return errors.New("password initialization requires physical console authorization")
	}
	if err := console.AuthorizeConsole(ctx, peer); err != nil {
		return errors.New("operator password initialization requires a physical local console")
	}
	return initializePasswordAuthorized(ctx, db, password, confirmation)
}

func initializePasswordAuthorized(ctx context.Context, db *sql.DB, password, confirmation []byte) error {
	if ctx == nil || db == nil {
		return errors.New("password initialization requires a context and database")
	}
	if len(password) < operatorPasswordMinBytes || len(password) > operatorPasswordMaxBytes ||
		len(confirmation) > operatorPasswordMaxBytes {
		return fmt.Errorf("operator password must contain %d to %d bytes", operatorPasswordMinBytes, operatorPasswordMaxBytes)
	}
	if subtle.ConstantTimeCompare(password, confirmation) != 1 {
		return errors.New("operator password confirmation does not match")
	}
	if !utf8.Valid(password) {
		return errors.New("operator password must be valid UTF-8")
	}

	var existing int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM operator_credentials WHERE id = 1`).Scan(&existing); err != nil {
		return fmt.Errorf("check operator initialization state: %w", err)
	}
	if existing != 0 {
		return ErrAlreadyInitialized
	}

	salt := make([]byte, operatorPasswordSaltSize)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return fmt.Errorf("generate operator password salt: %w", err)
	}
	passwordHash := argon2.IDKey(password, salt, argon2Iterations, argon2MemoryKiB, argon2Threads, operatorPasswordHashSize)
	defer clear(passwordHash)

	return storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM operator_credentials WHERE id = 1`).Scan(&count); err != nil {
			return fmt.Errorf("recheck operator initialization state: %w", err)
		}
		if count != 0 {
			return ErrAlreadyInitialized
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO operator_credentials (id, password_hash, password_salt, initialized_at)
			VALUES (1, ?, ?, ?)
		`, passwordHash, salt, time.Now().UTC().UnixMilli()); err != nil {
			return fmt.Errorf("persist operator credential: %w", err)
		}
		return nil
	})
}

// Login verifies the single operator password with Argon2id and creates an
// expiring session whose ID is stored only as a SHA-256 digest.
func Login(ctx context.Context, db *sql.DB, password []byte, now time.Time) (SessionCredentials, error) {
	if ctx == nil || db == nil {
		return SessionCredentials{}, errors.New("operator login requires a context and database")
	}
	nowMillis, err := validatedMillis(now)
	if err != nil {
		return SessionCredentials{}, err
	}
	if !allowLoginAttempt(now) {
		return SessionCredentials{}, ErrLoginRateLimited
	}
	if len(password) == 0 || len(password) > operatorPasswordMaxBytes {
		recordLoginFailure(now)
		return SessionCredentials{}, ErrInvalidCredentials
	}

	var storedHash, salt []byte
	if err := db.QueryRowContext(ctx, `
		SELECT password_hash, password_salt FROM operator_credentials WHERE id = 1
	`).Scan(&storedHash, &salt); err != nil || len(storedHash) != operatorPasswordHashSize || len(salt) != operatorPasswordSaltSize {
		recordLoginFailure(now)
		return SessionCredentials{}, ErrInvalidCredentials
	}
	candidate := argon2.IDKey(password, salt, argon2Iterations, argon2MemoryKiB, argon2Threads, operatorPasswordHashSize)
	matches := subtle.ConstantTimeCompare(candidate, storedHash)
	clear(candidate)
	if matches != 1 {
		recordLoginFailure(now)
		return SessionCredentials{}, ErrInvalidCredentials
	}

	sessionBytes := make([]byte, operatorSessionSecretSize)
	if _, err := io.ReadFull(rand.Reader, sessionBytes); err != nil {
		return SessionCredentials{}, errors.New("could not create operator session")
	}
	csrfBytes := make([]byte, operatorSessionSecretSize)
	if _, err := io.ReadFull(rand.Reader, csrfBytes); err != nil {
		return SessionCredentials{}, errors.New("could not create operator session")
	}

	sessionID := base64.RawURLEncoding.EncodeToString(sessionBytes)
	csrfToken := base64.RawURLEncoding.EncodeToString(csrfBytes)
	sessionHash := sha256.Sum256(sessionBytes)
	clear(sessionBytes)
	defer clear(csrfBytes)
	expires := time.UnixMilli(nowMillis).UTC().Add(operatorSessionDuration)
	expiresMillis := expires.UnixMilli()

	err = storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM operator_sessions WHERE expires_at <= ?`, nowMillis); err != nil {
			return fmt.Errorf("remove expired operator sessions: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO operator_sessions (session_id_hash, credential_id, expires_at, csrf_secret, created_at)
			VALUES (?, 1, ?, ?, ?)
		`, sessionHash[:], expiresMillis, csrfBytes, nowMillis); err != nil {
			return fmt.Errorf("persist operator session: %w", err)
		}
		return nil
	})
	if err != nil {
		return SessionCredentials{}, err
	}
	resetLoginAttempts()
	return SessionCredentials{SessionID: sessionID, CSRFToken: csrfToken, ExpiresAt: expires}, nil
}

// ValidateSession verifies the bearer session and returns its validated
// persisted metadata. The raw session ID is never looked up or stored directly.
func ValidateSession(ctx context.Context, db *sql.DB, sessionID string, now time.Time) (broker.OperatorSession, error) {
	if ctx == nil || db == nil {
		return broker.OperatorSession{}, errors.New("session validation requires a context and database")
	}
	nowMillis, err := validatedMillis(now)
	if err != nil {
		return broker.OperatorSession{}, err
	}
	sessionBytes, ok := decodeSessionSecret(sessionID)
	if !ok {
		return broker.OperatorSession{}, ErrInvalidSession
	}
	sessionHash := sha256.Sum256(sessionBytes)

	var expiresMillis, createdMillis int64
	var csrfBytes []byte
	err = db.QueryRowContext(ctx, `
		SELECT expires_at, csrf_secret, created_at
		FROM operator_sessions WHERE session_id_hash = ?
	`, sessionHash[:]).Scan(&expiresMillis, &csrfBytes, &createdMillis)
	if err != nil || expiresMillis <= nowMillis || len(csrfBytes) != operatorSessionSecretSize || createdMillis < 0 {
		return broker.OperatorSession{}, ErrInvalidSession
	}

	var session broker.OperatorSession
	copy(session.SessionIDHash[:], sessionHash[:])
	copy(session.CSRFSecret[:], csrfBytes)
	session.CreatedAt = time.UnixMilli(createdMillis).UTC()
	session.ExpiresAt = time.UnixMilli(expiresMillis).UTC()
	return session, nil
}

// ValidateCSRF checks the form token against the secret attached to the
// authenticated session using a constant-time comparison.
func ValidateCSRF(ctx context.Context, db *sql.DB, sessionID, csrfToken string, now time.Time) error {
	session, err := ValidateSession(ctx, db, sessionID, now)
	if err != nil {
		return ErrInvalidSession
	}
	csrfBytes, ok := decodeSessionSecret(csrfToken)
	if !ok || subtle.ConstantTimeCompare(csrfBytes, session.CSRFSecret[:]) != 1 {
		return errors.New("invalid CSRF token")
	}
	return nil
}

// Logout invalidates the session represented by the supplied bearer ID.
func Logout(ctx context.Context, db *sql.DB, sessionID string) error {
	if ctx == nil || db == nil {
		return errors.New("logout requires a context and database")
	}
	sessionBytes, ok := decodeSessionSecret(sessionID)
	if !ok {
		return ErrInvalidSession
	}
	sessionHash := sha256.Sum256(sessionBytes)
	return storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM operator_sessions WHERE session_id_hash = ?`, sessionHash[:]); err != nil {
			return fmt.Errorf("invalidate operator session: %w", err)
		}
		return nil
	})
}

func decodeSessionSecret(value string) ([]byte, bool) {
	if len(value) != base64.RawURLEncoding.EncodedLen(operatorSessionSecretSize) ||
		strings.TrimSpace(value) != value {
		return nil, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(decoded) != operatorSessionSecretSize ||
		base64.RawURLEncoding.EncodeToString(decoded) != value {
		return nil, false
	}
	return decoded, true
}

func validatedMillis(value time.Time) (int64, error) {
	if value.IsZero() || value.Before(time.Unix(0, 0)) {
		return 0, errors.New("timestamp must be a non-zero instant at or after the Unix epoch")
	}
	return value.UTC().UnixMilli(), nil
}

func allowLoginAttempt(now time.Time) bool {
	loginLimiter.Lock()
	defer loginLimiter.Unlock()
	resetExpiredLoginWindow(now)
	return !loginLimiter.blockedTill.After(now)
}

func recordLoginFailure(now time.Time) {
	loginLimiter.Lock()
	defer loginLimiter.Unlock()
	resetExpiredLoginWindow(now)
	loginLimiter.failures++
	if loginLimiter.failures >= loginFailureLimit {
		loginLimiter.blockedTill = now.Add(loginFailureWindow)
	}
}

func resetLoginAttempts() {
	loginLimiter.Lock()
	defer loginLimiter.Unlock()
	loginLimiter.failures = 0
	loginLimiter.windowStart = time.Time{}
	loginLimiter.blockedTill = time.Time{}
}

func resetExpiredLoginWindow(now time.Time) {
	if loginLimiter.windowStart.IsZero() || now.Sub(loginLimiter.windowStart) >= loginFailureWindow {
		loginLimiter.failures = 0
		loginLimiter.windowStart = now
		loginLimiter.blockedTill = time.Time{}
	}
}
