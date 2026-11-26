package broker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	"smartcar-broker/internal/storage"
)

const connectAttemptLifetime = 10 * time.Minute

var ErrInvalidConnectAttempt = errors.New("invalid, expired, or replayed Connect state")

// ConnectProvider performs the provider-facing operations needed by the
// operator-initiated Connect flow.
type ConnectProvider interface {
	BuildConnectURL(context.Context, RedirectURI, string) (string, error)
	VerifyConnection(context.Context, string) error
}

// ConnectConfig contains durable credential references and the private
// redirect URI. Credential contents are resolved only by the provider client.
type ConnectConfig struct {
	DB                       *sql.DB
	Provider                 ConnectProvider
	ApplicationIDReference   SecretReference
	ClientSecretReference    SecretReference
	ManagementTokenReference SecretReference
	RedirectURI              RedirectURI
	Now                      func() time.Time
}

// ConnectService coordinates single-use Connect state and durable connection
// outcomes. It never accepts or stores provider credential contents.
type ConnectService struct {
	db                       *sql.DB
	provider                 ConnectProvider
	applicationIDReference   SecretReference
	clientSecretReference    SecretReference
	managementTokenReference SecretReference
	redirectURI              RedirectURI
	now                      func() time.Time
}

// ConnectOutcome contains only sanitized connection state suitable for an
// operator-facing status page.
type ConnectOutcome struct {
	Connection Connection
	Succeeded  bool
}

// NewConnectService validates dependencies and credential references before
// any UI route can initiate authorization.
func NewConnectService(config ConnectConfig) (*ConnectService, error) {
	if config.DB == nil || config.Provider == nil ||
		config.ApplicationIDReference.IsZero() || config.ClientSecretReference.IsZero() ||
		config.ManagementTokenReference.IsZero() || config.RedirectURI.IsZero() {
		return nil, errors.New("Connect service requires storage, provider, protected credentials, and redirect URI")
	}
	if _, err := ParseSecretReference(config.ApplicationIDReference.String()); err != nil {
		return nil, err
	}
	if _, err := ParseSecretReference(config.ClientSecretReference.String()); err != nil {
		return nil, err
	}
	if _, err := ParseSecretReference(config.ManagementTokenReference.String()); err != nil {
		return nil, err
	}
	if _, err := ParseRedirectURI(config.RedirectURI.String()); err != nil {
		return nil, err
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	return &ConnectService{
		db:                       config.DB,
		provider:                 config.Provider,
		applicationIDReference:   config.ApplicationIDReference,
		clientSecretReference:    config.ClientSecretReference,
		managementTokenReference: config.ManagementTokenReference,
		redirectURI:              config.RedirectURI,
		now:                      config.Now,
	}, nil
}

// Start creates random browser state, stores only its digest bound to the
// validated operator session, and returns a Smartcar URL after durable commit.
func (s *ConnectService) Start(ctx context.Context, session OperatorSession) (string, error) {
	if s == nil || ctx == nil || s.db == nil || s.provider == nil || isZeroDigest(session.SessionIDHash[:]) {
		return "", errors.New("Connect start requires a service, context, and authenticated session")
	}
	nowMillis, err := unixMillis(s.now())
	if err != nil {
		return "", err
	}
	expiresAt := time.UnixMilli(nowMillis).UTC().Add(connectAttemptLifetime)
	stateBytes := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, stateBytes); err != nil {
		return "", errors.New("could not create Connect state")
	}
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	clear(stateBytes)
	digest := sha256.Sum256([]byte(state))
	// This row persists ConnectAttempt.stateDigest,
	// ConnectAttempt.initiatingSessionID, ConnectAttempt.expiresAt, and
	// ConnectAttempt.consumed from specs/001-smartcar-broker/data-model.md.
	attempt := ConnectAttempt{
		StateDigest:         StateDigest(digest),
		InitiatingSessionID: session.SessionIDHash,
		ExpiresAt:           expiresAt,
		Consumed:            false,
	}

	connectURL, err := s.provider.BuildConnectURL(ctx, s.redirectURI, state)
	if err != nil || !validConnectURL(connectURL, state) {
		return "", errors.New("could not create a valid Smartcar Connect URL")
	}
	connection := s.connection(ConnectionIncomplete, ProviderUserID{}, "", nil)
	if err := validateConnection(connection); err != nil {
		return "", errors.New("Connect configuration is invalid")
	}
	err = storage.WithTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM connect_attempts WHERE expires_at <= ?`, nowMillis); err != nil {
			return errors.New("could not clear expired Connect state")
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO connect_attempts(state_digest, initiating_session_id, expires_at, consumed)
			VALUES (?, ?, ?, 0)
		`, attempt.StateDigest[:], attempt.InitiatingSessionID[:], attempt.ExpiresAt.UnixMilli()); err != nil {
			return errors.New("could not persist Connect state")
		}
		if err := saveConnectionTx(ctx, tx, connection); err != nil {
			return errors.New("could not persist incomplete provider connection")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return connectURL, nil
}

// Complete validates and consumes one-time state before checking the provider.
// Expected provider failures are persisted as a sanitized error outcome.
func (s *ConnectService) Complete(
	ctx context.Context,
	session OperatorSession,
	state string,
	userID string,
	providerError string,
) (ConnectOutcome, error) {
	if s == nil || ctx == nil || s.db == nil || s.provider == nil || isZeroDigest(session.SessionIDHash[:]) {
		return ConnectOutcome{}, errors.New("Connect callback requires a service, context, and authenticated session")
	}
	now := s.now().UTC()
	nowMillis, err := unixMillis(now)
	if err != nil {
		return ConnectOutcome{}, err
	}
	if !validState(state) {
		return ConnectOutcome{}, ErrInvalidConnectAttempt
	}
	digest := sha256.Sum256([]byte(state))
	if err := s.consumeAttempt(ctx, digest, session.SessionIDHash, nowMillis); err != nil {
		return ConnectOutcome{}, err
	}

	if sanitizedConnectErrorCode(providerError) != "" {
		return s.persistOutcome(ctx, ConnectionError, ProviderUserID{}, FailureAuthenticationFailed, now)
	}
	parsedUserID, err := ParseProviderUserID(userID)
	if err != nil {
		return s.persistOutcome(ctx, ConnectionError, ProviderUserID{}, FailureProviderInvalidData, now)
	}
	if err := s.provider.VerifyConnection(ctx, parsedUserID.String()); err != nil {
		return s.persistOutcome(ctx, ConnectionError, ProviderUserID{}, FailureProviderUnavailable, now)
	}
	return s.persistOutcome(ctx, ConnectionActive, parsedUserID, "", now)
}

func (s *ConnectService) consumeAttempt(
	ctx context.Context,
	digest [32]byte,
	sessionHash SessionIDHash,
	nowMillis int64,
) error {
	err := storage.WithTx(ctx, s.db, func(tx *sql.Tx) error {
		var (
			storedDigest  []byte
			storedSession []byte
			expiresAt     int64
			consumed      int
		)
		err := tx.QueryRowContext(ctx, `
			SELECT state_digest, initiating_session_id, expires_at, consumed
			FROM connect_attempts WHERE state_digest = ?
		`, digest[:]).Scan(&storedDigest, &storedSession, &expiresAt, &consumed)
		if err != nil || len(storedDigest) != len(digest) || len(storedSession) != len(sessionHash) ||
			subtle.ConstantTimeCompare(storedDigest, digest[:]) != 1 ||
			subtle.ConstantTimeCompare(storedSession, sessionHash[:]) != 1 ||
			expiresAt <= nowMillis || consumed != 0 {
			return ErrInvalidConnectAttempt
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE connect_attempts SET consumed = 1
			WHERE state_digest = ? AND initiating_session_id = ?
			  AND expires_at > ? AND consumed = 0
		`, digest[:], sessionHash[:], nowMillis)
		if err != nil {
			return errors.New("could not consume Connect state")
		}
		updated, err := result.RowsAffected()
		if err != nil || updated != 1 {
			return ErrInvalidConnectAttempt
		}
		return nil
	})
	if errors.Is(err, ErrInvalidConnectAttempt) {
		return ErrInvalidConnectAttempt
	}
	return err
}

func (s *ConnectService) persistOutcome(
	ctx context.Context,
	state ConnectionState,
	userID ProviderUserID,
	failure FailureCategory,
	now time.Time,
) (ConnectOutcome, error) {
	connection := s.connection(state, userID, failure, nil)
	if failure != "" {
		failedAt := now.UTC()
		connection.LastErrorTime = &failedAt
	}
	if err := SaveConnection(ctx, s.db, connection); err != nil {
		return ConnectOutcome{}, errors.New("could not persist provider connection outcome")
	}
	return ConnectOutcome{Connection: connection, Succeeded: state == ConnectionActive}, nil
}

func (s *ConnectService) connection(
	state ConnectionState,
	userID ProviderUserID,
	failure FailureCategory,
	failureAt *time.Time,
) Connection {
	// Persist Connection.id, state, providerUserID, lastError,
	// lastErrorTime, applicationIDReference, clientSecretReference,
	// managementTokenReference, and redirectURI as defined in
	// specs/001-smartcar-broker/data-model.md.
	return Connection{
		ID:                       ConnectionID{value: primaryConnectionID},
		State:                    state,
		ProviderUserID:           userID,
		LastError:                failure,
		LastErrorTime:            failureAt,
		ApplicationIDReference:   s.applicationIDReference,
		ClientSecretReference:    s.clientSecretReference,
		ManagementTokenReference: s.managementTokenReference,
		RedirectURI:              s.redirectURI,
	}
}

func saveConnectionTx(ctx context.Context, tx *sql.Tx, connection Connection) error {
	if err := validateConnection(connection); err != nil {
		return err
	}
	var lastError, lastErrorTime any
	if connection.LastError != "" {
		lastError = string(connection.LastError)
		value, err := unixMillis(*connection.LastErrorTime)
		if err != nil {
			return err
		}
		lastErrorTime = value
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO connections (
			id, state, provider_user_id, last_error, last_error_time,
			application_id_reference, client_secret_reference,
			management_token_reference, redirect_uri
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			state = excluded.state,
			provider_user_id = excluded.provider_user_id,
			last_error = excluded.last_error,
			last_error_time = excluded.last_error_time,
			application_id_reference = excluded.application_id_reference,
			client_secret_reference = excluded.client_secret_reference,
			management_token_reference = excluded.management_token_reference,
			redirect_uri = excluded.redirect_uri
	`,
		connection.ID.String(), string(connection.State), nullableValue(connection.ProviderUserID.String()),
		lastError, lastErrorTime, nullableValue(connection.ApplicationIDReference.String()),
		nullableValue(connection.ClientSecretReference.String()),
		nullableValue(connection.ManagementTokenReference.String()),
		nullableValue(connection.RedirectURI.String()),
	)
	return err
}

func validConnectURL(raw, state string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host == "connect.smartcar.com" &&
		parsed.Path == "/oauth/authorize" && parsed.Query().Get("state") == state &&
		parsed.Query().Get("response_type") == "none"
}

func validState(value string) bool {
	if len(value) < 32 || len(value) > 256 {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '-' || character == '_') {
			return false
		}
	}
	return true
}

func isZeroDigest(value []byte) bool {
	if len(value) != 32 {
		return true
	}
	var zero [32]byte
	return subtle.ConstantTimeCompare(value, zero[:]) == 1
}

func sanitizedConnectErrorCode(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
