---
description: "Dependency-ordered implementation tasks for Smartcar Broker"
---

# Tasks: Smartcar Broker

**Input**: Design documents from `specs/001-smartcar-broker/`

**Prerequisites**: `plan.md`, `spec.md`, `research.md`, `data-model.md`, `contracts/`, `quickstart.md`

**Tests**: Tests are included because the plan and constitution require contract-first TDD, integration coverage, and verification of expected failure before implementation.

**Organization**: Tasks are grouped by user story and ordered by priority (P1 before P2). Shared storage, authentication, and local-console bootstrap prerequisites are in the Foundational phase.

**License constraint**: Preserve the project's `GPL-3.0-or-later` license in `LICENSE.md`. Do not add a dependency until the version-specific license, transitive licenses, distribution compatibility, maintenance, security, and standard-library alternatives have been reviewed and recorded as required by the constitution and plan.

## Phase 1: Setup

**Purpose**: Establish the Go application skeleton without adopting unreviewed dependencies.

- [X] T001 Initialize the Go module for Go 1.25+ and create the daemon/CLI entry point in `go.mod` and `cmd/smartcar-broker/main.go`; preserve the root `LICENSE.md` (`GPL-3.0-or-later`).
- [X] T002 Review each proposed third-party dependency and its exact version, transitive licenses, GPL-3.0-or-later compatibility, maintenance, security posture, and standard-library alternatives; record evidence and decisions in `specs/001-smartcar-broker/research.md`, and add only approved dependencies to `go.mod` and `go.sum`.

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: Build the shared durable store, domain services, and separate authentication foundations required by every story.

**⚠️ CRITICAL**: Complete this phase before user-story implementation.

- [X] T003 [P] Write storage contract tests for transactional migrations, restart persistence, foreign-key enforcement, and failure behavior in `tests/contract/storage_contract_test.go`; run them and confirm the missing storage behavior fails before implementation.
- [X] T004 Define SQLite tables, indexes, constraints, and transactional migration SQL in `internal/storage/migrations/001_initial.sql`, citing the canonical fields in `specs/001-smartcar-broker/data-model.md`: `Connection.id`, `Connection.state`, `Connection.providerUserID`, `Connection.lastError`, `Connection.lastErrorTime`, `Connection.applicationIDReference`, `Connection.clientSecretReference`, `Connection.managementTokenReference`, `Connection.redirectURI`; `ConnectAttempt.stateDigest`, `ConnectAttempt.initiatingSessionID`, `ConnectAttempt.expiresAt`, `ConnectAttempt.consumed`; `ManagedVehicle.providerVehicleID`, `ManagedVehicle.connectionID`, `ManagedVehicle.registered`, `ManagedVehicle.registrationGeneration`, `ManagedVehicle.latestCachedDataObservationTime`; `Notification.eventID`, `Notification.vehicleID`, `Notification.sequence`, `Notification.receivedAt`, `Notification.JSONBytes`, `Notification.processingState`; `RawSnapshot.vehicleID`, `RawSnapshot.eventID`, `RawSnapshot.receiptTime`, `RawSnapshot.sequence`, `RawSnapshot.rawJSON`; `SignalProjection.vehicleID`, `SignalProjection.signalCode`, `SignalProjection.validatedValue`, `SignalProjection.unit`, `SignalProjection.providerRetrievalTime`, `SignalProjection.brokerObservedTime`, `SignalProjection.source`, `SignalProjection.error`; `AppToken.id`, `AppToken.label`, `AppToken.createdAt`, `AppToken.revokedAt`, `AppToken.secretHash`; `OperatorCredentialSession.passwordHash`, `OperatorCredentialSession.passwordSalt`, `OperatorCredentialSession.sessionIDHash`, `OperatorCredentialSession.expiresAt`, `OperatorCredentialSession.CSRFSecret`; `StartupRefreshConfiguration.freshnessThresholdSeconds`; and `FailureState.scope`, `FailureState.sanitizedCategory`, `FailureState.occurredAt`, `FailureState.retryAt`.
- [X] T005 Implement SQLite opening, restrictive database/WAL permissions, foreign-key and busy handling, migration execution, and transactional repository primitives in `internal/storage/sqlite.go` and `internal/storage/migrate.go`; verify against `tests/contract/storage_contract_test.go`.
- [X] T006 Define typed reusable domain records and boundary-safe value types for connections, connect attempts, managed vehicles, notifications, snapshots, signal projections, app tokens, operator credentials/sessions, startup settings, and failures in `internal/broker/model.go`, following `specs/001-smartcar-broker/data-model.md`.
- [X] T007 [P] Write failing contract tests for shared broker operations (connection state, vehicle registration generation, token lifecycle, persisted threshold, and sanitized failures) in `tests/contract/broker_services_contract_test.go`.
- [X] T008 [P] Write failing contract tests for operator password initialization, login/session lifecycle, CSRF validation, and bootstrap-only local-console access in `tests/contract/operator_auth_contract_test.go`.
- [X] T009 Implement reusable transactional connection and vehicle-management operations, including registered-vehicle filtering and generation changes, in `internal/broker/management.go`; cite `ManagedVehicle.providerVehicleID`, `ManagedVehicle.connectionID`, `ManagedVehicle.registered`, and `ManagedVehicle.registrationGeneration` from `specs/001-smartcar-broker/data-model.md`.
- [X] T010 Implement random app-token creation, one-way secret hashing, one-time secret return, listing without secrets, and revocation in `internal/broker/tokens.go`; cite `AppToken.id`, `AppToken.label`, `AppToken.createdAt`, `AppToken.revokedAt`, and `AppToken.secretHash` from `specs/001-smartcar-broker/data-model.md`.
- [X] T011 Implement persisted startup-threshold validation/defaulting and sanitized failure-state operations in `internal/broker/settings.go`; cite `StartupRefreshConfiguration.freshnessThresholdSeconds` and `FailureState.scope`, `FailureState.sanitizedCategory`, `FailureState.occurredAt`, and `FailureState.retryAt` from `specs/001-smartcar-broker/data-model.md`.
- [X] T012 Implement shared operator password/session services with Argon2id, expiring hashed sessions, CSRF secrets, and no user/role model in `internal/operator/auth.go`; use `golang.org/x/crypto` only if T002 approves it, otherwise stop and resolve an approved compatible Argon2id implementation before adding a dependency. Cite `OperatorCredentialSession.passwordHash`, `OperatorCredentialSession.passwordSalt`, `OperatorCredentialSession.sessionIDHash`, `OperatorCredentialSession.expiresAt`, and `OperatorCredentialSession.CSRFSecret` from `specs/001-smartcar-broker/data-model.md`.
- [X] T013 Implement the protected Unix-domain-socket bootstrap operation and physical-local-console-only `operator init` flow in `internal/operator/socket.go`, `internal/operator/console_linux.go`, and `cmd/smartcar-broker/operator_init.go`; read the password twice without echo or CLI arguments, fail if already initialized, and reject SSH, remote, noninteractive, or unverifiable sessions.
- [X] T014 Implement bearer-token verification middleware for private client API handlers in `internal/clientapi/auth.go`; reject missing, invalid, and revoked tokens without accepting app tokens as operator credentials.

**Checkpoint**: Durable storage, shared broker operations, API-token verification, operator authorization, and secure local bootstrap are ready for independent story work.

---

## Phase 3: User Story 1 - Read cached vehicle data (Priority: P1) 🎯 MVP

**Goal**: Accept verified Smartcar notifications and serve authenticated raw and evcc-oriented cached data without provider requests on reads.

**Independent Test**: Using a registered fixture vehicle and valid test app token, submit a signed notification and read both API representations. Verify payload fields/types/values and timestamps, expected telemetry and no-data/stale states, and that API reads make no Smartcar requests.

### Tests for User Story 1

- [X] T015 [P] [US1] Write webhook contract tests for valid signatures, invalid signatures, malformed envelopes, oversized bodies, VERIFY, duplicates, unknown fields, and storage failure in `tests/contract/webhook_contract_test.go`; confirm the missing handler behavior fails before implementation.
- [X] T016 [P] [US1] Write client API/OpenAPI contract tests for list, raw, evcc, authentication, no-data, stale, and unregistered-vehicle responses in `tests/contract/clientapi_contract_test.go` and `tests/contract/openapi_contract_test.go`; confirm expected failures before implementation.
- [X] T017 [P] [US1] Write webhook-to-cache integration tests for duplicate event IDs, sequence ordering, restart persistence, exact semantic raw-payload preservation, and failure retention in `tests/integration/webhook_cache_test.go`.

### Implementation for User Story 1

- [X] T018 [US1] Implement exact-raw-body HMAC-SHA256 verification, request-size limits, event-envelope validation, and safe VERIFY challenge responses in `internal/ingress/verify.go` and `internal/ingress/handler.go`; cite `Notification.eventID`, `Notification.vehicleID`, `Notification.sequence`, `Notification.receivedAt`, `Notification.JSONBytes`, and `Notification.processingState` from `specs/001-smartcar-broker/data-model.md`.
- [X] T019 [US1] Implement transactional notification persistence, event-ID idempotency, sequence ordering, registered-vehicle checks, raw snapshot updates, and failure retention in `internal/storage/notifications.go`; cite `Notification.eventID`, `Notification.vehicleID`, `Notification.sequence`, `Notification.receivedAt`, `Notification.JSONBytes`, `Notification.processingState`, and `RawSnapshot.vehicleID`, `RawSnapshot.eventID`, `RawSnapshot.receiptTime`, `RawSnapshot.sequence`, `RawSnapshot.rawJSON` from `specs/001-smartcar-broker/data-model.md`.
- [X] T020 [P] [US1] Implement per-signal validation and evcc projection for charge level, range, charging state, and charge limit in `internal/broker/projection.go`; keep unknown/invalid raw data intact and cite `SignalProjection.vehicleID`, `SignalProjection.signalCode`, `SignalProjection.validatedValue`, `SignalProjection.unit`, `SignalProjection.providerRetrievalTime`, `SignalProjection.brokerObservedTime`, `SignalProjection.source`, and `SignalProjection.error` from `specs/001-smartcar-broker/data-model.md`.
- [X] T021 [US1] Implement private API vehicle-list, raw-snapshot, and evcc-projection handlers in `internal/clientapi/routes.go`, wire them in `cmd/smartcar-broker/main.go`, and synchronize response/error schemas with `specs/001-smartcar-broker/contracts/openapi.yaml`; reads must only return cached state.

**Checkpoint**: The MVP can accept verified notifications and independently serve authenticated raw and evcc cached reads.

---

## Phase 4: User Story 2 - Connect Smartcar and manage vehicles (Priority: P1)

**Goal**: Let an operator authorize Smartcar from the UI, inspect connection state, discover vehicles, and register or unregister them.

**Independent Test**: With operator credentials initialized and a fake Smartcar provider, complete the UI Connect callback, list available vehicles, register one, verify it is managed, then unregister it and verify client reads no longer serve it.

### Tests for User Story 2

- [X] T022 [P] [US2] Write contract tests for authenticated Connect start/callback, one-time session-bound state, provider confirmation, vehicle discovery, and register/unregister UI forms in `tests/contract/operator_connection_contract_test.go`; confirm expected failures before implementation.
- [X] T023 [P] [US2] Write provider/UI integration tests for authorization failure, invalid/expired/replayed state, registration failure, and unregister-versus-in-flight notification behavior in `tests/integration/operator_connection_test.go`.

### Implementation for User Story 2

- [X] T024 [US2] Implement the Smartcar REST client for connection verification and vehicle metadata discovery with typed request/response validation in `internal/smartcar/client.go`; use protected credential references and never log secrets.
- [X] T025 [US2] Implement Connect attempt creation and callback processing, binding one-time state to the initiating operator session, checking provider connection status, and persisting incomplete/active/error outcomes in `internal/broker/connect.go`; cite `Connection.id`, `Connection.state`, `Connection.providerUserID`, `Connection.lastError`, `Connection.lastErrorTime`, `Connection.applicationIDReference`, `Connection.clientSecretReference`, `Connection.managementTokenReference`, `Connection.redirectURI`, and `ConnectAttempt.stateDigest`, `ConnectAttempt.initiatingSessionID`, `ConnectAttempt.expiresAt`, `ConnectAttempt.consumed` from `specs/001-smartcar-broker/data-model.md`.
- [X] T026 [US2] Implement authenticated Connect start/callback handlers and server-rendered status/forms in `internal/operator/connect.go` and `internal/web/templates/connect.html`; only the UI may initiate Smartcar authorization.
- [X] T027 [US2] Implement authenticated provider-vehicle discovery and register/unregister handlers with sanitized failure reporting in `internal/operator/vehicles.go` and `internal/web/templates/vehicles.html`; only provider-connected vehicles may be registered.

**Checkpoint**: Operators can establish a provider connection and control which vehicles are managed through the authenticated UI.

---

## Phase 5: User Story 4 - Manage the broker from the CLI (Priority: P1)

**Goal**: Provide a local-console-only CLI for the operator capabilities shared with the UI, except initiating Smartcar authorization.

**Independent Test**: Run every supported CLI operation through the protected local socket and verify the resulting broker state; confirm an attempted CLI Connect directs the operator to the UI and non-console/unauthorized peers are denied.

### Tests for User Story 4

- [X] T028 [P] [US4] Write CLI contract tests for status, vehicle list/register/unregister, token list/create/revoke, freshness settings, readable failures, one-time token display, and the unsupported Connect command in `tests/contract/cli_contract_test.go`; confirm expected failures before implementation.
- [X] T029 [P] [US4] Write CLI/socket integration tests for direct socket access, peer credentials, physical-console validation, noninteractive/SSH denial, and UI/CLI state parity in `tests/integration/cli_operator_test.go`.

### Implementation for User Story 4

- [X] T030 [US4] Implement authenticated local-socket dispatch for all shared operator operations in `internal/operator/socket.go`; apply OS ownership/mode, peer-credential checks, physical-console verification on every call, and nonzero errors without exposing secrets in logs.
- [X] T031 [US4] Implement CLI command parsing and handlers for status, vehicle discovery/management, token management, and persisted freshness settings in `cmd/smartcar-broker/cli.go`; call the same broker services as the UI and direct unsupported Connect requests to the UI.
- [X] T032 [US4] Wire `serve` and all operator subcommands into the executable in `cmd/smartcar-broker/main.go`; ensure token secrets are printed only on creation and credentials are never accepted as command-line arguments.

**Checkpoint**: All supported operator operations have an equivalent console CLI result, except Smartcar authorization initiation.

---

## Phase 6: User Story 5 - Configure network interfaces (Priority: P1)

**Goal**: Independently configure public webhook and private API/UI listeners, addresses, ports, and TLS while failing closed on bind errors.

**Independent Test**: Start with distinct webhook and private listener configurations and certificates; verify all configured IPv4/IPv6 addresses, ports, and certificates, HTTPS client-facing paths, public/private separation, and startup failure when any configured address cannot bind.

### Tests for User Story 5

- [X] T033 [P] [US5] Write listener contract tests for independent defaults/configuration, required private API addresses, all-family webhook defaults, multiple IPv4/IPv6 binds, TLS certificate isolation, and all-or-fail startup in `tests/contract/listener_contract_test.go`; confirm expected failures before implementation.
- [X] T034 [P] [US5] Write listener integration tests for public webhook versus private API/UI reachability, trusted TLS termination, and startup failure on a single failed bind in `tests/integration/listener_boundary_test.go`.

### Implementation for User Story 5

- [X] T035 [US5] Implement independent webhook/API listener configuration parsing and validation in `internal/config/listeners.go`; default an omitted webhook address to IPv4/IPv6 all-interface binding where available and reject startup configuration without an explicit API address.
- [X] T036 [US5] Implement independent multi-address listener creation, per-interface ports and TLS certificates, HTTPS client-facing enforcement, and all-or-fail cleanup in `internal/server/listeners.go`; support plaintext broker-to-operator-configured trusted terminators only.
- [X] T037 [US5] Wire separate public webhook and private API/UI listener groups into `cmd/smartcar-broker/main.go` and document address, firewall, TLS-termination, and private-boundary requirements in `specs/001-smartcar-broker/quickstart.md`.

**Checkpoint**: Public callbacks and private clients use independently configured, verifiable network boundaries.

---

## Phase 7: User Story 3 - Refresh stale data at startup and control API access (Priority: P2)

**Goal**: Run exactly one eligible data initialization per restart, expose token/settings management in the UI, and retain freshness/failure state without polling at runtime.

**Independent Test**: Restart against persisted fixtures with no-cache, older-than, equal-to, newer-than-threshold, and unregistered vehicles. Confirm only registered no-cache/strictly-stale vehicles are requested once during initialization, no later reads or elapsed time trigger requests, settings persist, and missing/invalid/revoked API tokens are rejected.

### Tests for User Story 3

- [X] T038 [P] [US3] Write startup contract tests for no-cache initial fetches, strict freshness comparison, registration-generation rechecks, exactly-once-per-start behavior, failure retention, and no post-initialization/read-triggered polling in `tests/contract/startup_contract_test.go`; confirm expected failures before implementation.
- [X] T039 [P] [US3] Write token/settings UI contract tests for token secret display exactly once, revoke behavior, CSRF/operator authorization, positive persisted freshness values, default 300 seconds, and sanitized failures in `tests/contract/operator_tokens_settings_contract_test.go`.
- [X] T040 [P] [US3] Write startup restart integration tests for threshold persistence, startup-only provider calls, mixed webhook/refresh observations, unregistered in-flight work, and startup-only evcc data in `tests/integration/startup_refresh_test.go`.

### Implementation for User Story 3

- [X] T041 [US3] Implement the one-time startup selector and runner: fetch initial data for registered vehicles without observations, refresh only observations strictly older than the persisted threshold, never schedule retries/polling, and recheck registration generation before commit in `internal/startup/runner.go`; cite `ManagedVehicle.registered`, `ManagedVehicle.registrationGeneration`, `ManagedVehicle.latestCachedDataObservationTime`, and `StartupRefreshConfiguration.freshnessThresholdSeconds` from `specs/001-smartcar-broker/data-model.md`.
- [X] T042 [US3] Implement paginated Smartcar signal retrieval and boundary validation for supported charge-level, range, charging, and charge-limit signals in `internal/smartcar/signals.go`; preserve prior valid projections on failures and never fetch vehicle telemetry outside startup initialization.
- [X] T043 [US3] Implement authenticated token create/list/revoke and persisted freshness settings forms in `internal/operator/tokens_settings.go` and `internal/web/templates/tokens.html` and `internal/web/templates/settings.html`; use the shared broker services and show each secret only once.
- [X] T044 [US3] Wire the startup runner after durable state restoration and before normal service operation in `cmd/smartcar-broker/main.go`; report sanitized startup outcome without changing successful observation times on failure.

**Checkpoint**: Startup initialization, token administration, and freshness configuration work without periodic or read-triggered polling.

---

## Phase 8: Polish & Cross-Cutting Concerns

**Purpose**: Validate the complete implementation, design contracts, license gate, and operator acceptance guide.

- [X] T045 [P] Validate every HTTP operation and response/error schema against `specs/001-smartcar-broker/contracts/openapi.yaml` and the contract tests in `tests/contract/openapi_contract_test.go`; update the OpenAPI document if implementation details require a contract change.
- [X] T046 [P] Complete an implementation-time dependency and distribution review for all entries in `go.mod`, record exact versions, transitive licenses, compatibility with `GPL-3.0-or-later`, maintenance/security evidence, and alternatives in `specs/001-smartcar-broker/research.md`, and remove any dependency that fails the constitution's gate.
- [X] T047 Run `go test ./...`, `go test -race ./...`, contract/integration suites, and the OpenAPI validator; record results and any environment limitations in `specs/001-smartcar-broker/quickstart.md`.
- [ ] T048 Execute the end-to-end onboarding, restart, polling-isolation, authentication, listener-boundary, and performance scenarios in `specs/001-smartcar-broker/quickstart.md`; record measured outcomes without logging credentials or raw vehicle payloads.

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (Phase 1)**: T001 establishes the module skeleton; T002 must pass before any third-party dependency is added.
- **Foundational (Phase 2)**: Depends on Setup. Storage contract tests precede migration/storage implementation; shared broker and operator contract tests precede their implementations. This phase blocks every user story.
- **User Stories (Phase 3+)**: All require the Foundation. P1 stories are listed before P2 as specified.
- **Polish (Phase 8)**: Depends on the stories selected for delivery; full acceptance requires all stories.

### User Story Dependencies

- **User Story 1 (P1)**: Starts after Foundation; its tests precede webhook/cache/API implementation. It can be independently demonstrated with seeded connection/vehicle/token fixtures.
- **User Story 2 (P1)**: Starts after Foundation; uses shared operator authorization and vehicle services. It can be tested with a fake provider and pre-initialized operator credentials.
- **User Story 4 (P1)**: Starts after Foundation; uses shared broker operations and the foundational `operator init` bootstrap. The CLI must not initiate Connect.
- **User Story 5 (P1)**: Starts after Foundation; listener implementation is independently testable with local addresses/certificates and does not require provider credentials.
- **User Story 3 (P2)**: Depends on Foundation and the Smartcar/vehicle abstractions from US2; its startup fetches also exercise the projections and persistence built for US1.

### Within Each User Story

- Contract tests are written and run to demonstrate expected failures before implementing their interfaces.
- In US1, validate and persist verified notification data before exposing snapshots/projections through API routes.
- In US2, provider protocol validation and connection lifecycle precede the UI callback and vehicle-management forms.
- In US4, test the protected transport and shared-service parity; keep Connect initiation unavailable in the CLI.
- In US5, validate configuration before binding, and only start serving after every configured address binds successfully.
- In US3, select eligible startup vehicles from persisted state, then fetch/validate/commit only while registration generation is still current.

### Parallel Opportunities

- T003 and T004 can proceed in parallel; T006 can proceed alongside migration SQL after the storage contract is defined.
- T007 and T008 are independent contract suites; once those fail as expected, the storage-backed domain service and authentication implementations can be split by file.
- US1 webhook, API, and integration contract tests (T015–T017) are independent; projection work (T020) can proceed separately from ingress persistence.
- US2 contract and integration tests (T022–T023) are independent before provider/UI implementation.
- US4 contract and socket integration tests (T028–T029) are independent; US5 contract and listener integration tests (T033–T034) are independent.
- US3 startup, UI settings, and restart integration tests (T038–T040) are independent; no implementation task should begin until its relevant contract test has demonstrated the expected failure.
- After Foundation, US1, US2, US4, and US5 can be assigned to separate contributors where shared files are not concurrently edited; US3 follows its provider and cache prerequisites.

## Parallel Example: User Story 1

```text
Run the independent contract suites first:
T015 tests/contract/webhook_contract_test.go
T016 tests/contract/clientapi_contract_test.go and tests/contract/openapi_contract_test.go
T017 tests/integration/webhook_cache_test.go

After confirming expected contract failures, separate implementation by boundary:
T018–T019 webhook verification and durable cache
T020 signal projection
T021 client API and OpenAPI synchronization
```

## Parallel Examples: Remaining User Stories

```text
User Story 2 — run the independent tests before provider/UI implementation:
T022 tests/contract/operator_connection_contract_test.go
T023 tests/integration/operator_connection_test.go

User Story 3 — run the independent contract suites and restart scenario together:
T038 tests/contract/startup_contract_test.go
T039 tests/contract/operator_tokens_settings_contract_test.go
T040 tests/integration/startup_refresh_test.go

User Story 4 — test CLI behavior separately from direct socket boundaries:
T028 tests/contract/cli_contract_test.go
T029 tests/integration/cli_operator_test.go

User Story 5 — exercise configuration contracts and listener isolation independently:
T033 tests/contract/listener_contract_test.go
T034 tests/integration/listener_boundary_test.go
```

## Implementation Strategy

### MVP First (User Story 1)

1. Complete Setup and Foundational phases, including dependency/license review and persistent storage.
2. Complete US1 to accept verified events and serve authenticated raw/evcc cached reads.
3. Validate US1 with a fake Smartcar sender, seeded registered vehicle/app token, restart check, and proof that reads issue no provider requests.
4. Deliver US2, US4, and US5 to make the MVP operable and correctly network-separated.
5. Add US3 for startup initialization, persisted freshness settings, and operator-facing token/settings management.

### Incremental Delivery

1. Setup + Foundation → reusable durable broker and authentication primitives.
2. US1 → independently verifiable notification-to-cache-to-client path (MVP).
3. US2 → provider connection and managed-vehicle administration.
4. US4 + US5 → equivalent local-console management and independently configured network boundaries.
5. US3 → one-time startup refresh and complete token/settings UI; validate restart and zero runtime polling.
6. Polish → run all automated, contract, boundary, licensing, and quickstart acceptance checks.

## Notes

- Every executable task uses `- [ ] T###`, includes a repository path, and carries `[US#]` in user-story phases.
- `[P]` marks only work on separate files that can proceed without an incomplete prerequisite.
- Data-model field constraints are referenced at their implementing schema/service tasks; `data-model.md` remains canonical.
- Preserve existing user changes, including the root license and any modified specification artifacts; do not make unrelated edits.

## Phase 9: Convergence

- [ ] T049 [P] [US4] Add contract and integration tests in `tests/contract/cli_contract_test.go`, `tests/integration/cli_operator_test.go`, and `tests/contract/operator_bootstrap_contract_test.go` proving that designated OS users/groups can use CLI and direct-socket operations from local TTY, graphical terminal, and SSH sessions, including `operator init`, while unauthorized peers are denied; demonstrate the revised expectations fail before implementation per FR-019 and US4/AC9–12 (missing).
- [ ] T050 [US4] Replace physical-console checks in `internal/operator/socket.go`, `internal/operator/console_linux.go`, and `cmd/smartcar-broker/operator_init.go` with administrator-designated OS user/group authorization based on socket permissions and peer credentials, applied equally to CLI, direct local socket clients, and bootstrap; permit graphical and SSH terminals without claiming remote-origin detection per FR-019 and plan: OS authorization (contradicts).
- [ ] T051 [P] [US2] Add storage contract and integration tests in `tests/contract/broker_services_contract_test.go`, `tests/contract/storage_contract_test.go`, and `tests/integration/operator_connection_test.go` for durable unregistration, cache/payload deletion, retained deduplication IDs, cleanup failure, re-registration blocking, and notification/startup work racing with unregister; demonstrate expected failures before implementation per FR-017 and US2/AC3, 7–9 (missing).
- [ ] T052 [US2] Add a migration and implement durable cleanup state and services in `internal/storage/migrations/`, `internal/storage/notifications.go`, and `internal/broker/management.go`: first persist unregistered/pending state, then delete snapshots, projections, and stored webhook payloads while retaining independently stored event-ID markers for the defined retention period; preserve pending/failed state on deletion failure, block re-registration until successful cleanup, and ensure cleanup never exposes old cache data per FR-017 and data-model: Managed vehicle / Event deduplication marker (missing).
- [ ] T053 [P] [US2] Add contract and integration tests in `tests/contract/operator_connection_contract_test.go`, `tests/contract/cli_contract_test.go`, `tests/integration/operator_connection_test.go`, and `tests/integration/cli_operator_test.go` for cleanup retry at startup and by UI/CLI, pending/failed outcome reporting, successful retry clearing pending state without re-registering, and zero Smartcar polling during cleanup; demonstrate expected failures before implementation per FR-017a and US2/AC10 (missing).
- [ ] T054 [US2] Implement pending-cleanup status and retry outcomes in `internal/operator/vehicles.go`, `internal/operator/socket.go`, `cmd/smartcar-broker/cli.go`, `internal/web/templates/vehicles.html`, and the startup wiring; add `POST /ui/vehicles/cleanup` and `vehicles cleanup VEHICLE_ID`, retry pending cleanup after durable state restoration, report sanitized outcomes, and never fetch Smartcar data or re-register during cleanup per FR-017a and contracts/operator.md (missing).
- [ ] T055 Execute and record the revised end-to-end OS-authorized CLI, vehicle deletion/re-registration, failed-cleanup retry, restart, and no-polling scenarios in `specs/001-smartcar-broker/quickstart.md`, including the remaining T048 acceptance evidence per T048, SC-007, SC-008, and FR-017a (partial).
