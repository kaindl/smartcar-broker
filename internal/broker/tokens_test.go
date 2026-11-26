package broker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartcar-broker/internal/storage"
)

func openTokenTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close token test database: %v", err)
		}
	})
	return db
}

func TestAppTokenSecretHashAndRevocation(t *testing.T) {
	ctx := context.Background()
	db := openTokenTestDB(t)
	label, err := NewAppTokenLabel("test client")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)

	token, secret, err := CreateAppToken(ctx, db, label, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) != len(appTokenSecretPrefix)+base64EncodedSecretLength {
		t.Fatalf("unexpected token secret length: %d", len(secret))
	}
	if want := sha256.Sum256([]byte(secret)); token.SecretHash != TokenSecretHash(want) {
		t.Fatal("returned token hash does not match the persisted secret")
	}

	var storedHash []byte
	if err := db.QueryRow(`SELECT secret_hash FROM app_tokens WHERE id = ?`, token.ID.String()).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if string(storedHash) == secret || len(storedHash) != sha256.Size {
		t.Fatal("token secret was stored in recoverable plaintext or invalid hash form")
	}
	valid, err := VerifyAppToken(ctx, db, secret)
	if err != nil || !valid {
		t.Fatalf("new token verification = %v, %v", valid, err)
	}
	for _, invalid := range []string{"", "scb_invalid", secret + "extra", "Bearer " + secret} {
		valid, err := VerifyAppToken(ctx, db, invalid)
		if err != nil || valid {
			t.Errorf("invalid token %q verified: %v, %v", invalid, valid, err)
		}
	}

	listed, err := ListAppTokens(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) == "" ||
		!strings.Contains(string(encoded), token.ID.String()) ||
		!strings.Contains(string(encoded), label.String()) ||
		strings.Contains(string(encoded), secret) ||
		strings.Contains(string(encoded), string(storedHash)) {
		t.Fatal("token listing exposed secret material")
	}

	firstRevocation := now.Add(time.Minute)
	if err := RevokeAppToken(ctx, db, token.ID, firstRevocation); err != nil {
		t.Fatal(err)
	}
	if err := RevokeAppToken(ctx, db, token.ID, firstRevocation.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	valid, err = VerifyAppToken(ctx, db, secret)
	if err != nil || valid {
		t.Fatalf("revoked token verification = %v, %v", valid, err)
	}

	var rawRevocation int64
	if err := db.QueryRow(`SELECT revoked_at FROM app_tokens WHERE id = ?`, token.ID.String()).Scan(&rawRevocation); err != nil {
		t.Fatal(err)
	}
	if !time.UnixMilli(rawRevocation).UTC().Equal(firstRevocation) {
		t.Fatalf("repeated revocation changed the original timestamp: %d", rawRevocation)
	}
}

func TestTokenInputsAreValidated(t *testing.T) {
	ctx := context.Background()
	db := openTokenTestDB(t)
	if _, _, err := CreateAppToken(ctx, db, AppTokenLabel{}, time.Now()); err == nil {
		t.Fatal("empty token label accepted")
	}
	label, err := NewAppTokenLabel("valid")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateAppToken(ctx, db, label, time.Time{}); err == nil {
		t.Fatal("zero token creation time accepted")
	}
	id, err := ParseAppTokenID("missing-token")
	if err != nil {
		t.Fatal(err)
	}
	err = RevokeAppToken(ctx, db, id, time.Now())
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("revoking unknown token error = %v, want sql.ErrNoRows", err)
	}
}

const base64EncodedSecretLength = 43
