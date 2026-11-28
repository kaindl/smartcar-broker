# Validation Quickstart: Planned Deployment Configuration

This guide describes **future implementation validation**, not current behavior. Until implementation lands, use the root README's environment-based setup. Do not run these scenarios against a production installation or place real credentials in fixtures.

## Prerequisites

Linux, Go 1.26 or newer, repository checkout, an isolated temporary test directory, and permission to bind test ports. For a manual end-to-end run, prepare a protected socket parent, writable persistent SQLite directory, test TLS material or an isolated trusted terminator, and three separate broker-owned regular credential files with no group/other access containing single-line dummy values. Administer the config and its directory against unauthorized modification; the application must not enforce their owner/mode. Adapt the example in [the contract](contracts/deployment-config.md) to actual test paths, ports, addresses, group and callback.

## Mandatory tests-first gate

Before implementation, author compiling black-box tests of the new CLI/config contract against the existing binary. For example, give the new tests a `TestDeploymentConfigContract` prefix and run:

```sh
go test ./tests/contract -run TestDeploymentConfigContract -count=1 -v
```

The red gate was run before implementation with the command above. The tests
compiled and failed because both `--config` forms returned `invalid or
unsupported operator command`, and a missing selected file did not produce the
required file diagnostic. The nonzero result was expected; no implementation
or dependency change preceded it.

## Automated validation after implementation

```sh
go test ./tests/contract -run TestDeploymentConfigContract -count=1 -v
go test ./tests/contract/... ./tests/integration/...
go test ./...
go test -race ./...
go build -o ./bin/smartcar-broker ./cmd/smartcar-broker
govulncheck ./...
```

The first command must now pass; all other applicable suites must pass, and the dependency advisory review must have no unresolved applicable vulnerability. Install `govulncheck` separately if absent. Contract and integration coverage must include the complete inventory in [research.md](research.md), including each conflicting legacy variable and absent optional value.

## Isolated end-to-end scenarios

1. Prepare an administrator-protected test config based on the [example](contracts/deployment-config.md), with real local test paths. Start `./bin/smartcar-broker --config /absolute/test/config.yaml serve`; then, as an authorized operator, run `./bin/smartcar-broker --config /absolute/test/config.yaml status`. Expect the intended custom socket and successful status. Set conflicting legacy `SMARTCAR_BROKER_*` variables in both processes: they must not affect settings or fill omitted values. Also validate the default config path in an isolated host/container, without modifying a real `/etc`.
2. Change the selected path to a missing/unreadable file, malformed YAML, duplicate/unknown key, wrong type, alias or a second document. Both service and CLI must fail before serving or connecting, with no fallback and without echoing file content. Verify wrong owner/mode of an otherwise readable YAML file alone does not cause rejection.
3. Make service-only values absent or semantically invalid while leaving them structurally well-typed and using a valid socket. The CLI must still reach the service; it must not open or stat any credential path, even if inaccessible. A wrong type anywhere or invalid socket path must fail before connecting. For each of the three secret files independently, test missing, unreadable, non-regular, insecure or invalid contents: daemon startup must fail safely and no sentinel secret appears in output.
4. Check IPv4/IPv6, explicit API addresses, omitted webhook addresses, TLS pair versus terminator, invalid ports and bind failures. Start against an existing database with a non-default freshness threshold and representative state; restart and verify status and existing operator commands preserve and can change that threshold. An unopenable database must fail, not create fallback state.
5. Run a representative first-attempt operator migration exercise using only final implemented guidance; collect attempts and success rate to assess SC-005 (at least 90%). Live provider onboarding and network isolation require their own environment.

For detailed service-versus-CLI validation and secret rules, see the [contract](contracts/deployment-config.md) and [model](data-model.md).
