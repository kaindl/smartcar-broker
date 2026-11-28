# Validation quickstart

This is an implementation validation guide. The broker is under development; the
commands and scenarios below are acceptance targets, not claims that they already
pass. Record the test environment and results against each success criterion.

## Prerequisites and setup

- Linux host, Go 1.26+ and writable persistent storage. Use a patched Go toolchain; only one broker instance uses the database. Validate operator setup and CLI use from local TTY, graphical terminal, and SSH terminal sessions.
- Smartcar application with simulated vehicle, appropriate permissions/signals and v4 webhook; provider application ID, client secret and management token stored in owner-restricted secret files, not shell history, source or command-line arguments. Configure the provider's dashboard with the public HTTPS webhook URL and private HTTPS Connect redirect URI. The browser must reach the latter; Smartcar must accept its registered URI.
- Firewall or TLS termination exposes only `/webhooks/smartcar` on the public listener. Bind UI/client API on a private interface; arrange private TLS. Allow the local Unix socket only to administrator-designated OS users/groups. SSH socket-forwarding policy is outside the broker's security boundary. No tunnel is required in production. For isolated tests, use a local fake provider and test certificates.
- Configure and persist the startup freshness threshold; its default is 5 minutes.
- Install an OpenAPI 3.0 validator approved for the environment, such as `openapi-spec-validator`, without adding it as a project runtime dependency.

## Listener and daemon configuration

`smartcar-broker serve` reads these environment settings:

- `SMARTCAR_BROKER_WEBHOOK_PORT` and `SMARTCAR_BROKER_API_PORT` are required.
- `SMARTCAR_BROKER_WEBHOOK_ADDRESSES` is a comma-separated list of IP addresses;
  omit it to listen on all available IPv4 and IPv6 interfaces.
  `SMARTCAR_BROKER_API_ADDRESSES` is required and must list explicit,
  non-wildcard IP addresses for the private network.
- Each interface independently requires `SMARTCAR_BROKER_WEBHOOK_TLS_CERT` and
  `SMARTCAR_BROKER_WEBHOOK_TLS_KEY`, or `SMARTCAR_BROKER_API_TLS_CERT` and
  `SMARTCAR_BROKER_API_TLS_KEY`. Paths identify PEM certificate and key files.
  Alternatively, set the respective `SMARTCAR_BROKER_WEBHOOK_TRUSTED_TERMINATOR`
  or `SMARTCAR_BROKER_API_TRUSTED_TERMINATOR` to `true` for plaintext traffic
  exclusively behind an operator-configured HTTPS terminator. This flag does
  not authenticate the terminator or enforce firewall rules: restrict direct
  listener access to the trusted terminator with network controls.
- Set `SMARTCAR_BROKER_DATABASE` to the persistent database path.
  `SMARTCAR_BROKER_SOCKET` defaults to `/run/smartcar-broker/operator.sock`;
  its parent directory must already exist and not be group/world-writable.
  `SMARTCAR_BROKER_OPERATOR_GROUP_ID` optionally sets the socket group ID.
  The parent must also be searchable by designated operators. The socket
  owner and members of its designated group may use the CLI or connect
  directly, regardless of terminal type. Linux peer credentials include
  supplementary groups; failure to retrieve them denies the request.
  SSH socket-forwarding policy is outside the broker's security boundary.
- Set `SMARTCAR_BROKER_APPLICATION_ID_FILE`,
  `SMARTCAR_BROKER_CLIENT_SECRET_FILE`, and
  `SMARTCAR_BROKER_MANAGEMENT_TOKEN_FILE` to absolute paths of regular,
  broker-owned files inaccessible to group and other users. Set
  `SMARTCAR_BROKER_REDIRECT_URI` to the registered private HTTPS URL ending in
  `/ui/connect/callback`.

The webhook listener exposes only the webhook path; the API/UI listener must
remain inside the private-network boundary. Enforce isolation with firewall,
routing and trusted-terminator configuration, independently of bearer-token
and operator authentication.

After restoring durable state and binding listeners, the daemon performs one
startup refresh before serving requests. Provider failures are recorded in
operator failure status and reported without provider details; cached data is
retained and the service continues. Initialization or storage errors prevent
the daemon from serving.

## Automated contract and integration checks

From repository root, after implementation and dependency license approval:

```sh
go test ./...
go test -race ./...
go test ./tests/contract/... ./tests/integration/...
openapi-spec-validator specs/001-smartcar-broker/contracts/openapi.yaml
```

Before implementing each interface, write its contract test and run the relevant package test to confirm failure for the missing behavior; implement and rerun until it passes. Validate `specs/001-smartcar-broker/contracts/openapi.yaml` with an OpenAPI 3.0 validator and verify HTTP contract tests cover all operations and errors. Test authenticated and unauthenticated access, malformed/signature-invalid and valid VERIFY/vehicle/error events, duplicate IDs and out-of-order sequences, unknown fields, storage failure, mixed-source signal freshness, no-data, revocation, restart, and unregister versus in-flight webhook/startup refresh.

Use a fake clock/provider and a persisted database to restart the broker with registered vehicles whose cached data is older than, equal to, and newer than the configured threshold, plus a registered vehicle with no cached data and an unregistered stale vehicle. Verify that the uncached registered vehicle receives initial data, only registered vehicles with existing data older than the threshold are refreshed, the unregistered vehicle is not requested, the threshold persists across restart, and there is no further vehicle-data polling while the process remains running—including after time passes or clients read cached data. Operator-initiated vehicle-list metadata requests are not telemetry polls. Verify that a failed startup refresh retains existing cached values and does not cause a runtime retry; startup-only data makes evcc available but not raw.

Listener conformance tests must cover the webhook's default IPv4/IPv6 all-interface binding where available, missing private address, multiple explicit addresses for each interface, independently configured ports and certificates, and startup failure if any configured bind fails. Exercise both broker-terminated HTTPS and explicitly trusted TLS termination; verify private API/UI isolation independently of the public webhook.

## End-to-end acceptance

1. Start the implemented service using `smartcar-broker serve` with deployment configuration and secret files as documented by implementation. Run `smartcar-broker operator init` from an authorized local TTY, graphical terminal, and SSH terminal in separate clean test setups; enter a shared password without echo and confirm each invocation executes on the broker host. Confirm an unauthorized OS user is denied, while authorized non-CLI local software connecting directly to the socket is allowed under the same OS identity rules. Do not treat daemon peer credentials as proof of remote origin, and do not claim protection against a deliberate custom relay by an authorized shell user.
2. Visit the private UI, authenticate, start Smartcar Connect **in the UI only** and complete the simulator authorization; confirm the UI and `smartcar-broker status` report the same active connection. A CLI connect attempt must fail and direct the operator to the UI. Test invalid/expired/replayed state and denial without a false success.
3. Use UI or `smartcar-broker vehicles list` and `smartcar-broker vehicles register VEHICLE_ID` to register the simulated vehicle. Configure its webhook subscription as described in [operator contract](contracts/operator.md); verify Smartcar's signed VERIFY challenge succeeds. Deliver representative signed state payloads, including an unknown nested field, and confirm invalid signatures and malformed payloads are rejected.
4. Create an app token through UI or `smartcar-broker tokens create --label evcc`; copy the secret from its one-time display into a protected client credential store. Fetch `/api/v1/vehicles/{vehicleId}/raw` and `/api/v1/vehicles/{vehicleId}/evcc` over private HTTPS with that bearer token. Check raw JSON preserves all fields, types and values, including unknown fields; projection has documented units, null for unavailable data, per-signal times and age. An unregistered/no-data vehicle returns the contract's explicit result. Repeated reads must not generate Smartcar reads.
5. Disable notifications long enough to cross the configured freshness threshold; verify original timestamps and stale indicators, and simulate provider failure to verify cached data remains accessible with the last failure. Restart the service and verify connection, registrations, cached notification, freshness settings and app-token validity survive. Confirm UI and CLI operations produce equivalent state for every supported operation except initiating Connect, and that eligible startup refreshes run only once per restart.
6. Revoke the token via UI or CLI; subsequent reads with it, missing token and invalid token must return 401. Attempt all UI administrative routes without a UI session and using only the app token; they must deny access. Unregister the vehicle and confirm client reads return 404 even if a notification or startup refresh was in flight. Verify cached data and stored webhook payloads are deleted while deduplication markers remain. Simulate deletion failure after the durable unregistered/pending transition: confirm the vehicle stays unregistered, the failure is reported, and re-registration is blocked. Verify cleanup retries at restart and through `POST /ui/vehicles/cleanup` and `smartcar-broker vehicles cleanup VEHICLE_ID`; confirm each outcome is reported and no retry fetches Smartcar data or re-registers the vehicle. Also verify failure to persist the initial unregistered/pending transition is reported as unregister failure rather than false success.
7. From outside the configured private network verify API, UI and callback are unreachable; from Smartcar verify public webhook is reachable. Time at least 100 cached reads and accepted deliveries in the target environment: at least 95% of reads <1 second, and 95% of valid accepted deliveries visible in <5 seconds. Independently measure an unassisted simulator onboarding and cached retrieval under 10 minutes.

See [HTTP contract](contracts/openapi.yaml) for response shapes and [data model](data-model.md) for timestamp, ordering, and retention semantics. Never publish actual secrets or vehicle payloads in test logs.

The unregister acceptance above verifies logical cleanup in the active broker store only. Backup expiration/deletion and physical sanitization of SQLite/WAL remnants or storage media are not specified by this feature and are not proven by these tests. Do not claim that older backups or physically recoverable storage have been erased; define a separate backup-retention/restore policy before making such a guarantee.

## Automated validation results

On Linux with Go 1.26.8, `go test ./...`, `go test -race ./...`, the separate
contract and integration suites, and `openapi-spec-validator` all passed.
The checks used the local toolchain and dependency cache with `GOPROXY=off`.
An earlier environment lacked C development headers and the OpenAPI validator;
these were available for the passing run. As noted in [research.md](research.md),
use a patched Go toolchain for deployment.

## Acceptance results

The in-process fake-provider scenario passed Connect, vehicle registration,
signed webhook verification and delivery, settings persistence, restart,
startup refresh, cached reads, token revocation and unregister isolation.
Other integration tests cover listener boundaries, failure retention and
in-flight unregister behavior. In one run of 100 accepted deliveries and cached
reads, read p95 was 186.967 microseconds and delivery-to-visible p95 was
666.154 microseconds.

These in-process results do not establish target-deployment performance or
replace simulator onboarding, local/graphical/SSH CLI access checks and
deployed network checks. Provider
credential paths were not fully configured and the session had no interactive
terminal. Those live checks and measurements remain outstanding.
