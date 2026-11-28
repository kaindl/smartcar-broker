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

> **Configuration migration:** Daemon and local commands now read YAML rather
> than `SMARTCAR_BROKER_*` environment variables. Migration validation remains
> in progress; isolated daemon tests cover all conflicting legacy environment
> variables, database state across process restarts, CLI selection and safe
> failure cases. The expanded contract suite also rejects the pre-migration
> executable. Listener, database, operator and provider YAML field mappings
> are covered. The Go tests, race tests, build and vulnerability scan pass with
> Go 1.26.11. Default-path startup still needs an isolated environment; the
> available namespace sandbox could not be created. See the
> [validation quickstart](specs/002-deployment-config/quickstart.md)
> and [task breakdown](specs/002-deployment-config/tasks.md) for remaining checks.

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

- Linux host and Go 1.26.11 or newer with current security fixes for deployment.
  The local Go 1.26.8 toolchain has known reachable standard-library
  vulnerabilities; see the [dependency review](specs/002-deployment-config/research.md).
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
The YAML parser is a direct dependency with MIT and Apache-2.0 components;
see the [dependency review](specs/002-deployment-config/research.md) for
redistribution notices.

## Configure and run

The service reads one YAML configuration file. Both listeners
require a port. If no webhook address is given, it binds `0.0.0.0` and `::`.
The API requires one or more explicit, non-wildcard IP addresses on the private
network. The service fails startup if any configured address cannot be bound.

Each listener must use either its own certificate/key pair or an explicitly
trusted HTTPS terminator:

| Purpose | YAML settings |
|---|---|
| Webhook listener | `webhook.port` and optional `webhook.addresses`; TLS settings below |
| Private API/UI listener | `api.port` and `api.addresses`; TLS settings below |
| Persistent database | `database.path` (required path) |
| Local operator socket | `operator.socket_path` (optional; defaults to `/run/smartcar-broker/operator.sock`) and `operator.group_id` (optional numeric group ID; defaults to the process group) |
| Smartcar provider | `provider.application_id_file`, `provider.client_secret_file`, and `provider.management_token_file` (required absolute paths to protected files) |
| Smartcar Connect callback | `provider.redirect_uri` (required registered HTTPS URL with path `/ui/connect/callback` and no query or fragment) |

Secret files must be regular files owned by the broker user, inaccessible to
group and other users, not symbolic links, and contain one non-empty line of at
most 4096 bytes. Do not put provider secrets in YAML, source control,
command-line arguments, or logs. Configure the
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

Example `/etc/smartcar-broker/config.yaml` (replace paths, addresses, ports,
group ID, and hostname with deployment values):

```yaml
webhook:
  port: 8443
  tls_cert_file: /etc/smartcar-broker/tls/webhook.crt
  tls_key_file: /etc/smartcar-broker/tls/webhook.key
api:
  addresses: ["192.168.10.20"]
  port: 8444
  tls_cert_file: /etc/smartcar-broker/tls/api.crt
  tls_key_file: /etc/smartcar-broker/tls/api.key
database:
  path: /var/lib/smartcar-broker/broker.db
operator:
  socket_path: /run/smartcar-broker/operator.sock
  group_id: 2001
provider:
  application_id_file: /etc/smartcar-broker/secrets/application-id
  client_secret_file: /etc/smartcar-broker/secrets/client-secret
  management_token_file: /etc/smartcar-broker/secrets/management-token
  redirect_uri: https://broker.example.net/ui/connect/callback
```

```sh
./bin/smartcar-broker serve
# Or select another file, before the command:
./bin/smartcar-broker --config /path/to/config.yaml serve
```

For TLS termination at a trusted reverse proxy, omit the corresponding
certificate/key pair and set that interface's `trusted_terminator: true`
instead. Restrict direct access to the broker's plaintext listener so only the
trusted terminator can reach it. This option configures the broker's trust
assumption; it does not configure or authenticate the proxy.

The YAML file is limited to 1 MiB and one document; unknown or duplicate keys,
nulls, aliases, anchors and explicit tags are rejected. Administrators must
protect the file and its directory; the application does not enforce its owner
or permissions. Read access is still enforced by the operating system. Keep
credentials in the separate protected files.
Configuration failures identify the selected file and an error category without
printing file contents or credential values; invalid structure is rejected
before the service opens the database or the CLI connects to its socket.

To migrate, copy the existing environment settings into their corresponding
YAML fields above (the [migration mapping](specs/002-deployment-config/research.md#repository-evidence-and-deployment-inventory)
lists every legacy variable), keep the same database and credential paths, and
remove the old service environment settings. The broker does not use them as
overrides or fallbacks. Existing database-managed settings and records remain
in SQLite.
Existing connection records keep their stored credential references and
redirect; a new Connect flow uses the configured references and callback.
Use the same file with the daemon and CLI; relative paths resolve from the
process working directory. See the [deployment contract](specs/002-deployment-config/contracts/deployment-config.md)
for the complete schema and the [validation quickstart](specs/002-deployment-config/quickstart.md)
for acceptance scenarios.

## Initialize and use the operator UI

1. Start the broker with the configuration above.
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
group. They read the default configuration file; prefix each command with
`--config /path/to/config.yaml` to select another file and its socket.
The option must appear once at most, before the command; `--config=PATH` is
also accepted.
The CLI validates the entire YAML structure but only the socket's semantics;
it does not open provider credential files, TLS files or the database.
Socket authorization still uses the connecting process's kernel-provided user
and group credentials, including for CLI commands run over SSH; unauthorized
peers are rejected before requests are read.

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
