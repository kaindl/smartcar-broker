-- Durable vehicle cleanup and event-ID retention independent from payload rows.
ALTER TABLE managed_vehicles
    ADD COLUMN cleanup_state TEXT NOT NULL DEFAULT 'none'
        CHECK (cleanup_state IN ('none', 'pending', 'failed'));
ALTER TABLE managed_vehicles
    ADD COLUMN cleanup_failure TEXT
        CHECK (cleanup_failure IS NULL OR cleanup_failure IN ('storage_unavailable', 'unknown'));
ALTER TABLE managed_vehicles
    ADD COLUMN cleanup_attempted_at INTEGER
        CHECK (cleanup_attempted_at IS NULL OR cleanup_attempted_at >= 0);

CREATE TABLE event_deduplication (
    event_id TEXT PRIMARY KEY NOT NULL CHECK (length(event_id) > 0),
    first_seen_at INTEGER NOT NULL CHECK (first_seen_at >= 0),
    expires_at INTEGER NOT NULL CHECK (expires_at > first_seen_at)
);

CREATE INDEX event_deduplication_expiry_idx
    ON event_deduplication (expires_at);

INSERT INTO event_deduplication (event_id, first_seen_at, expires_at)
SELECT event_id, received_at, received_at + 604800000
FROM notifications;

-- Older versions retained webhook payloads after unregister. Hide such rows
-- immediately and let startup/operator cleanup retry after migration.
UPDATE managed_vehicles
SET cleanup_state = 'pending'
WHERE registered = 0 AND (
    EXISTS (SELECT 1 FROM notifications WHERE vehicle_id = managed_vehicles.provider_vehicle_id) OR
    EXISTS (SELECT 1 FROM raw_snapshots WHERE vehicle_id = managed_vehicles.provider_vehicle_id) OR
    EXISTS (SELECT 1 FROM signal_projections WHERE vehicle_id = managed_vehicles.provider_vehicle_id)
);

PRAGMA user_version = 2;
