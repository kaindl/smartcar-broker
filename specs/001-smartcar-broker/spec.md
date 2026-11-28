# Feature Specification: Smartcar Broker

**Feature Branch**: `001-smartcar-broker`

**Created**: 2026-11-25

**Status**: Draft

**Input**: User description: “Create a Broker between smartcars (https://webflow.smartcar.com/de) API using webhooks and local tools, that reside in a private network and are not accessible from outside. Features: webhook endpoint for Smartcar; cache received data locally so client reads need not poll Smartcar; allow a one-time startup initialization after a broker restart to fetch initial values for registered vehicles with no cached data and refresh registered vehicles whose cached data is older than a configurable freshness threshold (default 5 minutes), with no polling while the broker remains running; provide a simple polling API with a raw endpoint preserving received structure/format and an endpoint for everything derivable from Smartcar data useful to evcc; authenticate API using app tokens; simple web UI for app-token setup, Smartcar connection initiation, and registering/unregistering cars.”

## Clarifications

### Session 2026-11-25

- Q: How should Smartcar webhook callbacks reach the broker while local client access remains private? → A: Expose the broker's webhook ingress publicly for Smartcar callbacks; keep the client API and UI private for local-client polling, with no intermediary or polling-only substitute.
- Q: Which evcc-oriented telemetry belongs in the first release? → A: Core telemetry: charge level, range, charging state, and charge limit when available.
- Q: What should authorize operator actions in the web UI and CLI, separately from client API app tokens? → A: OS user management provides CLI authorization; the web UI requires operator authorization. See the 2026-11-28 clarification for supported console sessions.
- Q: Where can an operator initiate Smartcar authorization? → A: Only from the web UI; the CLI does not initiate Smartcar authorization.
- Q: Should the configured startup freshness threshold persist across broker restarts? → A: Yes; configuration changes persist across restarts until changed.
- Q: When may the broker poll Smartcar? → A: Only as a one-time startup initialization after a broker restart. Poll registered vehicles with no cached data to fetch initial values, and poll registered vehicles with cached data only when the latest cached data is older than the configurable freshness threshold (default 5 minutes); there is no periodic polling while the broker remains running.
- Q: After an app token is created, how should its secret value be shown to the operator? → A: Show the full secret once at creation and never reveal it again.
- Q: Should the Smartcar connection, vehicle registrations, app tokens, and cached vehicle data also survive a broker restart? → A: Yes; preserve the Smartcar connection, registrations, app tokens, and cached vehicle data across restarts.
- Q: How should the web UI authorize operators without introducing user management? → A: Use a simple operator authorization mechanism with its initial credentials set up through the CLI; do not add user accounts, roles, password recovery, or make client API app tokens valid for operator authorization.
- Q: What should the broker do when a listen address is not configured? → A: Default the webhook listener to all interfaces; require an explicit address for the local API.
- Q: Should an all-interface listen address cover both IPv4 and IPv6, or should each address family be configured separately? → A: The webhook all-interface address covers both IPv4 and IPv6 where available.
- Q: If an interface has no TLS certificate configured, when may its traffic be served without TLS directly at the broker? → A: Allow plaintext between the broker and an operator-configured trusted TLS terminator, but require HTTPS on the client-facing path for both interfaces.
- Q: If the broker cannot bind one of several configured IPv4 or IPv6 addresses, should it stop or serve on the addresses that did bind? → A: Fail startup if any configured address cannot be bound.

### Session 2026-11-28

- Q: Which console sessions may operators use for the CLI? → A: Authorized operators may use a local TTY, a graphical terminal, or an SSH session.
- Q: Which OS users should be allowed to perform CLI operator actions? → A: Administrators designate authorized OS users or groups.
- Q: Must the broker deny SSH forwarding of its administrative socket? → A: No; SSH socket-forwarding policy is outside the broker's security boundary.
- Q: Must the broker prevent a malicious authorized shell user from deliberately relaying administrative commands to another machine? → A: No; deliberate misuse by an authorized OS user is outside the broker's security boundary.
- Q: Is a host administrator with unrestricted root access outside the broker's security boundary? → A: Yes; unrestricted root access is outside the boundary.
- Q: May an authorized OS user access the broker's local administrative socket directly using software other than the CLI? → A: Yes; direct local access uses the same OS authorization rules.
- Q: What should happen to a vehicle's cached data when it is unregistered? → A: Delete its cached data; re-registration starts without cached data.
- Q: When a vehicle is unregistered, what should happen to its stored webhook payload history? → A: Delete its stored payloads while retaining event IDs needed for duplicate detection.
- Q: If deleting a vehicle's cached data or webhook payloads fails, should unregistering fail as well? → A: Unregister the vehicle and report that deletion failed.
- Q: If deletion failed, may the operator re-register that vehicle before its old data is successfully deleted? → A: No; block re-registration until cleanup succeeds.
- Q: How should failed vehicle-data deletion be retried? → A: Retry on broker restart and allow an operator-triggered retry through the UI or CLI.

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
3. **Given** a vehicle is registered, **When** the operator unregisters it, **Then** it is no longer presented as a managed vehicle or served as an active vehicle by the API, its cached data and stored webhook payloads are deleted, and event IDs needed for duplicate detection are retained.
4. **Given** provider authorization or vehicle management fails, **When** the operator views the UI, **Then** the failure is reported without falsely showing the requested connection or registration as successful.
5. **Given** initial web UI operator credentials have been set up through the CLI, **When** an operator presents valid authorization to use an administrative action, **Then** the action is available; requests without valid operator authorization are denied.
6. **Given** a client has a valid API app token but no web UI operator authorization, **When** it attempts an administrative action, **Then** the UI denies the action.
7. **Given** a vehicle has been unregistered, **When** it is registered again, **Then** it starts without the previously cached data.
8. **Given** deletion of an unregistered vehicle's cached data or webhook payloads fails, **When** the operator unregisters it, **Then** the vehicle remains unregistered and the deletion failure is reported.
9. **Given** deletion of an unregistered vehicle's data has not succeeded, **When** the operator attempts to register it again, **Then** registration is denied until cleanup succeeds.
10. **Given** deletion failed, **When** the broker restarts or an operator requests a retry through the UI or CLI, **Then** it retries the deletion and reports the outcome.

### User Story 3 - Refresh stale data at startup and control API access (Priority: P2)

An operator configures the freshness threshold used for the broker's one-time startup initialization. Local clients use app tokens to read the broker API.

**Why this priority**: Notifications are the primary update path; a one-time startup initialization can fetch initial values for registered vehicles and refresh sufficiently old cached data without polling periodically while the broker is running.

**Independent Test**: Configure the freshness threshold, restart the broker with a registered vehicle that has no cached data and vehicles whose cached data is both older and newer than that threshold, and verify that the empty-cache vehicle and only the older cached data are eligible for the one-time startup initialization. Verify there is no polling while the broker remains running and that API requests without a valid app token are rejected.

**Acceptance Scenarios**:

1. **Given** a broker has restarted and a registered vehicle has no cached data, **When** the one-time startup initialization occurs, **Then** Smartcar data is requested for that vehicle to fetch its initial values.
2. **Given** a broker has restarted and a registered vehicle's latest cached data is older than the configured freshness threshold, **When** the one-time startup initialization occurs, **Then** Smartcar data may be requested for that vehicle only as part of that initialization.
3. **Given** a broker has restarted and a registered vehicle's latest cached data is not older than the configured freshness threshold, **When** the one-time startup initialization occurs, **Then** Smartcar data is not requested for that vehicle.
4. **Given** the startup initialization has completed and the broker remains running, **When** time passes or clients read cached data, **Then** the broker does not poll Smartcar.
5. **Given** a client repeatedly reads cached data, **When** each read is served, **Then** those reads do not cause Smartcar polling.
6. **Given** an operator creates an app token, **When** the token is created, **Then** the UI or CLI displays its full secret once and never reveals it again; **when** an API client presents that valid token, **Then** the API permits the requested read; **when** a request has a missing, invalid, or revoked token, **Then** the API rejects it.
7. **Given** an operator no longer needs an app token, **When** they revoke it in the UI, **Then** subsequent API requests using that token are rejected.
8. **Given** the broker has an active Smartcar connection, registered vehicles, app tokens, cached vehicle data, and a configured freshness threshold, **When** the broker restarts, **Then** it restores that connection and state, including the threshold.

### User Story 4 - Manage the broker from the CLI (Priority: P1)

An operator uses the CLI as an alternative to the web UI for every operator-facing capability except initiating Smartcar authorization: managing vehicles and app tokens, configuring the startup freshness threshold, and inspecting broker state. The CLI also sets up the initial credentials for simple web UI operator authorization; it does not manage user accounts.

**Why this priority**: Operators need to manage the broker in environments where a browser-based interface is inconvenient or unavailable, while Smartcar authorization remains a web UI workflow.

**Independent Test**: Using the CLI, complete every operator workflow except initiating Smartcar authorization and verify that the resulting connection, vehicle, token, and startup freshness-threshold state matches the outcome of the equivalent web UI workflow.

**Acceptance Scenarios**:

1. **Given** Smartcar authorization has been initiated from the web UI, **When** the operator inspects connection state from the CLI, **Then** the CLI reports the resulting connection state.
2. **Given** no active Smartcar connection exists, **When** the operator attempts to initiate authorization from the CLI, **Then** the CLI does not initiate authorization and identifies the web UI as the place to start it.
3. **Given** a Smartcar connection exists, **When** the operator uses the CLI to list, register, or unregister vehicles, **Then** the CLI reports the resulting managed-vehicle state.
4. **Given** the startup freshness threshold needs to change, **When** the operator configures it from the CLI, **Then** the broker applies the configuration and the CLI reports the active threshold.
5. **Given** an app token needs to be managed, **When** the operator creates or revokes it from the CLI, **Then** the API accepts the created token and rejects the revoked token.
6. **Given** a CLI operation fails, **When** the operator views its result, **Then** the failure is reported without falsely indicating that the requested change succeeded.
7. **Given** an operator can manage the broker through the web UI, **When** the operator performs any supported operation other than initiating Smartcar authorization through the CLI, **Then** both interfaces expose equivalent capabilities and produce the same broker state.
8. **Given** web UI operator authorization has not been initialized, **When** an operator sets up its initial credentials through the CLI, **Then** those credentials can authorize operator use of the UI without creating user accounts or roles, and they remain distinct from client API app tokens.
9. **Given** an administrator-designated OS user or group member uses a local TTY, graphical terminal, or SSH session, **When** they invoke a supported CLI operation, including initial credential setup, **Then** the operation is available regardless of the console session type.
10. **Given** an unprivileged OS user is not designated or a member of a designated group, **When** they invoke a CLI operation from any console session type, **Then** the operation is denied.
11. **Given** an SSH session is used for CLI administration, **When** an authorized operator runs a supported command on the broker host, **Then** the operation is available under the same OS authorization rules.
12. **Given** an administrator-designated OS user or group member accesses the local administrative socket directly using other software on the broker host, **When** they request a supported operation, **Then** the same OS authorization rules apply.

### User Story 5 - Configure network interfaces (Priority: P1)

An operator configures the public Smartcar webhook interface and the private local API interface independently, so each can use its own listen address or addresses, port, and TLS certificate while preserving the separation between public callbacks and private client access.

**Why this priority**: The broker must be reachable by Smartcar for callbacks without making local client access publicly available, and operators need to fit each interface to their network.

**Independent Test**: Configure the webhook and API interfaces with different addresses, ports, and TLS certificates, then verify each interface's listeners and presented certificate independently. Exercise IPv4 and IPv6 addresses on both interfaces and verify that the API remains within the private-network boundary while the webhook remains reachable for callbacks.

**Acceptance Scenarios**:

1. **Given** the webhook and API interfaces have different configured listen addresses and ports, **When** the broker starts, **Then** each interface listens on its own configured address or addresses and port, and changing one interface's settings does not change the other's.
2. **Given** an IPv4 address is configured for either interface, **When** a client connects to that address and its configured port, **Then** the corresponding interface is reachable there.
3. **Given** an IPv6 address is configured for either interface, **When** a client connects to that address and its configured port, **Then** the corresponding interface is reachable there.
4. **Given** different TLS certificates are configured for the webhook and API interfaces, **When** a TLS connection is made to each interface, **Then** each presents its own configured certificate, and changing one certificate does not change the certificate presented by the other.
5. **Given** the webhook interface is configured for public callback access and the API interface for the private network, **When** a Smartcar callback or local client request is made, **Then** the webhook is reachable for the callback and the API remains inaccessible from outside its configured private-network boundary.

### Edge Cases

- A webhook is duplicated, delayed, delivered out of order, malformed, or cannot be associated with a registered vehicle.
- Smartcar temporarily cannot be reached or provider authorization expires during a one-time startup initialization.
- A vehicle is unregistered while a notification or a startup initialization request for it is in flight.
- Vehicle-data deletion fails after unregistering; the vehicle remains unregistered, re-registration is blocked, and cleanup can be retried.
- A registered vehicle has no cached data, partial data, or stale data; during startup initialization, a vehicle without cached data is eligible for an initial-values request regardless of the freshness threshold.
- An app token is revoked while a client request is in progress.
- A user attempts an administrative web UI action without valid operator authorization or presents a client API app token instead of operator authorization.
- Initial web UI operator authorization has not yet been set up through the CLI.
- A local client or operator attempts to use the client API or UI from outside the configured private-network boundary; the public Smartcar webhook ingress remains separately reachable for callbacks.
- One or more configured webhook or API listen addresses cannot be bound; the broker fails startup instead of serving on only a subset of the configured addresses.
- A user invokes the CLI without OS permission to manage the broker; authorized SSH access to the CLI does not make the client API or UI publicly reachable.
- An authorized OS user deliberately relays administrative commands through another mechanism; preventing such misuse is outside the broker's security boundary.
- Provider data contains an unfamiliar field, an unsupported value, or a value that cannot be represented in the evcc-oriented response.
- Local storage is unavailable or full when new notification data arrives.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: The broker MUST provide a public Smartcar notification endpoint reachable for Smartcar webhook callbacks and accept notifications for vehicles managed by the broker.
- **FR-002**: The broker MUST validate incoming notifications before consuming them and MUST safely reject malformed or invalid notifications. Webhook Callbacks and Payloads must be verified according to smartcar API Reference.
- **FR-003**: The broker MUST cache accepted notification data locally and associate it with the relevant vehicle and receipt time.
- **FR-004**: The broker MUST make the latest cached notification data available to clients without requiring each client read to request data from Smartcar.
- **FR-005**: The raw API representation MUST preserve the received payload's structure, field names, data types, and values; it MUST NOT silently omit or normalize received fields.
- **FR-006**: The evcc-oriented API representation MUST expose core telemetry, including charge level, range, charging state, and charge limit when available, using values derivable from available Smartcar data. It MUST identify unavailable values rather than inventing them.
- **FR-007**: API responses MUST identify the vehicle and the time associated with the returned data, and MUST make stale or unavailable data distinguishable from current data.
- **FR-008**: The broker MUST allow an operator to initiate Smartcar authorization only from the web UI and view whether the connection is active, incomplete, or in error through the web UI or CLI.
- **FR-009**: The broker MUST allow an operator to register and unregister vehicles through the web UI or CLI and show the current managed-vehicle list.
- **FR-010**: The broker MUST limit Smartcar polling to a one-time startup initialization after a broker restart. During that initialization, it MUST request Smartcar data for registered vehicles with no cached data to fetch initial values; for registered vehicles with cached data, it MUST request Smartcar data only when the latest cached data is older than the configured freshness threshold.
- **FR-011**: The broker MUST allow an operator to configure the startup freshness threshold through the web UI or CLI. The default threshold MUST be 5 minutes, and the configured value MUST persist across broker restarts until changed.
- **FR-012**: The broker MUST NOT poll Smartcar periodically while it remains running, and an API read MUST NOT trigger Smartcar polling.
- **FR-013**: The broker MUST allow an operator to create and revoke app tokens through the web UI or CLI. The full token secret MUST be displayed only at creation and MUST NOT be revealed again. The API MUST reject requests with missing, invalid, or revoked tokens.
- **FR-014**: The Smartcar webhook ingress MUST be publicly reachable for callbacks. The client API and operator UI MUST remain within the configured private-network boundary, with local clients polling the client API for cached data. Smartcar callbacks MUST target the public webhook ingress, not the private client API or UI; a polling-only substitute or intermediary MUST NOT be required in place of this public ingress.
- **FR-015**: The broker MUST document its API operations, request and response schemas, and relevant error responses in an OpenAPI description, consistent with the project constitution.
- **FR-016**: When notifications or a one-time startup initialization request fail, the broker MUST retain any previously cached data and report its age and the latest failure state without presenting stale data as newly received; if no cached data exists, it MUST report that data remains unavailable and identify the latest failure state.
- **FR-017**: The broker MUST associate accepted notification data only with registered vehicles, MUST NOT continue serving an unregistered vehicle as active, and MUST delete its cached data and stored webhook payloads on unregistering while retaining event IDs needed for duplicate detection. If deletion fails, the vehicle MUST remain unregistered, the failure MUST be reported, and re-registration MUST be denied until cleanup succeeds. Re-registration MUST start without the previously cached data.
- **FR-017a**: The broker MUST preserve pending deletion state across restarts, retry failed deletion on restart, and allow an operator to retry through the UI or CLI. It MUST report the retry outcome without triggering Smartcar polling.
- **FR-018**: The CLI MUST provide an operator-facing alternative to every operator capability available in the web UI except initiating Smartcar authorization, including viewing connection and managed-vehicle state, registering and unregistering vehicles, managing app tokens, and configuring the startup freshness threshold. CLI operations MUST produce the same broker state and outcomes as their web UI equivalents.
- **FR-019**: The CLI MUST be available to administrator-designated OS users and groups from local TTYs, graphical terminals, and SSH sessions, including for initial credential setup. Direct access to the local administrative socket by other software on the broker host MUST use the same OS authorization rules. OS user management MUST be sufficient to authorize operator actions. The CLI MUST NOT make the client API or web UI publicly reachable.
- **FR-020**: The web UI MUST require a simple operator authorization mechanism for administrative actions. It MUST NOT provide user-account or role management. Client API app tokens MUST NOT authorize operator actions.
- **FR-021**: The broker MUST preserve its Smartcar connection, registered vehicles, app tokens, and cached vehicle data across restarts.
- **FR-022**: The CLI MUST allow an operator to set up the initial credentials used for web UI operator authorization. This setup MUST NOT create user accounts or roles, and the credentials MUST remain distinct from client API app tokens.
- **FR-023**: The broker MUST allow independent configuration of the public webhook interface's and local API interface's listen address or addresses, listen port, and TLS certificate. Changing the settings for one interface MUST NOT implicitly change the settings for the other.
- **FR-023a**: If no webhook listen address is configured, the webhook listener MUST listen on all interfaces. The local API MUST require an explicitly configured listen address; the broker MUST NOT start the API listener without one.
- **FR-024**: Both the public webhook interface and the local API interface MUST support listening on configured IPv4 and IPv6 addresses, including multiple configured addresses.
- **FR-024a**: The webhook's all-interface default MUST cover both IPv4 and IPv6 address families where available on the host.
- **FR-024b**: The broker MUST fail startup if it cannot bind any configured listen address; it MUST NOT silently serve on only a subset of configured addresses.
- **FR-025**: The public webhook interface MUST remain reachable for Smartcar callbacks, and the local API interface MUST remain within the configured private-network boundary, regardless of their independently configured listen settings.
- **FR-026**: When TLS certificates are configured for the webhook and API interfaces, each interface MUST present its own configured certificate for TLS connections; configuring or changing one interface's certificate MUST NOT change the certificate used by the other.
- **FR-026a**: Both interfaces MUST use HTTPS on the client-facing path. Traffic between the broker and an operator-configured trusted TLS terminator MAY use plaintext. When TLS terminates at the broker, each interface MUST use its independently configured certificate.

### Key Entities

- **Smartcar connection**: The provider authorization state used by the broker, including whether authorization is pending, active, or in error.
- **Managed vehicle**: A vehicle associated with a Smartcar connection and explicitly registered for broker service.
- **Notification record**: A Smartcar payload received for a vehicle, along with receipt time and processing state.
- **Cached vehicle data**: The latest accepted notification data available for a managed vehicle, including its age and any known freshness or error state.
- **App token**: A credential created by an operator to authorize a local client to read the broker API; it can be revoked.
- **Startup freshness threshold**: The operator-configurable age threshold used to determine whether a registered vehicle with cached data is eligible for a Smartcar request during the one-time startup initialization; it defaults to 5 minutes. Registered vehicles with no cached data are requested during initialization to fetch initial values, regardless of this threshold.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: For 95% of reads of existing cached data in the target local environment, the client receives a response within 1 second without a corresponding Smartcar read.
- **SC-002**: For 95% of valid notifications accepted by the broker, the resulting cached data is available through the API within 5 seconds of receipt.
- **SC-003**: Across tests spanning broker restarts and continuous running periods, every Smartcar polling request occurs only during the one-time startup initialization and only for a registered vehicle with no cached data or with latest cached data older than the configured threshold (default 5 minutes); zero polling requests occur while the broker remains running after initialization.
- **SC-004**: 100% of unauthenticated, invalid-token, or revoked-token API read attempts are rejected.
- **SC-005**: In a representative operator usability test, an operator can connect a Smartcar account, register a vehicle, create an app token, and retrieve vehicle data without assistance in under 10 minutes.
- **SC-006**: For every test notification accepted by the broker, the raw API representation preserves all payload fields, types, and values, and the response exposes the notification's associated vehicle and receipt time.
- **SC-007**: Every operator capability available in the web UI except initiating Smartcar authorization can be completed through the CLI with equivalent broker state and outcome, as verified by a test of each capability.
- **SC-008**: 100% of administrative web UI attempts without valid operator authorization are denied, and a valid client API app token alone never grants operator access; initial operator credentials can be set up through the CLI without creating user accounts or roles.
- **SC-009**: In listener conformance tests, both interfaces are reachable on every configured IPv4 and IPv6 address and port, each presents its independently configured TLS certificate when configured, and the local API remains within the private-network boundary while the webhook remains reachable for callbacks.

## Assumptions

- The broker has one operator-managed Smartcar connection in the first release; the connection may contain multiple vehicles.
- Smartcar polling is limited to one-time startup initialization after a broker restart. Registered vehicles with no cached data are requested to fetch initial values; vehicles with cached data are eligible only when their latest data is older than the configured freshness threshold, which defaults to 5 minutes. No polling occurs periodically while the broker remains running.
- “Raw” means preserving the payload's data structure, field names, types, and values; insignificant JSON whitespace or byte-for-byte transport framing need not be preserved.
- An app token is a local client credential with read access to the broker API. The web UI and CLI are administrative surfaces for creating and revoking tokens.
- Web UI operator authorization is a simple mechanism separate from client API app-token authorization. Initial operator credentials are set up through the CLI; this specification intentionally does not choose their format or prescribe user accounts, roles, or password-recovery flows.
- The CLI is an additional operator interface with the same capabilities as the web UI except initiating Smartcar authorization, which is available only in the web UI. OS-authorized operators can use the CLI from local TTYs, graphical terminals, and SSH sessions. The web UI requires operator authorization, separate from client API app tokens.
- Administrators control the designated OS users and groups; SSH socket-forwarding policy, unrestricted root access, and deliberate misuse of authorized shell access to relay commands are outside the broker's security boundary.
- The broker restores its Smartcar connection, registered vehicles, app tokens, cached vehicle data, and configured freshness threshold after a restart.
- The webhook and local API interfaces have independently configurable listen addresses, ports, and TLS certificates. The webhook defaults to listening on all interfaces; the local API requires an explicit listen address. Configuration syntax, field names, and deployment method are not prescribed.
- Both interfaces use HTTPS on their client-facing paths. An operator-configured trusted TLS terminator may provide HTTPS, in which case its connection to the broker may use plaintext; if TLS terminates at the broker, each interface uses its own configured certificate.
- Data from a previously received notification remains readable during provider outages and is labeled with its age; when no cached data exists, initial values are requested during startup initialization. The default startup freshness threshold is 5 minutes.
- The provider's connection and notification behavior is subject to Smartcar's account permissions, plan, and service availability.
- No remote vehicle commands, data not derivable from Smartcar, or unrelated provider integrations are included.
- The operator UI and client API are intended for local tools on the private network and are separate from the public Smartcar webhook ingress.
