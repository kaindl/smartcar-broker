package broker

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
	"time"

	"smartcar-broker/internal/storage"
)

const (
	appTokenSecretPrefix = "scb_"
	appTokenIDPrefix     = "token_"
	appTokenSecretBytes  = 32
	appTokenIDBytes      = 16
)

// AppTokenSummary contains only fields safe to return when listing tokens.
type AppTokenSummary struct {
	ID        string
	Label     string
	CreatedAt time.Time
	RevokedAt *time.Time
}

// CreateAppToken generates a cryptographically random bearer token, persists
// only its one-way SHA-256 hash, and returns the plaintext secret once.
func CreateAppToken(ctx context.Context, db *sql.DB, label AppTokenLabel, now time.Time) (AppToken, string, error) {
	if ctx == nil || db == nil {
		return AppToken{}, "", errors.New("token creation requires a context and database")
	}
	validatedLabel, err := NewAppTokenLabel(label.String())
	if err != nil || validatedLabel.IsZero() {
		return AppToken{}, "", errors.New("invalid application token label")
	}
	createdAt, err := unixMillis(now)
	if err != nil {
		return AppToken{}, "", fmt.Errorf("invalid token creation time: %w", err)
	}

	secretBytes := make([]byte, appTokenSecretBytes)
	if _, err := io.ReadFull(rand.Reader, secretBytes); err != nil {
		return AppToken{}, "", fmt.Errorf("generate application token secret: %w", err)
	}
	secret := appTokenSecretPrefix + base64.RawURLEncoding.EncodeToString(secretBytes)
	secretHash := sha256.Sum256([]byte(secret))

	idBytes := make([]byte, appTokenIDBytes)
	if _, err := io.ReadFull(rand.Reader, idBytes); err != nil {
		return AppToken{}, "", fmt.Errorf("generate application token ID: %w", err)
	}
	id, err := ParseAppTokenID(appTokenIDPrefix + base64.RawURLEncoding.EncodeToString(idBytes))
	if err != nil {
		return AppToken{}, "", err
	}

	token := AppToken{
		ID:         id,
		Label:      validatedLabel,
		CreatedAt:  time.UnixMilli(createdAt).UTC(),
		SecretHash: TokenSecretHash(secretHash),
	}
	err = storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO app_tokens (id, label, created_at, secret_hash)
			VALUES (?, ?, ?, ?)
		`, token.ID.String(), token.Label.String(), createdAt, secretHash[:])
		if err != nil {
			return fmt.Errorf("persist application token: %w", err)
		}
		return nil
	})
	if err != nil {
		return AppToken{}, "", err
	}
	return token, secret, nil
}

// ListAppTokens lists token metadata without returning any bearer secret or
// stored secret hash.
func ListAppTokens(ctx context.Context, db *sql.DB) ([]AppTokenSummary, error) {
	if ctx == nil || db == nil {
		return nil, errors.New("token listing requires a context and database")
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, label, created_at, revoked_at
		FROM app_tokens ORDER BY created_at DESC, id
	`)
	if err != nil {
		return nil, fmt.Errorf("list application tokens: %w", err)
	}
	defer rows.Close()

	tokens := make([]AppTokenSummary, 0)
	for rows.Next() {
		var (
			rawID     string
			rawLabel  string
			createdAt int64
			revokedAt sql.NullInt64
		)
		if err := rows.Scan(&rawID, &rawLabel, &createdAt, &revokedAt); err != nil {
			return nil, fmt.Errorf("read application token metadata: %w", err)
		}
		id, err := ParseAppTokenID(rawID)
		if err != nil {
			return nil, err
		}
		label, err := NewAppTokenLabel(rawLabel)
		if err != nil {
			return nil, err
		}
		token := AppTokenSummary{
			ID:        id.String(),
			Label:     label.String(),
			CreatedAt: time.UnixMilli(createdAt).UTC(),
		}
		if revokedAt.Valid {
			value := time.UnixMilli(revokedAt.Int64).UTC()
			token.RevokedAt = &value
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate application tokens: %w", err)
	}
	return tokens, nil
}

// RevokeAppToken persists revocation. Repeating the operation is safe and
// retains the original revocation time.
func RevokeAppToken(ctx context.Context, db *sql.DB, id AppTokenID, at time.Time) error {
	if ctx == nil || db == nil {
		return errors.New("token revocation requires a context and database")
	}
	if id.IsZero() {
		return errors.New("application token ID is required")
	}
	if _, err := ParseAppTokenID(id.String()); err != nil {
		return err
	}
	revokedAt, err := unixMillis(at)
	if err != nil {
		return fmt.Errorf("invalid token revocation time: %w", err)
	}

	return storage.WithTx(ctx, db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE app_tokens SET revoked_at = COALESCE(revoked_at, ?)
			WHERE id = ?
		`, revokedAt, id.String())
		if err != nil {
			return fmt.Errorf("revoke application token: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("check application token revocation: %w", err)
		}
		if affected == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// VerifyAppToken checks a presented bearer secret against all stored hashes in
// constant time and rejects revoked tokens.
func VerifyAppToken(ctx context.Context, db *sql.DB, secret string) (bool, error) {
	if ctx == nil || db == nil {
		return false, errors.New("token verification requires a context and database")
	}
	digest, ok := appTokenDigest(secret)
	if !ok {
		return false, nil
	}

	rows, err := db.QueryContext(ctx, `SELECT secret_hash, revoked_at FROM app_tokens`)
	if err != nil {
		return false, fmt.Errorf("verify application token: %w", err)
	}
	defer rows.Close()

	match := 0
	for rows.Next() {
		var (
			storedHash []byte
			revokedAt  sql.NullInt64
		)
		if err := rows.Scan(&storedHash, &revokedAt); err != nil {
			return false, fmt.Errorf("read application token hash: %w", err)
		}
		if len(storedHash) != sha256.Size {
			continue
		}
		equal := subtle.ConstantTimeCompare(storedHash, digest[:])
		if equal == 1 && !revokedAt.Valid {
			match = 1
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("iterate application token hashes: %w", err)
	}
	return match == 1, nil
}

func appTokenDigest(secret string) ([sha256.Size]byte, bool) {
	if !strings.HasPrefix(secret, appTokenSecretPrefix) {
		return [sha256.Size]byte{}, false
	}
	if len(secret) != len(appTokenSecretPrefix)+base64.RawURLEncoding.EncodedLen(appTokenSecretBytes) {
		return [sha256.Size]byte{}, false
	}
	encoded := strings.TrimPrefix(secret, appTokenSecretPrefix)
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(decoded) != appTokenSecretBytes ||
		base64.RawURLEncoding.EncodeToString(decoded) != encoded {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256([]byte(secret)), true
}
