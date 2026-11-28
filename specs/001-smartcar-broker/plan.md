# Implementation Plan: Smartcar Broker

**Branch**: `001-smartcar-broker` | **Date**: 2026-11-28 | **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `specs/001-smartcar-broker/spec.md`

The setup script and checked-out Git branch are both `001-smartcar-broker`.

## Summary

Build a single-host Go service and local CLI, using server-rendered HTML forms rather than a separate JavaScript frontend. Accept signed public Smartcar webhooks, persist raw notifications, and serve private token-authenticated raw and evcc-oriented cached reads. Provide private, simply authorized operator pages and an administrative CLI authorized by administrator-designated OS users/groups. Operators can run the CLI on the broker host from local TTYs, graphical terminals, or SSH sessions; direct local Unix-socket clients use the same OS authorization. SSH socket-forwarding policy, deliberate relaying by an authorized shell user, and unrestricted root are outside the broker boundary. Unregister durably hides a vehicle before cleanup, deletes active cached data and stored webhook payloads while retaining deduplication IDs, and leaves failed cleanup pending, reported, and non-reregisterable until retried at startup or through UI/CLI. A one-time initialization after broker startup may fetch initial data for registered vehicles with no cache, or refresh vehicles whose cached data is older than the configurable freshness threshold (default 5 minutes); there is no polling while the broker remains running. Smartcar authorization starts only in the WebUI.

## Technical Context

**Language/Version**: Go 1.26.0 or newer (the selected dependencies require 1.26.0); deploy with a currently patched toolchain. One implementation language. HTML templates, SQL migrations, and OpenAPI YAML are declarative formats, not separate application-language stacks.

**Primary Dependencies**: Go standard library (`net/http`, `html/template`, `crypto`, `database/sql`, `testing`); approved `modernc.org/sqlite v1.63.0` (pure-Go SQLite driver) and `golang.org/x/crypto v0.59.0` (Argon2id password hashing). Use Smartcar REST directly. No JavaScript frontend, SDK, ORM, or web framework required.

**Storage**: SQLite, local durable volume, transactional migrations; restricted permissions for database, WAL and credential files. Single broker process/instance. Unregister semantics cover logical deletion from active records; backup retention and physical erasure are not specified or guaranteed.

**Testing**: Go unit, contract and integration tests (`go test ./...`); OpenAPI validation; browser/manual simulated Smartcar flow, network isolation, restart and controlled-clock startup-freshness tests. Contract tests precede implementations and must first fail as required by the constitution.

**Target Platform**: Linux single host. CLI and local-socket operations are authorized by configured OS users/groups, not by requiring a physical local console. The webhook defaults to all interfaces across available IPv4/IPv6 families; the private listener requires explicit private addresses. Each interface independently configures multiple addresses, port and TLS certificate; failure to bind any configured address fails startup. HTTPS terminates at the broker or an explicitly configured trusted terminator. The deployer enforces firewall/routing boundaries; SSH socket-forwarding policy is outside the broker boundary. Do not trust forwarded HTTP headers from untrusted peers.

**Project Type**: Reusable Go packages plus one daemon/CLI executable.

**Performance Goals**: SC-001 95% cached reads <1 s; SC-002 95% valid accepted events visible <5 s; SC-003 vehicle-data polling only during one-time startup initialization for registered vehicles with no cache or cached data older than the threshold; SC-004/008 100% authentication rejection; SC-005 operator setup <10 min; SC-006/007 payload preservation and UI/CLI parity; SC-009 listener and private-boundary conformance. CLI acceptance covers authorized SSH-hosted CLI execution.

**Constraints**: Public webhook only; no public client API, UI, or callback; API reads never call Smartcar; no CLI authorization initiation; no user accounts or roles; no invented telemetry; persistence across restarts; safe behavior on storage failure; one operator-managed provider connection.

**Scale/Scope**: One installation and connection with multiple managed vehicles, not a distributed/HA system.

## Constitution Check

| Principle | Pre-research gate | Post-design gate |
|---|---|---|
| I FOSS only | PASS: candidate licenses and distribution compatibility reviewed before adoption. | PASS: pinned SQLite and x/crypto versions and transitive notices are documented in [research.md](research.md); ship applicable notices. |
| II Library first | PASS: reusable capabilities separated from orchestration. | PASS by design: independently test domain, provider and storage interfaces. |
| III Contract-first TDD | PASS: contract tests planned first. | PASS by design: demonstrate expected failure before implementation, then rerun; not yet executed. |
| IV Simplicity | PASS: direct standard-library framework use. | PASS by design: one process, SQLite, standard HTTP and templates. |
| V OpenAPI REST | PASS: REST contract planned. | PASS by design: [OpenAPI](contracts/openapi.yaml) covers HTTP surfaces; synchronize tests and changes. |
| VI Deliberate dependencies | PASS: exact versions, necessity, alternatives, maintenance, security posture and license review recorded before adoption. | PASS for the approved exact versions; rerun the documented full-application vulnerability check with a patched toolchain before release and re-review on upgrades. |
| VII Validated boundaries | PASS: positive/negative boundary tests planned. | PASS by design: validate provider and local inputs and outputs, including raw signatures, typed provider results and generated API responses. |

**Gate result:** No constitutional violations or unresolved requirements that block Phase 1 design. The two exact dependencies are approved by the evidence in [research.md](research.md); do not generalize this approval to upgrades or additional dependencies. The design has no periodic vehicle-data polling or read-triggered refresh; operator-initiated connection and vehicle-discovery metadata requests are not telemetry polling. Contract-first tests and release-time vulnerability checks remain implementation/release verification obligations. The spec does not define backup retention/deletion or physical sanitization after unregister: this plan guarantees logical deletion only in the active store and explicitly makes no claim about historical backups, SQLite/WAL remnants, or storage-media erasure. Decide those operational policies separately before promising broader erasure.

**SSH socket-forwarding boundary:** The daemon cannot reliably distinguish a direct local Unix-socket client from OpenSSH StreamLocal forwarding using `SO_PEERCRED`; both connections are local AF_UNIX connections and may carry the same authorized UID/GID. SSH socket-forwarding policy is outside the broker's security boundary. Unix socket ownership/mode plus peer UID/GID authorize both CLI and other local software equally. No daemon check should claim to prove remote origin. Deliberate user-created relays by authorized shell users and host root are also out of scope. See [research.md](research.md), [operator contract](contracts/operator.md), and [quickstart](quickstart.md).

**Phase boundary:** This workflow ends at Phase 1. The existing [tasks.md](tasks.md) still contains a physical-console-only CLI task and must be regenerated or reconciled against this plan and the updated specification before further implementation work.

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

Existing implementation is present in the repository and licensed under GPL-3.0-or-later. This plan workflow changes design artifacts only; it does not modify application implementation.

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

**Structure Decision**: Keep the established Go package layout and independently testable interfaces at actual integration boundaries; avoid speculative wrappers. `internal` limits reuse to this module; graduate stable packages to `pkg/` only if a real external consumer needs them. Existing Linux operator authorization currently assumes physical local-console access and rejects SSH; that implementation conflicts with the updated requirements. The subsequent implementation work must replace that assumption with OS-user/group socket authorization, while preserving direct authorized local socket use. No application source changes are made in this planning workflow. [Research](research.md), [data model](data-model.md), [HTTP contract](contracts/openapi.yaml), [operator contract](contracts/operator.md), and [quickstart](quickstart.md) define the Phase 0–1 design; tasks and implementation are outside this workflow.

## Complexity Tracking

No constitutional violations proposed.
