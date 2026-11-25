# Feature Specification: Smartcar Broker

**Feature Branch**: `master`

**Created**: 2026-11-25

**Status**: Draft

**Input**: User description: “Create a Broker between smartcars (https://webflow.smartcar.com/de) API using webhooks and local tools, that reside in a private network and are not accessible from outside. Features: webhook endpoint for Smartcar; cache received data locally so client reads need not poll Smartcar; optional configurable active polling; configurable rate limit based on Smartcar license level, default derived from Smartcar Free plan; provide a simple polling API with a raw endpoint preserving received structure/format and an endpoint for everything derivable from Smartcar data useful to evcc; authenticate API using app tokens; simple web UI for app-token setup, Smartcar connection initiation, and registering/unregistering cars.”

## Clarifications

### Session 2026-11-25

- Q: How should Smartcar webhook callbacks reach the broker while local client access remains private? → A: Expose the broker's webhook ingress publicly for Smartcar callbacks; keep the client API and UI private for local-client polling, with no intermediary or polling-only substitute.
- Q: Which evcc-oriented telemetry belongs in the first release? → A: Core telemetry: charge level, range, charging state, and charge limit when available.
- Q: What should authorize operator actions in the web UI and CLI, separately from client API app tokens? → A: The CLI is available only on the local console, with OS user management providing authorization; the web UI requires operator authorization.
- Q: Where can an operator initiate Smartcar authorization? → A: Only from the web UI; the CLI does not initiate Smartcar authorization.
- Q: Should changes to active polling, its schedule, and Smartcar request limits persist across broker restarts? → A: Yes; polling configuration changes persist across restarts until changed.
- Q: After an app token is created, how should its secret value be shown to the operator? → A: Show the full secret once at creation and never reveal it again.
- Q: Should the Smartcar connection, vehicle registrations, app tokens, and cached vehicle data also survive a broker restart? → A: Yes; preserve the Smartcar connection, registrations, app tokens, and cached vehicle data across restarts.
- Q: How should the web UI authorize operators without introducing user management? → A: Use a simple operator authorization mechanism with its initial credentials set up through the CLI; do not add user accounts, roles, password recovery, or make client API app tokens valid for operator authorization.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Read cached vehicle data (Priority: P1)

An evcc client reads vehicle data from the broker without making a Smartcar request for every read. It can choose a raw representation that preserves the received Smartcar payload or an evcc-oriented representation of the available vehicle data.

**Why this priority**: Avoiding unnecessary provider requests while making vehicle data available to local clients is the central value of the broker.

**Independent Test**: Deliver a representative Smartcar notification, then read the cached data from each API representation and verify the returned data and timestamps.

**Acceptance Scenarios**:

1. **Given** a vehicle has a cached Smartcar notification, **When** an authorized client reads its raw data, **Then** the response preserves the received payload's structure, field names, types, and values.
2. **Given** a vehicle has a cached Smartcar notification, **When** an authorized client reads its evcc-oriented data, **Then** the response contains available core telemetry (charge level, range, charging state, and charge limit) derivable from the Smartcar data.
3. **Given** a vehicle has no cached data, **When** an authorized client requests its data, **Then** the client receives an explicit no-data result rather than fabricated values.
4. **Given** cached data is older than the configured or default freshness interval, **When** an authorized client reads it, **Then** the response still identifies its age so the client can distinguish stale data from current data.

### User Story 2 - Connect Smartcar and manage vehicles (Priority: P1)

An operator uses the web UI to start a Smartcar connection, complete the provider's authorization flow, and register or unregister vehicles for broker service.

**Why this priority**: The broker cannot receive or associate vehicle data until an operator establishes a provider connection and chooses the vehicles to manage.

**Independent Test**: Complete a provider connection flow in a test account, register a vehicle, verify it is listed as managed, then unregister it and verify it is no longer served as a managed vehicle.

**Acceptance Scenarios**:

1. **Given** no active Smartcar connection exists, **When** the operator starts connection from the UI and completes provider authorization, **Then** the UI reports the resulting connection state.
2. **Given** an active connection has available vehicles, **When** the operator registers a vehicle, **Then** that vehicle appears in the managed-vehicle list and can receive cached data.
3. **Given** a vehicle is registered, **When** the operator unregisters it, **Then** it is no longer presented as a managed vehicle or served as an active vehicle by the API.
4. **Given** provider authorization or vehicle management fails, **When** the operator views the UI, **Then** the failure is reported without falsely showing the requested connection or registration as successful.
5. **Given** initial web UI operator credentials have been set up through the CLI, **When** an operator presents valid authorization to use an administrative action, **Then** the action is available; requests without valid operator authorization are denied.
6. **Given** a client has a valid API app token but no web UI operator authorization, **When** it attempts an administrative action, **Then** the UI denies the action.

### User Story 3 - Control provider polling and API access (Priority: P2)

An operator configures whether the broker actively polls Smartcar and the applicable request limit. Local clients use app tokens to read the broker API.

**Why this priority**: Active polling is optional because notifications are the primary update path; limits and client authentication protect provider quota and local data.

**Independent Test**: With polling disabled, verify that a client read does not trigger a provider read. Enable polling and configure a low request ceiling, then verify scheduled reads respect it; verify API requests without a valid app token are rejected.

**Acceptance Scenarios**:

1. **Given** active polling is disabled, **When** a client repeatedly reads cached data, **Then** those reads do not cause Smartcar polling.
2. **Given** active polling is enabled, **When** the configured polling schedule runs, **Then** provider requests remain within the configured rate limit.
3. **Given** the applicable provider request ceiling has been reached, **When** another poll would exceed it, **Then** the broker defers or skips that poll and makes the limit state visible to the operator.
4. **Given** an operator creates an app token, **When** the token is created, **Then** the UI or CLI displays its full secret once and never reveals it again; **when** an API client presents that valid token, **Then** the API permits the requested read; **when** a request has a missing, invalid, or revoked token, **Then** the API rejects it.
5. **Given** an operator no longer needs an app token, **When** they revoke it in the UI, **Then** subsequent API requests using that token are rejected.
6. **Given** the broker has an active Smartcar connection, registered vehicles, app tokens, and cached vehicle data, **When** the broker restarts, **Then** it restores that connection and state.

### User Story 4 - Manage the broker from the CLI (Priority: P1)

An operator uses the CLI as an alternative to the web UI for every operator-facing capability except initiating Smartcar authorization: managing vehicles and app tokens, configuring polling and request limits, and inspecting broker state. The CLI also sets up the initial credentials for simple web UI operator authorization; it does not manage user accounts.

**Why this priority**: Operators need to manage the broker in environments where a browser-based interface is inconvenient or unavailable, while Smartcar authorization remains a web UI workflow.

**Independent Test**: Using the CLI, complete every operator workflow except initiating Smartcar authorization and verify that the resulting connection, vehicle, token, and polling state matches the outcome of the equivalent web UI workflow.

**Acceptance Scenarios**:

1. **Given** Smartcar authorization has been initiated from the web UI, **When** the operator inspects connection state from the CLI, **Then** the CLI reports the resulting connection state.
2. **Given** no active Smartcar connection exists, **When** the operator attempts to initiate authorization from the CLI, **Then** the CLI does not initiate authorization and identifies the web UI as the place to start it.
3. **Given** a Smartcar connection exists, **When** the operator uses the CLI to list, register, or unregister vehicles, **Then** the CLI reports the resulting managed-vehicle state.
4. **Given** polling or request limits need to change, **When** the operator configures them from the CLI, **Then** the broker applies the configuration and the CLI reports the active settings and any deferred or skipped polling state.
5. **Given** an app token needs to be managed, **When** the operator creates or revokes it from the CLI, **Then** the API accepts the created token and rejects the revoked token.
6. **Given** a CLI operation fails, **When** the operator views its result, **Then** the failure is reported without falsely indicating that the requested change succeeded.
7. **Given** an operator can manage the broker through the web UI, **When** the operator performs any supported operation other than initiating Smartcar authorization through the CLI, **Then** both interfaces expose equivalent capabilities and produce the same broker state.
8. **Given** web UI operator authorization has not been initialized, **When** an operator sets up its initial credentials through the CLI, **Then** those credentials can authorize operator use of the UI without creating user accounts or roles, and they remain distinct from client API app tokens.

### Edge Cases

- A webhook is duplicated, delayed, delivered out of order, malformed, or cannot be associated with a registered vehicle.
- Smartcar temporarily cannot be reached, provider authorization expires, or a provider request is denied by its rate limit.
- A vehicle is unregistered while a notification or active poll for it is in flight.
- A registered vehicle has never produced data, has partial data, or has data that is stale.
- An app token is revoked while a client request is in progress.
- A user attempts an administrative web UI action without valid operator authorization or presents a client API app token instead of operator authorization.
- Initial web UI operator authorization has not yet been set up through the CLI.
- A local client or operator attempts to use the client API or UI from outside the configured private-network boundary; the public Smartcar webhook ingress remains separately reachable for callbacks.
- An operator invokes the CLI without permission to manage the broker or attempts to use it to bypass the private-network boundary.
- Provider data contains an unfamiliar field, an unsupported value, or a value that cannot be represented in the evcc-oriented response.
- Local storage is unavailable or full when new notification data arrives.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: The broker MUST provide a public Smartcar notification endpoint reachable for Smartcar webhook callbacks and accept notifications for vehicles managed by the broker.
- **FR-002**: The broker MUST validate incoming notifications before consuming them and MUST safely reject malformed or invalid notifications.
- **FR-003**: The broker MUST cache accepted notification data locally and associate it with the relevant vehicle and receipt time.
- **FR-004**: The broker MUST make the latest cached notification data available to clients without requiring each client read to request data from Smartcar.
- **FR-005**: The raw API representation MUST preserve the received payload's structure, field names, data types, and values; it MUST NOT silently omit or normalize received fields.
- **FR-006**: The evcc-oriented API representation MUST expose core telemetry, including charge level, range, charging state, and charge limit when available, using values derivable from available Smartcar data. It MUST identify unavailable values rather than inventing them.
- **FR-007**: API responses MUST identify the vehicle and the time associated with the returned data, and MUST make stale or unavailable data distinguishable from current data.
- **FR-008**: The broker MUST allow an operator to initiate Smartcar authorization only from the web UI and view whether the connection is active, incomplete, or in error through the web UI or CLI.
- **FR-009**: The broker MUST allow an operator to register and unregister vehicles through the web UI or CLI and show the current managed-vehicle list.
- **FR-010**: The broker MUST support optional active polling; it MUST be disabled by default, configurable by an operator through the web UI or CLI, and MUST NOT be triggered by an API read. Changes to polling enablement, schedule, and request limits MUST persist across broker restarts until changed by an operator.
- **FR-011**: The broker MUST allow an operator to configure applicable Smartcar request-rate limits through the web UI or CLI, with defaults derived from the Smartcar Free plan's published allowance. Polling MUST NOT exceed the active configured limit.
- **FR-012**: The broker MUST expose the configured limit and whether polling has been deferred or skipped because the limit was reached through the web UI and CLI.
- **FR-013**: The broker MUST allow an operator to create and revoke app tokens through the web UI or CLI. The full token secret MUST be displayed only at creation and MUST NOT be revealed again. The API MUST reject requests with missing, invalid, or revoked tokens.
- **FR-014**: The Smartcar webhook ingress MUST be publicly reachable for callbacks. The client API and operator UI MUST remain within the configured private-network boundary, with local clients polling the client API for cached data. Smartcar callbacks MUST target the public webhook ingress, not the private client API or UI; a polling-only substitute or intermediary MUST NOT be required in place of this public ingress.
- **FR-015**: The broker MUST document its API operations, request and response schemas, and relevant error responses in an OpenAPI description, consistent with the project constitution.
- **FR-016**: When notifications or provider polling fail, the broker MUST retain previously cached data and report its age and the latest failure state without presenting stale data as newly received.
- **FR-017**: The broker MUST associate accepted notification data only with registered vehicles and MUST not continue serving an unregistered vehicle as active.
- **FR-018**: The CLI MUST provide an operator-facing alternative to every operator capability available in the web UI except initiating Smartcar authorization, including viewing connection and managed-vehicle state, registering and unregistering vehicles, managing app tokens, configuring polling and request limits, and viewing polling-limit state. CLI operations MUST produce the same broker state and outcomes as their web UI equivalents.
- **FR-019**: The CLI MUST be available only from the local console. OS user management MUST be sufficient to authorize CLI operator actions. The CLI MUST NOT make the client API or operator capabilities publicly reachable.
- **FR-020**: The web UI MUST require a simple operator authorization mechanism for administrative actions. It MUST NOT provide user-account or role management. Client API app tokens MUST NOT authorize operator actions.
- **FR-021**: The broker MUST preserve its Smartcar connection, registered vehicles, app tokens, and cached vehicle data across restarts.
- **FR-022**: The CLI MUST allow an operator to set up the initial credentials used for web UI operator authorization. This setup MUST NOT create user accounts or roles, and the credentials MUST remain distinct from client API app tokens.

### Key Entities

- **Smartcar connection**: The provider authorization state used by the broker, including whether authorization is pending, active, or in error.
- **Managed vehicle**: A vehicle associated with a Smartcar connection and explicitly registered for broker service.
- **Notification record**: A Smartcar payload received for a vehicle, along with receipt time and processing state.
- **Cached vehicle data**: The latest accepted notification data available for a managed vehicle, including its age and any known freshness or error state.
- **App token**: A credential created by an operator to authorize a local client to read the broker API; it can be revoked.
- **Polling configuration**: The operator-selected polling state, schedule, and applicable provider request ceiling.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: For 95% of reads of existing cached data in the target local environment, the client receives a response within 1 second without a corresponding Smartcar read.
- **SC-002**: For 95% of valid notifications accepted by the broker, the resulting cached data is available through the API within 5 seconds of receipt.
- **SC-003**: Across a 24-hour test period, the broker makes zero active-polling requests beyond the configured Smartcar request limit.
- **SC-004**: 100% of unauthenticated, invalid-token, or revoked-token API read attempts are rejected.
- **SC-005**: In a representative operator usability test, an operator can connect a Smartcar account, register a vehicle, create an app token, and retrieve vehicle data without assistance in under 10 minutes.
- **SC-006**: For every test notification accepted by the broker, the raw API representation preserves all payload fields, types, and values, and the response exposes the notification's associated vehicle and receipt time.
- **SC-007**: Every operator capability available in the web UI except initiating Smartcar authorization can be completed through the CLI with equivalent broker state and outcome, as verified by a test of each capability.
- **SC-008**: 100% of administrative web UI attempts without valid operator authorization are denied, and a valid client API app token alone never grants operator access; initial operator credentials can be set up through the CLI without creating user accounts or roles.

## Assumptions

- The broker has one operator-managed Smartcar connection in the first release; the connection may contain multiple vehicles.
- Active polling is off by default. When enabled, its schedule and request ceiling are controlled by the operator, persist across broker restarts until changed, and must stay within the applicable provider plan allowance.
- The default rate-limit values will be verified against Smartcar's published Free-plan allowance before implementation; this specification intentionally does not invent a numeric quota.
- “Raw” means preserving the payload's data structure, field names, types, and values; insignificant JSON whitespace or byte-for-byte transport framing need not be preserved.
- An app token is a local client credential with read access to the broker API. The web UI and CLI are administrative surfaces for creating and revoking tokens.
- Web UI operator authorization is a simple mechanism separate from client API app-token authorization. Initial operator credentials are set up through the CLI; this specification intentionally does not choose their format or prescribe user accounts, roles, or password-recovery flows.
- The CLI is an additional operator interface with the same capabilities as the web UI except initiating Smartcar authorization, which is available only in the web UI. The CLI is available only from the local console; OS user management provides its authorization. The web UI requires operator authorization, separate from client API app tokens.
- The broker restores its Smartcar connection, registered vehicles, app tokens, cached vehicle data, and polling configuration after a restart.
- Data from a previously received notification remains readable during provider outages and is labeled with its age; no freshness interval is presumed until one is chosen during design.
- The provider's connection and notification behavior is subject to Smartcar's account permissions, plan, and service availability.
- No remote vehicle commands, data not derivable from Smartcar, or unrelated provider integrations are included.
- The operator UI and client API are intended for local tools on the private network and are separate from the public Smartcar webhook ingress.
