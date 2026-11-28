# Feature Specification: Deployment Configuration File

**Feature Branch**: `002-deployment-config`

**Created**: 2026-11-28

**Status**: Draft

**Input**: Migrate all non-database deployment configuration from environment variables to a YAML configuration file; retain database-managed configuration. Use `--config PATH`, defaulting to `/etc/smartcar-broker/config.yaml`. Keep provider credential contents in one separately protected YAML file referenced by path in the configuration. Do not support environment overrides.

## Clarifications

### Session 2026-11-28

- Q: What ownership and permission rule applies to the deployment configuration file? → A: The application performs no ownership or permission checks on the deployment configuration file; deployment administrators are responsible for protecting it. Existing checks apply to the separately protected provider credentials file.

## User Scenarios & Testing _(mandatory)_

### User Story 1 - Configure a deployment from one file (Priority: P1)

An operator prepares a YAML file containing the broker's deployment settings and starts the service with the default path or a selected file. The broker uses these settings instead of environment variables, while preserving existing deployment behavior.

**Why this priority**: A single authoritative deployment configuration is the core migration and avoids differing settings from hidden environment values.

**Independent Test**: Start a representative deployment with a complete file and conflicting legacy environment variables; verify all deployment settings come from the file and the expected service interfaces work.

**Acceptance Scenarios**:

1. **Given** a valid file at `/etc/smartcar-broker/config.yaml`, **When** the operator starts the service without `--config`, **Then** the service uses that file.
2. **Given** a valid file at another path, **When** the operator starts the service with `--config PATH`, **Then** the service uses the selected file instead of the default.
3. **Given** a valid file and conflicting legacy environment variables, **When** the service starts, **Then** it uses the file values and ignores those environment variables, including variables for settings absent from the file.
4. **Given** a migrated file with equivalent listener, database location, socket, provider and callback settings, **When** the service starts, **Then** its corresponding deployment behavior remains equivalent to the previous configuration.

### User Story 2 - Use local operator commands with the selected deployment (Priority: P1)

An operator uses the local CLI with the same configuration file as the service so that commands connect to the intended operator socket without relying on environment variables.

**Why this priority**: The deployment migration must not strand operators when a non-default socket is used.

**Independent Test**: Run a service with a non-default socket from a selected configuration file, invoke a local operator command with that file and conflicting socket environment variable, and verify that the command reaches the intended service.

**Acceptance Scenarios**:

1. **Given** a running service using a non-default socket defined in a file, **When** an authorized operator invokes a local command with `--config PATH` selecting that file, **Then** the command connects to that socket and performs the requested operation.
2. **Given** an operator command invoked without `--config`, **When** it resolves the socket, **Then** it uses the default configuration file and its configured socket or the existing socket default.
3. **Given** a conflicting legacy socket environment variable, **When** an operator command reads its selected configuration, **Then** the environment variable does not change the selected socket.

### User Story 3 - Protect provider credentials and existing managed settings (Priority: P1)

An operator keeps provider credential values in a separately protected YAML file and leaves ongoing operator-managed configuration in the database, preserving those values and their management across the deployment migration.

**Why this priority**: Migration must not expose credentials or overwrite the broker's existing managed state.

**Independent Test**: Reference a protected credentials file from a deployment file and restart against an existing database with a non-default freshness threshold; verify the provider credentials are usable without disclosure and the threshold remains unchanged and manageable.

**Acceptance Scenarios**:

1. **Given** a deployment file containing the path to a protected provider credentials file, **When** the service starts, **Then** it reads the required credential values from that file rather than from the deployment file or environment.
2. **Given** a configured provider credential file is missing, unreadable, or inadequately protected, **When** the service starts, **Then** startup fails with an actionable error that does not reveal credential contents.
3. **Given** an existing database with a non-default startup freshness threshold and other managed state, **When** the deployment configuration is migrated and the broker restarts, **Then** the managed state is retained and the threshold remains changeable through existing operator interfaces.

### User Story 4 - Diagnose invalid configuration safely (Priority: P2)

An operator receives clear, safe errors when a selected configuration file cannot be used, rather than starting an unintended or partially configured deployment.

**Why this priority**: Reliable failure behavior prevents accidental exposure and reduces troubleshooting time.

**Independent Test**: Exercise missing, malformed and invalid files for service startup and socket-using operator commands, then verify actionable errors and no successful operation using unintended settings.

**Acceptance Scenarios**:

1. **Given** a selected configuration file is missing, unreadable, or malformed, **When** a service or local operator command is invoked, **Then** it fails with an actionable error identifying the configuration problem and does not fall back to another file or environment variables.
2. **Given** a service configuration omits a required setting or contains an invalid or unknown setting, **When** the service starts, **Then** startup fails and identifies the problematic setting without exposing credential contents.
3. **Given** a valid configuration has an omitted optional setting, **When** the relevant command runs, **Then** the existing documented default is used.
4. **Given** an otherwise valid configuration file readable by the invoking process, **When** its owner or permissions differ from recommended administrative protections, **Then** the application does not reject it based on ownership or permissions.

### Edge Cases

- Empty, malformed, unreadable or missing selected files fail; selecting a bad explicit path never falls back to the default path.
- Duplicate or unknown configuration fields, invalid types, invalid ports, invalid addresses and contradictory TLS settings are rejected with actionable errors.
- Service startup validates all required deployment settings; socket-using operator commands require a readable, valid selected file and validate the socket settings they use, without requiring the service's provider credential files to be readable by the operator.
- A missing provider credential file, unsafe permissions, non-regular file, or invalid single-line contents prevents service startup; messages and logs never include credential contents.
- Missing optional webhook addresses retain the existing all-interface default; API addresses remain explicit and non-wildcard. Binding failure on any configured address still fails startup.
- If an existing database cannot be opened, the service fails rather than silently replacing managed configuration with file values.
- Changes to the file take effect when the relevant service or command next starts; live reloading is not required.

## Requirements _(mandatory)_

### Functional Requirements

- **FR-001**: The service and local operator commands that connect to it MUST use a YAML deployment configuration file for all non-database deployment settings previously supplied through application environment variables.
- **FR-002**: The service and those operator commands MUST accept `--config PATH`; when omitted, they MUST select `/etc/smartcar-broker/config.yaml`. An explicitly selected file MUST be the only file used for deployment configuration.
- **FR-003**: Application environment variables MUST NOT supply, override, or supplement deployment configuration, including when a file setting is missing. This includes the legacy operator socket variable.
- **FR-004**: The deployment file MUST support the existing independently configured webhook and private API/UI listener addresses, ports, TLS certificate and key paths, and trusted-terminator choices.
- **FR-005**: The deployment file MUST support the database location, operator socket path and operator group ID, provider credentials file path, and Smartcar Connect redirect URI.
- **FR-006**: Existing required settings and defaults MUST be preserved: both listener ports, explicit non-wildcard API addresses, database location, a protected provider credentials YAML file containing all three credentials, and the registered HTTPS callback URI ending in `/ui/connect/callback` without a query are required for service startup; webhook addresses default to all interfaces, the operator socket defaults to `/run/smartcar-broker/operator.sock`, and an omitted operator group ID defaults to the broker process's group ID.
- **FR-007**: Existing listener security and behavior MUST remain intact: independent interfaces, IPv4/IPv6 support, an explicit private API boundary, HTTPS on client-facing paths, either a complete certificate/key pair or an explicitly trusted terminator per interface, and failure if any configured address cannot bind.
- **FR-008**: Provider application ID, client secret and management token contents MUST reside in one protected YAML file referenced by an absolute path, not embedded in the deployment file or supplied through environment variables. Existing checks requiring a broker-owned regular file inaccessible to group and other users, with non-empty single-line values, MUST remain in force.
- **FR-009**: Errors and logs MUST NOT disclose provider credential contents. Missing, unreadable, insecure or invalid required credential files MUST prevent service startup and produce an actionable error.
- **FR-010**: Database-managed configuration and state, including the operator-managed startup freshness threshold, MUST remain in the database, persist across restart, and remain manageable through their existing operator interfaces. The deployment file MUST NOT replace or overwrite them; the database location is deployment configuration and MUST be specified in the file.
- **FR-011**: A missing, unreadable, empty or malformed selected file MUST cause the invoked service or local operator command to fail with an actionable error, without falling back to another file or environment variables.
- **FR-012**: The service MUST reject duplicate or unknown fields and missing, invalid, contradictory or incorrectly typed deployment settings before serving traffic, with an actionable error identifying the problem. A local operator command MUST reject malformed files, duplicate or unknown fields and invalid socket settings before connecting, but MUST NOT require access to provider credential contents.
- **FR-013**: Socket-using operator commands MUST use the socket specified in their selected file, or the existing socket default when omitted, and MUST retain existing local authorization behavior.
- **FR-014**: Configuration changes MUST apply on the next service or command invocation; live reload and automatic conversion of existing environment-based deployments are out of scope.
- **FR-015**: The application MUST NOT enforce ownership or permission checks on the deployment configuration file; deployment administrators are responsible for protecting it from unauthorized modification. Operating-system access controls still apply, and the separate provider credential-file checks in FR-008 remain mandatory.

### Key Entities _(include if feature involves data)_

- **Deployment configuration**: The selected YAML file containing non-database settings for service deployment and local socket access.
- **Provider credential file**: A protected, separate YAML file containing all three provider credentials, referenced by an absolute path in deployment configuration.
- **Database-managed configuration and state**: Existing persistent settings and operational records, including the startup freshness threshold, managed through established operator interfaces rather than the deployment file.

## Success Criteria _(mandatory)_

### Measurable Outcomes

- **SC-001**: In a migration acceptance test covering every existing environment-backed deployment setting, 100% of settings are supplied by the selected file or their existing documented defaults, and no conflicting legacy environment value changes the outcome.
- **SC-002**: In acceptance tests of default and explicitly selected paths, 100% of service and local operator invocations use the intended file and socket; invalid selected files never cause fallback.
- **SC-003**: In tests of the provider credentials file, 100% of missing, unreadable, insecure or invalid files prevent startup, and no credential value appears in errors or logs.
- **SC-004**: In restart tests using an existing database, 100% of preexisting managed settings and state remain available, including a non-default freshness threshold that can still be changed by an operator.
- **SC-005**: In a representative operator migration exercise, at least 90% of participants start the service and run a local command with the intended settings on their first attempt using the provided deployment guidance.

## Assumptions

- Existing deployments require an operator-prepared configuration file; the migration does not automatically import environment variables.
- The database remains available and compatible; migration of database contents, database-managed settings and operator workflows is outside this feature.
- Existing deployment security, listener defaults and provider credential-file validation remain unchanged except for where their configuration is supplied.
- Service and socket-using operator commands can access the selected deployment file; operator commands do not need access to provider credential files.
- Deployment administrators protect the configuration file and its location against unauthorized modification.
- The file describes settings, not credential contents. TLS certificate and key paths continue to refer to their existing files.
- This specification does not prescribe YAML field names or the position of `--config` among command arguments; planning will define a consistent command contract.
