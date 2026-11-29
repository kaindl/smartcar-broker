# CLI and Deployment Configuration Contract

See [quickstart](../quickstart.md) for validation status and [data model](../data-model.md) for lifecycle.

## Command grammar

```text
smartcar-broker [--config PATH | --config=PATH] --help
smartcar-broker [--config PATH | --config=PATH] serve
smartcar-broker [--config PATH | --config=PATH] status
smartcar-broker [--config PATH | --config=PATH] operator init
smartcar-broker [--config PATH | --config=PATH] vehicles {list|register ID|unregister ID|cleanup ID}
smartcar-broker [--config PATH | --config=PATH] tokens {list|create --label LABEL|revoke ID}
smartcar-broker [--config PATH | --config=PATH] settings set --freshness SECONDS
```

The global option appears **only before the command**, at most once. `PATH` is non-empty; for the separated form a following option is not a path. Missing, empty, repeated or misplaced `--config` is an argument error. `--help` prints usage to standard output and exits successfully without loading a config or connecting. Existing command-specific grammar otherwise stays unchanged. `connect` remains an unsupported UI-only diagnostic and does not load a config or connect. Invalid commands and argument errors fail before loading/connecting; valid socket commands and `serve` load exactly the selected path. With no option the path is `/etc/smartcar-broker/config.yaml`. Relative selected paths resolve against the invoking process's working directory. Failure never tries another file or environment.

## YAML schema

One non-empty YAML mapping, up to 1,048,576 bytes inclusive, with exactly one document; `{}` is structurally valid but not a complete service config. All keys below are case-sensitive. Unknown and duplicate keys anywhere, null, anchors, aliases, merge keys, explicit tags, non-string mapping keys, and additional documents are errors. Comments and normal block/flow mappings and sequences are allowed. Strings must be YAML strings (quote values resembling other scalar types); booleans are unquoted lowercase `true` or `false`, and integers are unquoted non-negative base-10 digits only. No implicit coercion, integer overflow, environment interpolation, substitutions or content logging. Optional means omitted; a supplied null or wrong type is never treated as omitted.

| Field | Type | Service requirements / default |
|---|---|---|
| `webhook.addresses` | sequence of strings | Optional; omitted or empty means `0.0.0.0` and `::`. |
| `webhook.port` | integer | Required, 1–65535. |
| `webhook.tls_cert_file`, `webhook.tls_key_file` | strings | Both non-empty together, or omitted; mutually exclusive with trusted terminator. |
| `webhook.trusted_terminator` | boolean | Optional, default `false`; must be true if cert/key absent. |
| `api.addresses` | sequence of strings | Required, non-empty, explicit non-wildcard IP addresses. |
| `api.port` | integer | Required, 1–65535. |
| `api.tls_cert_file`, `api.tls_key_file` | strings | Same rules as webhook. |
| `api.trusted_terminator` | boolean | Same rules as webhook. |
| `database.path` | string | Required, non-empty. |
| `operator.socket_path` | string | Optional, default `/run/smartcar-broker/operator.sock`; supplied value must be non-empty, contain no NUL and resolve as a pathname whose absolute form is shorter than 108 bytes. |
| `operator.group_id` | integer | Optional, non-negative and representable as Go `int`; defaults to daemon process group ID. |
| `logging.verbose` | boolean | Optional, default `false`; enables sanitized debug diagnostics to standard error. |
| `provider.credentials_file` | string | Required absolute path to protected credentials YAML file. |
| `provider.redirect_uri` | string | Required absolute HTTPS URI with host, exact path `/ui/connect/callback`, no query, userinfo, opaque component or fragment. |

All section values must be mappings. For both listeners reject invalid IPs, multicast addresses, IPv4-mapped IPv6 and duplicate normalized IPs; the API additionally rejects unspecified addresses. The daemon retains existing cert/key file, address bind, redirect reference, socket directory and credential validation. Relative database, socket and TLS file paths retain existing working-directory interpretation; absolute paths are recommended. For a service socket, existing parent-symlink resolution and resulting pathname length, protected-directory and no-overwrite checks also apply. No ownership/mode validation of the YAML file itself is permitted.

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
  credentials_file: /etc/smartcar-broker/secrets/credentials.yaml
  redirect_uri: https://broker.example.net/ui/connect/callback
logging:
  verbose: false
```

These are illustrative paths and an example hostname, not secrets. Keep actual
credentials only in the protected credentials file, not the deployment YAML.
That file is a single mapping of `application_id`, `client_secret`, and
`management_token`, all required non-empty single-line strings of at most 4096
bytes. It is at most 32 KiB; unknown or duplicate keys, additional documents,
anchors, aliases, and explicit tags are rejected. The file must be a
broker-owned regular file with no group/other access and must not be a symlink.

## Shared versus invocation-specific validation

Both modes reject unreadable, missing, empty, oversized, malformed or structurally invalid deployment files, invalid field types and any unknown/duplicate field anywhere. A socket command also validates its socket path, then connects with existing kernel-credential authorization. It does **not** validate presence or semantic correctness of service-only values, nor open/stat provider credentials, TLS files or DB; e.g. a typed but nonexistent provider path or out-of-range listener port does not block a CLI invocation. A service validates every service requirement, verifies the protected credentials file, opens the selected DB and binds all configured listeners before serving. No legacy application environment value supplies or changes any setting, including omitted ones.

## Failure and confidentiality contract

Use nonzero exit on argument, config, resource, validation or connection failure; no fallback or partial serving. Errors identify the selected configuration file and a trusted known field path or error category, optionally line/column. Unknown keys and invalid YAML may contain secrets: do not reproduce arbitrary keys, scalar values, source snippets, underlying YAML decoder text or raw OS/parser messages that can echo untrusted input. Sanitize redirect/other validator errors and avoid content from credential files in all output and logs. Existing successful command output, including intentionally displayed newly created operator token secrets, is unchanged.

Verbose diagnostics begin only after successful configuration loading. They
report startup and shutdown stages, CLI operation stages, HTTP interface and
response status, and sanitized Smartcar authentication and connection
verification failures, without request data, credentials, or configuration
values.

## Contract-first test inventory

Before implementation, add compiling black-box tests for: both option forms/default/position/errors; default and custom socket with conflicting legacy environment; selected missing/malformed file and no fallback; empty file, `{}`, multiple documents, duplicate/unknown fields at all depths, types, nulls, aliases/merge/tags, scalar forms and size limit; service required fields, listener/TLS/redirect validation and defaults; CLI accepting structurally valid service omissions and inaccessible credential paths; protected file failures and redacted diagnostics; readable config regardless of owner/mode; and no application environment supplementation. Prove an intended red result against the unchanged binary before implementation. Add integration tests for all listener paths, all legacy settings, secret access, DB restart/threshold persistence and authorized non-default socket; see [plan](../plan.md).
