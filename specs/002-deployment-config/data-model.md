# Data Model: Deployment Configuration

The [configuration contract](contracts/deployment-config.md) is authoritative for YAML shape and CLI syntax. This model describes relationships and lifecycle; it introduces no DB migration.

## Deployment configuration

One selected YAML mapping holds optional typed sections `webhook`, `api`, `database`, `operator`, `provider`, and `logging`. Selection is independent of contents; omitted sections are allowed by the common parser and validated according to invocation. The selected file must be readable, non-empty and valid; the application does not enforce its ownership or mode. An administrator protects the file and directory. No environment values are merged.

## Diagnostics

`logging.verbose` is an optional boolean, default `false`, enabling sanitized
debug messages on standard error after the configuration is loaded. It applies
to both the daemon and local CLI, without exposing request data or credentials.

## Listener

`webhook` and `api` each contain an address list, port, optional certificate and key file paths, and trusted-terminator boolean. The service validates port 1–65535; valid IPv4/IPv6 addresses, no duplicates, multicast or IPv4-mapped IPv6; the API requires explicit non-wildcard addresses. Omitted or empty webhook address list uses both `0.0.0.0` and `::`. Each listener requires either both cert/key paths or trusted terminator, never both. Runtime certificate loading and binding retain their existing checks. CLI only checks structure/types.

## Operator endpoint

`operator.socket_path` is an optional string, default `/run/smartcar-broker/operator.sock`; `operator.group_id` is an optional non-negative integer, default the service process group ID. Both modes validate the socket path as in the contract; the daemon separately retains existing protected parent directory, no-overwrite, ownership and socket mode rules. The CLI does not use group ID or inspect service-only resources.

## Database location and managed state

`database.path` is a required non-empty service path. Existing storage creates or opens a database following its present behavior; failures are errors, never a fallback to a different file or file-defined state. The startup freshness threshold, connections, registrations, tokens and observations remain managed in SQLite. Existing provider references and redirect stored in connection records remain governed by existing connection workflows, not overwritten merely by parsing config.

## Provider references

`provider.credentials_file` is a required absolute path to a separate protected YAML file containing `application_id`, `client_secret`, and `management_token`. The broker requires a broker-owned regular file, no group/other access, no symlink following, a maximum file size of 32 KiB, and non-empty single-line string values up to 4096 bytes. Existing connection records retain their original file references, which remain resolvable. `provider.redirect_uri` is a required service HTTPS URI with host, no userinfo, fragment or query, and exact path `/ui/connect/callback`. Failures are safe and prevent startup. The CLI never opens or stats the credentials file.

## Lifecycle and validation

1. Parse command and select default or explicit path.
2. Read at most 1 MiB and validate the single YAML document, keys, types and scalar grammar for every invocation.
3. CLI validates/resolves its socket and connects, or daemon validates all required settings, resolves protected secrets, opens existing storage, binds interfaces and socket, and serves.
4. Invalid input or resource access terminates the invocation without fallback, unintended connection, or traffic. Each next invocation rereads the file; there is no reload state.
