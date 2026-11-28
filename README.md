# Smartcar Broker

Smartcar Broker is a Linux service between Smartcar and private-network
consumers such as [evcc](https://evcc.io/). It accepts Smartcar webhooks,
persists vehicle observations locally, and serves cached data to authorized
clients. Its public webhook listener is separate from the private client API
and operator UI.

> **Project status:** The broker and its automated contract/integration tests
> are implemented, including operator and vehicle-cleanup workflows. Live
> Smartcar simulator onboarding, deployment-network isolation, and target
> environment acceptance are still outstanding. Treat the project as under
> active validation, not as production-certified software.

> **Configuration migration planned:** The
> [deployment configuration specification](specs/002-deployment-config/spec.md)
> describes a future YAML config file and removal of environment-based broker
> settings. It is not implemented yet; use the environment-variable setup below
> for the current version. Administrators will be responsible for protecting
> the YAML file; the planned application does not enforce its ownership or
> permissions. Separate provider credential-file checks remain required.
> The proposed implementation and validation approach is documented in the
> [deployment configuration plan](specs/002-deployment-config/plan.md). The
> [implementation task breakdown](specs/002-deployment-config/tasks.md) is a
> planning artifact only; it does not mean the migration is implemented.
> **Implementation status:** Work is in progress. T001's exact-version
> `go.yaml.in/yaml/v3` v3.0.6 review approved conditional adoption; the
> initial black-box contract tests demonstrated the expected failure against
> the environment-based implementation. The reviewed YAML parser dependency
> and a strict shared loader and validation have been added; runtime
> configuration has not yet changed.

## Features

- Accepts and validates Smartcar webhook notifications and stores the original
  payload for raw reads.
- Serves a raw representation and an evcc-oriented projection of charge level,
  range, charging state, and charge limit when available.
- Uses app tokens for client API reads. Tokens can be created and revoked in
  the UI or CLI; a new token secret is displayed only once.
- Provides a private, operator-authorized web UI for Smartcar Connect, vehicle
  registration, token administration, and settings.
- Provides a Linux CLI for operator tasks. Only Smartcar Connect is UI-only.
  CLI and direct local socket access use the same OS user/group authorization;
  local TTY, graphical terminal, and SSH terminal sessions are supported.
- Performs one-time Smartcar data initialization after startup: it fetches
  initial data for registered vehicles without cached observations and refreshes
  cached observations older than the configured threshold (5 minutes by
  default). It does not poll periodically while running, and API reads never
  trigger provider requests.
- Persists connection, registrations, tokens, cached data, and settings across
  restarts.
- Unregisters vehicles from active reads, deletes cached state and stored
  webhook payloads while retaining deduplication IDs, and retries failed cleanup
  at startup or when requested from the UI or CLI.
- Configures public webhook and private API listeners independently, including
  IPv4/IPv6 addresses, ports, and TLS certificates.

## Requirements

- Linux host and Go 1.26 or newer. Use a patched Go toolchain for deployment.
- A Smartcar application configured with the required permissions, signals,
  webhook subscription, public HTTPS webhook URL, and private HTTPS Connect
  redirect URI.
- Persistent writable storage for the SQLite database.
- An OS user that runs the broker and an administrator-designated operator
  group (if operators other than that user need local CLI/socket access).
- Firewall/routing rules that keep the API and UI within the private-network
  boundary. Authentication does not replace network isolation.

## Build

From the repository root:

```sh
mkdir -p bin
go build -o ./bin/smartcar-broker ./cmd/smartcar-broker
```

The binary provides the daemon and local CLI. The service is started with
`serve`; operator commands connect to its local Unix socket.

## Configure and run

The service reads configuration from environment variables. Both listeners
require a port. If no webhook address is given, it binds `0.0.0.0` and `::`.
The API requires one or more explicit, non-wildcard IP addresses on the private
network. The service fails startup if any configured address cannot be bound.

Each listener must use either its own certificate/key pair or an explicitly
trusted HTTPS terminator:

| Purpose | Environment variables |
|---|---|
| Webhook listener | `SMARTCAR_BROKER_WEBHOOK_PORT` (required), `SMARTCAR_BROKER_WEBHOOK_ADDRESSES` (optional; comma-separated), and either `SMARTCAR_BROKER_WEBHOOK_TLS_CERT` plus `SMARTCAR_BROKER_WEBHOOK_TLS_KEY` or `SMARTCAR_BROKER_WEBHOOK_TRUSTED_TERMINATOR=true` |
| Private API/UI listener | `SMARTCAR_BROKER_API_PORT` and `SMARTCAR_BROKER_API_ADDRESSES` (both required), and either `SMARTCAR_BROKER_API_TLS_CERT` plus `SMARTCAR_BROKER_API_TLS_KEY` or `SMARTCAR_BROKER_API_TRUSTED_TERMINATOR=true` |
| Persistent database | `SMARTCAR_BROKER_DATABASE` (required path) |
| Local operator socket | `SMARTCAR_BROKER_SOCKET` (optional; defaults to `/run/smartcar-broker/operator.sock`) and `SMARTCAR_BROKER_OPERATOR_GROUP_ID` (optional numeric group ID) |
| Smartcar provider | `SMARTCAR_BROKER_APPLICATION_ID_FILE`, `SMARTCAR_BROKER_CLIENT_SECRET_FILE`, and `SMARTCAR_BROKER_MANAGEMENT_TOKEN_FILE` (required absolute paths to protected files) |
| Smartcar Connect callback | `SMARTCAR_BROKER_REDIRECT_URI` (required registered HTTPS URL ending in `/ui/connect/callback`) |

Secret files must be regular files owned by the broker user, inaccessible to
group and other users, and contain a single-line value. Do not put provider
secrets in source control, command-line arguments, or logs. Configure the
Smartcar dashboard to deliver callbacks to the public
`https://<public-host>/webhooks/smartcar` URL.

The socket parent directory must already exist, must not be group/world
writable, and must be searchable by designated operators. The socket is owned
by the broker user and configured group with mode `0660`. Ensure the broker
process uses the intended group ID and that authorized operators are members of
that group. Create the database directory and socket parent directory before
starting the service, and grant the broker user the necessary access. The
broker trusts kernel-provided Unix-socket credentials; SSH socket-forwarding
policy is outside its security boundary.

Example environment (replace paths, addresses, ports, group ID, and hostnames
with deployment values):

```sh
export SMARTCAR_BROKER_WEBHOOK_PORT=8443
export SMARTCAR_BROKER_WEBHOOK_TLS_CERT=/etc/smartcar-broker/tls/webhook.crt
export SMARTCAR_BROKER_WEBHOOK_TLS_KEY=/etc/smartcar-broker/tls/webhook.key

export SMARTCAR_BROKER_API_ADDRESSES=192.168.10.20
export SMARTCAR_BROKER_API_PORT=8444
export SMARTCAR_BROKER_API_TLS_CERT=/etc/smartcar-broker/tls/api.crt
export SMARTCAR_BROKER_API_TLS_KEY=/etc/smartcar-broker/tls/api.key

export SMARTCAR_BROKER_DATABASE=/var/lib/smartcar-broker/broker.db
export SMARTCAR_BROKER_SOCKET=/run/smartcar-broker/operator.sock
export SMARTCAR_BROKER_OPERATOR_GROUP_ID=2001
export SMARTCAR_BROKER_APPLICATION_ID_FILE=/etc/smartcar-broker/secrets/application-id
export SMARTCAR_BROKER_CLIENT_SECRET_FILE=/etc/smartcar-broker/secrets/client-secret
export SMARTCAR_BROKER_MANAGEMENT_TOKEN_FILE=/etc/smartcar-broker/secrets/management-token
export SMARTCAR_BROKER_REDIRECT_URI=https://broker.example.net/ui/connect/callback

./bin/smartcar-broker serve
```

For TLS termination at a trusted reverse proxy, omit the corresponding
certificate/key pair and set that interface's `*_TRUSTED_TERMINATOR=true`
instead. Restrict direct access to the broker's plaintext listener so only the
trusted terminator can reach it. This option configures the broker's trust
assumption; it does not configure or authenticate the proxy.

See the [validation quickstart](specs/001-smartcar-broker/quickstart.md) for
provider setup, listener checks, and acceptance scenarios.

## Initialize and use the operator UI

1. Start the broker with the environment above.
2. From an authorized interactive terminal on the broker host, initialize the
   web UI password. The password is entered twice without echo and is never
   passed as a command-line argument:

   ```sh
   ./bin/smartcar-broker operator init
   ```

3. Open `https://<private-host>:<api-port>/ui/login`, sign in, and use
   **Connect Smartcar** to complete the provider authorization in the browser.
   The browser must be able to reach the configured private callback URL.
4. Register the vehicles to manage. Create an app token for each client that
   needs API access, and save each displayed secret securely; it cannot be
   retrieved later.
5. Adjust the startup freshness threshold in the UI if needed. The default is
   300 seconds.

The operator password and client API app tokens are separate credentials. API
tokens do not grant access to the operator UI.

## CLI commands

Run these commands as the broker user or a member of its designated operator
group. Set `SMARTCAR_BROKER_SOCKET` in the CLI environment if the socket is not
at the default path.

```sh
./bin/smartcar-broker status
./bin/smartcar-broker vehicles list
./bin/smartcar-broker vehicles register VEHICLE_ID
./bin/smartcar-broker vehicles unregister VEHICLE_ID
./bin/smartcar-broker vehicles cleanup VEHICLE_ID
./bin/smartcar-broker tokens list
./bin/smartcar-broker tokens create --label evcc
./bin/smartcar-broker tokens revoke TOKEN_ID
./bin/smartcar-broker settings set --freshness 600
```

The CLI can initialize the operator password with `operator init`, but cannot
start Smartcar Connect; use the web UI for that flow. Vehicle cleanup retries
only deletion of already-unregistered vehicle data. It does not register
vehicles or request Smartcar telemetry.

## Client API

The client API is available only on the configured private listener. Supply an
active app token as a bearer token. Use a trusted CA certificate with `curl`
when the deployment uses a private certificate authority; do not disable TLS
verification.

```sh
curl --cacert /path/to/private-ca.pem \
  -H "Authorization: Bearer $SMARTCAR_APP_TOKEN" \
  https://192.168.10.20:8444/api/v1/vehicles

curl --cacert /path/to/private-ca.pem \
  -H "Authorization: Bearer $SMARTCAR_APP_TOKEN" \
  https://192.168.10.20:8444/api/v1/vehicles/VEHICLE_ID/raw

curl --cacert /path/to/private-ca.pem \
  -H "Authorization: Bearer $SMARTCAR_APP_TOKEN" \
  https://192.168.10.20:8444/api/v1/vehicles/VEHICLE_ID/evcc
```

The raw endpoint preserves the accepted notification payload and includes
broker metadata. The evcc endpoint exposes available charge level, range,
charging state, and charge limit signals with their observation metadata.
Missing or revoked tokens are rejected. Reads return cached data and never
poll Smartcar. See the [OpenAPI contract](specs/001-smartcar-broker/contracts/openapi.yaml)
for response schemas and error codes.

## Development and validation

The project constitution requires every project change to include an update to
this `README.md`, including changes to code, tests, specifications, contracts,
dependencies, tooling, and other documentation.

```sh
go test ./...
go test -race ./...
go test ./tests/contract/... ./tests/integration/...
```

The API contract can also be validated with an OpenAPI 3.0 validator, for
example:

```sh
openapi-spec-validator specs/001-smartcar-broker/contracts/openapi.yaml
```

Automated acceptance, including fake-provider flows, is covered by the Go test
suites. Live simulator onboarding, target-network isolation and performance,
and interactive acceptance remain unverified; see the status in the
[validation quickstart](specs/001-smartcar-broker/quickstart.md).

## License

Smartcar Broker is licensed under
[GNU GPL v3 or later](LICENSE.md) (`GPL-3.0-or-later`).
