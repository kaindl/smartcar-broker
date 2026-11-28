// Package broker contains reusable, storage-independent broker domain types.
package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxIdentifierLength = 256
	maxFailureText      = 120
	primaryConnectionID = "primary"
)

// ConnectionID identifies the broker's single provider connection.
type ConnectionID struct{ value string }

func ParseConnectionID(value string) (ConnectionID, error) {
	if value != primaryConnectionID {
		return ConnectionID{}, errors.New("invalid connection ID")
	}
	return ConnectionID{value: value}, nil
}

func (id ConnectionID) String() string { return id.value }
func (id ConnectionID) IsZero() bool   { return id.value == "" }

// VehicleID is a validated provider vehicle identifier.
type VehicleID struct{ value string }

func ParseVehicleID(value string) (VehicleID, error) {
	if err := validateIdentifier(value, maxIdentifierLength); err != nil {
		return VehicleID{}, fmt.Errorf("invalid vehicle ID: %w", err)
	}
	return VehicleID{value: value}, nil
}

func (id VehicleID) String() string { return id.value }
func (id VehicleID) IsZero() bool   { return id.value == "" }

// ProviderUserID is a validated provider account identifier.
type ProviderUserID struct{ value string }

func ParseProviderUserID(value string) (ProviderUserID, error) {
	if err := validateIdentifier(value, maxIdentifierLength); err != nil {
		return ProviderUserID{}, fmt.Errorf("invalid provider user ID: %w", err)
	}
	return ProviderUserID{value: value}, nil
}

func (id ProviderUserID) String() string { return id.value }
func (id ProviderUserID) IsZero() bool   { return id.value == "" }

// EventID is a validated provider event identifier.
type EventID struct{ value string }

func ParseEventID(value string) (EventID, error) {
	if err := validateIdentifier(value, maxIdentifierLength); err != nil {
		return EventID{}, fmt.Errorf("invalid event ID: %w", err)
	}
	return EventID{value: value}, nil
}

func (id EventID) String() string { return id.value }
func (id EventID) IsZero() bool   { return id.value == "" }

// AppTokenID is a validated local application-token identifier.
type AppTokenID struct{ value string }

func ParseAppTokenID(value string) (AppTokenID, error) {
	if err := validateIdentifier(value, maxIdentifierLength); err != nil {
		return AppTokenID{}, fmt.Errorf("invalid application token ID: %w", err)
	}
	return AppTokenID{value: value}, nil
}

func (id AppTokenID) String() string { return id.value }
func (id AppTokenID) IsZero() bool   { return id.value == "" }

// SignalCode is a validated provider signal identifier.
type SignalCode struct{ value string }

func ParseSignalCode(value string) (SignalCode, error) {
	if err := validateIdentifier(value, maxIdentifierLength); err != nil {
		return SignalCode{}, fmt.Errorf("invalid signal code: %w", err)
	}
	return SignalCode{value: value}, nil
}

func (code SignalCode) String() string { return code.value }
func (code SignalCode) IsZero() bool   { return code.value == "" }

// SecretReference names an externally protected credential; it is not the
// credential itself.
type SecretReference struct{ value string }

func ParseSecretReference(value string) (SecretReference, error) {
	if err := validateIdentifier(value, 4096); err != nil {
		return SecretReference{}, fmt.Errorf("invalid secret reference: %w", err)
	}
	return SecretReference{value: value}, nil
}

func (ref SecretReference) String() string { return ref.value }
func (ref SecretReference) IsZero() bool   { return ref.value == "" }

// RedirectURI is an absolute HTTPS URI suitable for the private operator
// browser flow. Network reachability and provider registration are deployment
// concerns and are not inferred from the URI itself.
type RedirectURI struct{ value string }

func ParseRedirectURI(value string) (RedirectURI, error) {
	parsed, err := url.Parse(value)
	if err != nil {
		return RedirectURI{}, fmt.Errorf("invalid redirect URI: %w", err)
	}
	if !parsed.IsAbs() || !strings.EqualFold(parsed.Scheme, "https") || parsed.Hostname() == "" {
		return RedirectURI{}, errors.New("redirect URI must be an absolute HTTPS URI")
	}
	if parsed.User != nil || parsed.Fragment != "" || parsed.Opaque != "" {
		return RedirectURI{}, errors.New("redirect URI contains a prohibited component")
	}
	return RedirectURI{value: parsed.String()}, nil
}

func (uri RedirectURI) String() string { return uri.value }
func (uri RedirectURI) IsZero() bool   { return uri.value == "" }

// AppTokenLabel is a bounded, printable operator-supplied token label.
type AppTokenLabel struct{ value string }

func NewAppTokenLabel(value string) (AppTokenLabel, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 100 || !utf8.ValidString(value) {
		return AppTokenLabel{}, errors.New("token label must contain 1 to 100 UTF-8 bytes")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return AppTokenLabel{}, errors.New("token label contains a control character")
		}
	}
	return AppTokenLabel{value: value}, nil
}

func (label AppTokenLabel) String() string { return label.value }
func (label AppTokenLabel) IsZero() bool   { return label.value == "" }

// Fixed-size digests prevent accidentally passing variable-length values where
// a one-way digest is required.
type StateDigest [32]byte
type SessionIDHash [32]byte
type TokenSecretHash [32]byte

type ConnectionState string

const (
	ConnectionIncomplete ConnectionState = "incomplete"
	ConnectionActive     ConnectionState = "active"
	ConnectionError      ConnectionState = "error"
)

func (state ConnectionState) Valid() bool {
	return state == ConnectionIncomplete || state == ConnectionActive || state == ConnectionError
}

type NotificationProcessingState string

const (
	NotificationAccepted      NotificationProcessingState = "accepted"
	NotificationIgnored       NotificationProcessingState = "ignored"
	NotificationProviderError NotificationProcessingState = "provider_error"
)

func (state NotificationProcessingState) Valid() bool {
	return state == NotificationAccepted || state == NotificationIgnored || state == NotificationProviderError
}

type SignalSource string

const (
	SignalSourceWebhook        SignalSource = "webhook"
	SignalSourceStartupRefresh SignalSource = "startup_refresh"
)

func (source SignalSource) Valid() bool {
	return source == SignalSourceWebhook || source == SignalSourceStartupRefresh
}

type FailureCategory string

const (
	FailureProviderUnavailable  FailureCategory = "provider_unavailable"
	FailureProviderInvalidData  FailureCategory = "provider_invalid_data"
	FailureInvalidSignature     FailureCategory = "invalid_signature"
	FailureStorageUnavailable   FailureCategory = "storage_unavailable"
	FailureAuthenticationFailed FailureCategory = "authentication_failed"
	FailureRateLimited          FailureCategory = "rate_limited"
	FailureUnknown              FailureCategory = "unknown"
)

func ParseFailureCategory(value string) (FailureCategory, error) {
	category := FailureCategory(value)
	switch category {
	case FailureProviderUnavailable, FailureProviderInvalidData, FailureInvalidSignature,
		FailureStorageUnavailable, FailureAuthenticationFailed, FailureRateLimited, FailureUnknown:
		return category, nil
	default:
		return "", errors.New("unknown failure category")
	}
}

// FailureScope is a bounded, non-secret label identifying the subsystem whose
// most recent sanitized failure is retained.
type FailureScope struct{ value string }

func ParseFailureScope(value string) (FailureScope, error) {
	if err := validateIdentifier(value, maxFailureText); err != nil {
		return FailureScope{}, fmt.Errorf("invalid failure scope: %w", err)
	}
	return FailureScope{value: value}, nil
}

func (scope FailureScope) String() string { return scope.value }
func (scope FailureScope) IsZero() bool   { return scope.value == "" }

// RawJSON is a validated JSON object whose original bytes are preserved.
type RawJSON struct{ bytes []byte }

func NewRawJSON(value []byte) (RawJSON, error) {
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(value) {
		return RawJSON{}, errors.New("raw event must be a valid JSON object")
	}
	return RawJSON{bytes: bytes.Clone(value)}, nil
}

func (raw RawJSON) Bytes() []byte { return bytes.Clone(raw.bytes) }

func (raw RawJSON) MarshalJSON() ([]byte, error) {
	if len(raw.bytes) == 0 || !json.Valid(raw.bytes) {
		return nil, errors.New("invalid zero-value raw JSON")
	}
	return bytes.Clone(raw.bytes), nil
}

func (raw *RawJSON) UnmarshalJSON(value []byte) error {
	if raw == nil {
		return errors.New("cannot unmarshal raw JSON into nil receiver")
	}
	parsed, err := NewRawJSON(value)
	if err != nil {
		return err
	}
	*raw = parsed
	return nil
}

// ValidatedValue stores one JSON scalar without losing its JSON type.
type ValidatedValue struct{ encoded []byte }

func ParseValidatedValue(encoded []byte) (ValidatedValue, error) {
	if !json.Valid(encoded) {
		return ValidatedValue{}, errors.New("signal value is not valid JSON")
	}

	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return ValidatedValue{}, fmt.Errorf("decode signal value: %w", err)
	}
	switch scalar := value.(type) {
	case bool, string:
		// Supported scalar types.
	case json.Number:
		number, err := scalar.Float64()
		if err != nil || math.IsInf(number, 0) || math.IsNaN(number) {
			return ValidatedValue{}, errors.New("signal number is outside the supported range")
		}
	default:
		return ValidatedValue{}, errors.New("signal value must be a JSON number, string, or boolean")
	}
	return ValidatedValue{encoded: bytes.Clone(encoded)}, nil
}

func (value ValidatedValue) Bytes() []byte { return bytes.Clone(value.encoded) }

func (value ValidatedValue) MarshalJSON() ([]byte, error) {
	if len(value.encoded) == 0 || !json.Valid(value.encoded) {
		return nil, errors.New("invalid zero-value signal value")
	}
	return bytes.Clone(value.encoded), nil
}

func (value *ValidatedValue) UnmarshalJSON(encoded []byte) error {
	if value == nil {
		return errors.New("cannot unmarshal signal value into nil receiver")
	}
	parsed, err := ParseValidatedValue(encoded)
	if err != nil {
		return err
	}
	*value = parsed
	return nil
}

type FreshnessThresholdSeconds int64

func NewFreshnessThresholdSeconds(value int64) (FreshnessThresholdSeconds, error) {
	if value <= 0 {
		return 0, errors.New("freshness threshold must be positive")
	}
	return FreshnessThresholdSeconds(value), nil
}

type Connection struct {
	ID                       ConnectionID
	State                    ConnectionState
	ProviderUserID           ProviderUserID
	LastError                FailureCategory
	LastErrorTime            *time.Time
	ApplicationIDReference   SecretReference
	ClientSecretReference    SecretReference
	ManagementTokenReference SecretReference
	RedirectURI              RedirectURI
}

type ConnectAttempt struct {
	StateDigest         StateDigest
	InitiatingSessionID SessionIDHash
	ExpiresAt           time.Time
	Consumed            bool
}

type ManagedVehicle struct {
	ProviderVehicleID               VehicleID
	ConnectionID                    ConnectionID
	Registered                      bool
	RegistrationGeneration          uint64
	LatestCachedDataObservationTime *time.Time
	CleanupState                    VehicleCleanupState
	CleanupFailure                  FailureCategory
	CleanupAttemptedAt              *time.Time
}

type VehicleCleanupState string

const (
	VehicleCleanupNone    VehicleCleanupState = "none"
	VehicleCleanupPending VehicleCleanupState = "pending"
	VehicleCleanupFailed  VehicleCleanupState = "failed"
)

type Notification struct {
	EventID         EventID
	VehicleID       VehicleID
	Sequence        *uint64
	ReceivedAt      time.Time
	JSONBytes       RawJSON
	ProcessingState NotificationProcessingState
}

type RawSnapshot struct {
	VehicleID   VehicleID
	EventID     EventID
	ReceiptTime time.Time
	Sequence    uint64
	RawJSON     RawJSON
}

type SignalProjection struct {
	VehicleID             VehicleID
	SignalCode            SignalCode
	ValidatedValue        *ValidatedValue
	Unit                  string
	ProviderRetrievalTime *time.Time
	BrokerObservedTime    time.Time
	Source                SignalSource
	Error                 FailureCategory
}

type AppToken struct {
	ID         AppTokenID
	Label      AppTokenLabel
	CreatedAt  time.Time
	RevokedAt  *time.Time
	SecretHash TokenSecretHash `json:"-"`
}

type OperatorCredential struct {
	PasswordHash  []byte
	PasswordSalt  []byte
	InitializedAt time.Time
}

type OperatorSession struct {
	SessionIDHash SessionIDHash
	ExpiresAt     time.Time
	CSRFSecret    [32]byte
	CreatedAt     time.Time
}

type StartupRefreshConfiguration struct {
	FreshnessThresholdSeconds FreshnessThresholdSeconds
}

type FailureState struct {
	Scope             FailureScope
	SanitizedCategory FailureCategory
	OccurredAt        time.Time
	RetryAt           *time.Time
}

func validateIdentifier(value string, maxLength int) error {
	if value == "" || len(value) > maxLength || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return errors.New("value is empty, oversized, malformed, or padded")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.New("value contains a control character")
		}
	}
	return nil
}
