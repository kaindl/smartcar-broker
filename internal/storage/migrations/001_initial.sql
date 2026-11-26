-- Initial durable schema for the broker.
-- The migration runner executes this script inside one BEGIN IMMEDIATE /
-- COMMIT transaction and updates PRAGMA user_version only on commit.
-- All *_at integer columns are UTC Unix milliseconds. Secrets are never stored
-- in recoverable plaintext; *_reference values identify protected secret files.

CREATE TABLE connections (
    id TEXT PRIMARY KEY NOT NULL CHECK (id = 'primary'),
    state TEXT NOT NULL CHECK (state IN ('incomplete', 'active', 'error')),
    provider_user_id TEXT UNIQUE,
    last_error TEXT CHECK (last_error IS NULL OR length(last_error) BETWEEN 1 AND 120),
    last_error_time INTEGER CHECK (last_error_time IS NULL OR last_error_time >= 0),
    application_id_reference TEXT,
    client_secret_reference TEXT,
    management_token_reference TEXT,
    redirect_uri TEXT,
    CHECK ((last_error IS NULL) = (last_error_time IS NULL)),
    CHECK (state <> 'active' OR provider_user_id IS NOT NULL)
);

CREATE TABLE connect_attempts (
    state_digest BLOB PRIMARY KEY NOT NULL CHECK (length(state_digest) = 32),
    -- SHA-256 digest of the initiating operator session identifier, never the
    -- bearer session identifier itself.
    initiating_session_id BLOB NOT NULL CHECK (length(initiating_session_id) = 32),
    expires_at INTEGER NOT NULL CHECK (expires_at > 0),
    consumed INTEGER NOT NULL DEFAULT 0 CHECK (consumed IN (0, 1))
);

CREATE INDEX connect_attempts_expiry_idx ON connect_attempts (expires_at);

CREATE TABLE managed_vehicles (
    provider_vehicle_id TEXT PRIMARY KEY NOT NULL CHECK (length(provider_vehicle_id) > 0),
    connection_id TEXT NOT NULL REFERENCES connections (id) ON DELETE RESTRICT,
    registered INTEGER NOT NULL DEFAULT 0 CHECK (registered IN (0, 1)),
    registration_generation INTEGER NOT NULL DEFAULT 0 CHECK (registration_generation >= 0),
    latest_cached_data_observation_time INTEGER
        CHECK (latest_cached_data_observation_time IS NULL OR latest_cached_data_observation_time >= 0)
);

CREATE INDEX managed_vehicles_registered_idx
    ON managed_vehicles (registered, provider_vehicle_id);

CREATE TABLE notifications (
    event_id TEXT PRIMARY KEY NOT NULL CHECK (length(event_id) > 0),
    vehicle_id TEXT NOT NULL REFERENCES managed_vehicles (provider_vehicle_id) ON DELETE RESTRICT,
    sequence INTEGER CHECK (sequence IS NULL OR sequence >= 0),
    received_at INTEGER NOT NULL CHECK (received_at >= 0),
    json_bytes BLOB NOT NULL CHECK (length(json_bytes) > 0),
    processing_state TEXT NOT NULL
        CHECK (processing_state IN ('accepted', 'ignored', 'provider_error'))
);

CREATE INDEX notifications_vehicle_sequence_idx
    ON notifications (vehicle_id, sequence DESC, received_at DESC);

CREATE TABLE raw_snapshots (
    vehicle_id TEXT PRIMARY KEY NOT NULL
        REFERENCES managed_vehicles (provider_vehicle_id) ON DELETE RESTRICT,
    event_id TEXT NOT NULL UNIQUE REFERENCES notifications (event_id) ON DELETE RESTRICT,
    receipt_time INTEGER NOT NULL CHECK (receipt_time >= 0),
    sequence INTEGER NOT NULL CHECK (sequence >= 0),
    raw_json BLOB NOT NULL CHECK (length(raw_json) > 0)
);

CREATE TABLE signal_projections (
    vehicle_id TEXT NOT NULL
        REFERENCES managed_vehicles (provider_vehicle_id) ON DELETE RESTRICT,
    signal_code TEXT NOT NULL CHECK (length(signal_code) > 0),
    -- JSON scalar text preserves the validated value's original JSON type.
    validated_value TEXT,
    unit TEXT,
    provider_retrieval_time INTEGER
        CHECK (provider_retrieval_time IS NULL OR provider_retrieval_time >= 0),
    broker_observed_time INTEGER NOT NULL CHECK (broker_observed_time >= 0),
    source TEXT NOT NULL CHECK (source IN ('webhook', 'startup_refresh')),
    error TEXT CHECK (error IS NULL OR length(error) BETWEEN 1 AND 120),
    PRIMARY KEY (vehicle_id, signal_code),
    CHECK (validated_value IS NOT NULL OR error IS NOT NULL)
);

CREATE INDEX signal_projections_observation_idx
    ON signal_projections (vehicle_id, broker_observed_time DESC);

CREATE TABLE app_tokens (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    label TEXT NOT NULL CHECK (length(label) BETWEEN 1 AND 100),
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    revoked_at INTEGER CHECK (revoked_at IS NULL OR revoked_at >= created_at),
    secret_hash BLOB NOT NULL UNIQUE CHECK (length(secret_hash) = 32)
);

CREATE INDEX app_tokens_active_idx ON app_tokens (revoked_at, created_at);

CREATE TABLE operator_credentials (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    password_hash BLOB NOT NULL CHECK (length(password_hash) >= 16),
    password_salt BLOB NOT NULL CHECK (length(password_salt) >= 16),
    initialized_at INTEGER NOT NULL CHECK (initialized_at >= 0)
);

CREATE TABLE operator_sessions (
    session_id_hash BLOB PRIMARY KEY NOT NULL CHECK (length(session_id_hash) = 32),
    credential_id INTEGER NOT NULL DEFAULT 1
        REFERENCES operator_credentials (id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL CHECK (expires_at > 0),
    csrf_secret BLOB NOT NULL CHECK (length(csrf_secret) >= 32),
    created_at INTEGER NOT NULL CHECK (created_at >= 0)
);

CREATE INDEX operator_sessions_expiry_idx ON operator_sessions (expires_at);

CREATE TABLE startup_refresh_configuration (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    freshness_threshold_seconds INTEGER NOT NULL DEFAULT 300
        CHECK (freshness_threshold_seconds > 0)
);

INSERT INTO startup_refresh_configuration (id, freshness_threshold_seconds)
VALUES (1, 300);

CREATE TABLE failure_states (
    scope TEXT PRIMARY KEY NOT NULL CHECK (length(scope) BETWEEN 1 AND 120),
    sanitized_category TEXT NOT NULL CHECK (length(sanitized_category) BETWEEN 1 AND 120),
    occurred_at INTEGER NOT NULL CHECK (occurred_at >= 0),
    retry_at INTEGER CHECK (retry_at IS NULL OR retry_at >= occurred_at)
);

PRAGMA user_version = 1;
