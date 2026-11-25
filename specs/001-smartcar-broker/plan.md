# Implementation Plan: Smartcar Broker

**Branch**: `master` (actual checkout; feature identifier `001-smartcar-broker`) | **Date**: 2026-11-25 | **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `specs/001-smartcar-broker/spec.md`

The setup script reports `001-smartcar-broker` as the feature identifier; the actual checked-out Git branch is `master`.

## Summary

Build a single-host Go service and local CLI, using server-rendered HTML forms rather than a separate JavaScript frontend. Accept signed public Smartcar webhooks, persist raw notifications, and serve private token-authenticated raw and evcc-oriented cached reads. Provide private, simply authorized operator pages and a local-console-only administrative CLI. A one-time initialization after broker startup may fetch initial data for registered vehicles with no cache, or refresh vehicles whose cached data is older than the configurable freshness threshold (default 5 minutes); there is no polling while the broker remains running. Smartcar authorization starts only in the WebUI.

## Technical Context

**Language/Version**: Go 1.25 or newer supported stable Go; one implementation language. HTML templates, SQL migrations, and OpenAPI YAML are declarative formats, not separate application-language stacks.

**Primary Dependencies**: Go standard library (`net/http`, `html/template`, `crypto`, `database/sql`, `testing`); `modernc.org/sqlite` (pure-Go SQLite driver) and `golang.org/x/crypto` (Argon2id password hashing), subject to license, maintenance and security review before adoption. Use Smartcar REST directly. No JavaScript frontend, SDK, ORM, or web framework required.

**Storage**: SQLite, local durable volume, transactional migrations; restricted permissions for database, WAL and credential files. Single broker process/instance.

**Testing**: Go unit, contract and integration tests (`go test ./...`); OpenAPI validation; browser/manual simulated Smartcar flow, network isolation, restart and controlled-clock startup-freshness tests. Contract tests precede implementations and must first fail as required by the constitution.

**Target Platform**: Linux single host, with physical local console; private network browser and API clients. The webhook defaults to all interfaces across available IPv4/IPv6 families; the private listener requires explicit private addresses. Each interface independently configures multiple addresses, port and TLS certificate; failure to bind any configured address fails startup. HTTPS terminates at the broker or an explicitly configured trusted terminator. The deployer enforces firewall/routing boundaries; no trust in forwarded headers from untrusted peers.

**Project Type**: Reusable Go packages plus one daemon/CLI executable.

**Performance Goals**: SC-001 95% cached reads <1 s; SC-002 95% valid accepted events visible <5 s; SC-003 vehicle-data polling only during one-time startup initialization for registered vehicles with no cache or cached data older than the threshold; SC-004/008 100% authentication rejection; SC-005 operator setup <10 min; SC-006/007 payload preservation and UI/CLI parity; SC-009 listener and private-boundary conformance.

**Constraints**: Public webhook only; no public client API, UI, or callback; API reads never call Smartcar; no CLI authorization initiation; no user accounts or roles; no invented telemetry; persistence across restarts; safe behavior on storage failure; one operator-managed provider connection.

**Scale/Scope**: One installation and connection with multiple managed vehicles, not a distributed/HA system.

## Constitution Check

| Principle | Pre-research gate | Post-design gate |
|---|---|---|
| I FOSS only | PASS for research: candidates only, no adoption. | CONDITIONAL: candidate licenses identified; distribution model and compatibility with the project's GPL-3.0-or-later license, including transitive dependencies, must be confirmed before adoption. |
| II Library first | PASS: reusable capabilities separated from orchestration. | PASS by design: independently test domain, provider and storage interfaces. |
| III Contract-first TDD | PASS: contract tests planned first. | PASS by design: demonstrate expected failure before implementation, then rerun; not yet executed. |
| IV Simplicity | PASS: direct standard-library framework use. | PASS by design: one process, SQLite, standard HTTP and templates. |
| V OpenAPI REST | PASS: REST contract planned. | PASS by design: [OpenAPI](contracts/openapi.yaml) covers HTTP surfaces; synchronize tests and changes. |
| VI Deliberate dependencies | PASS for research: minimal candidates, no adoption. | CONDITIONAL: record version-specific necessity, alternatives, maintenance, security and license review before adding each dependency. |
| VII Validated boundaries | PASS: positive/negative boundary tests planned. | PASS by design: validate provider and local inputs and outputs, including raw signatures, typed provider results and generated API responses. |

**Gate result:** No approved exceptions or adopted dependencies. Planning may proceed without adopting a library, but dependency adoption is **blocked**, not approved, until the two conditional gates are satisfied. The design has no periodic vehicle-data polling or read-triggered refresh; operator-initiated connection and vehicle-discovery metadata requests are not telemetry polling. Tests and constitutional compliance have not yet been demonstrated by an implementation.

## Project Structure

### Documentation (this feature)

```text
specs/001-smartcar-broker/
├── spec.md
├── plan.md
├── research.md
├── data-model.md
├── quickstart.md
└── contracts/
    ├── openapi.yaml
    └── operator.md
```

### Source Code (repository root)

Existing repository contains the specification and Spec Kit scaffolding, licensed under GPL-3.0-or-later, but no application implementation or dependency manifest.

```text
cmd/smartcar-broker/       # daemon and local CLI composition
internal/
  broker/                  # reusable domain operations, validation, invariants
  smartcar/                # provider protocol adapter
  storage/                 # transactional SQLite, migrations
  ingress/                 # webhook listener and verification
  clientapi/               # private read API
  operator/                # private HTML and console IPC adapters
  startup/                 # one-time freshness-based initialization
  web/templates/           # server-rendered HTML templates
tests/
  contract/ integration/   # black-box contract and system tests
specs/001-smartcar-broker/ # design artifacts
```

**Structure Decision**: Reusable packages expose independently testable interfaces where required by actual integration boundaries; avoid speculative wrappers. `internal` limits reuse to this module; graduate stable packages to `pkg/` only if a real external consumer needs them. No source tree is created by planning. [Research](research.md), [data model](data-model.md), [HTTP contract](contracts/openapi.yaml), [operator contract](contracts/operator.md), and [quickstart](quickstart.md) define the Phase 0–1 design; tasks and implementation are outside this workflow.

## Complexity Tracking

No constitutional violations proposed.
