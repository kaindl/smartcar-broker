# Implementation Plan: Deployment Configuration File

**Branch**: `002-deployment-config` | **Date**: 2026-11-28 | **Spec**: [spec.md](spec.md)

**Input**: `specs/002-deployment-config/spec.md` and the project constitution, version 2.2.0.

## Summary

Replace application environment-based deployment settings with one selected, strictly validated YAML file for the daemon and socket-using CLI. Reuse existing listener, secret-file, socket, redirect and storage behavior; retain database-managed state. Parse shared structure once, then apply service-specific or CLI-specific semantic validation. The planned config interface and CLI grammar are in [contracts/deployment-config.md](contracts/deployment-config.md); the feature is not implemented by this planning change.

## Technical Context

**Language/Version**: Go 1.26.0 (`go.mod`).

**Primary Dependencies**: Existing `golang.org/x/crypto`, `golang.org/x/sys`, `modernc.org/sqlite`; propose `go.yaml.in/yaml/v3` v3.0.6 for YAML, subject to the pre-adoption security/license gate in [research.md](research.md). No dependency is added in this phase.

**Storage**: Operator-provided deployment YAML, one separately protected credentials YAML file, and existing SQLite database. Existing DB-managed settings/state stay in SQLite. (The original implementation plan used three credential files; these were subsequently consolidated.)

**Testing**: Go package tests plus `tests/contract` and `tests/integration`; contract-first red/green gate below, followed by `go test ./...` and `go test -race ./...`. Exercise a built binary for command and deployment contracts.

**Target Platform**: Linux service and local Unix-socket CLI.

**Project Type**: Go daemon and local CLI, with reusable internal configuration library.

**Performance Goals**: No new throughput target; load once per invocation and preserve existing listener/runtime behavior.

**Constraints**: Exactly one selected file; no application environment configuration; no config-file owner/mode enforcement; existing secret protection; no secret contents in diagnostics; strict bounded YAML; no live reload; no REST change.

**Scale/Scope**: One administrative deployment file and one local daemon per invocation; all current environment-backed settings and socket-using commands; no database schema or REST interface change intended.

## Constitution Check

| Principle | Pre-research gate | Post-design gate |
|---|---|---|
| I. FOSS only | Conditional: identify and verify any parser license before adoption. | Proposed v3 has MIT-covered and Apache-2.0-covered files, compatible with GPL-3.0-or-later with notices; confirm selected module and redistribution notices at adoption. |
| II. Library-first | Pass: place reusable loading/validation in `internal/config`; orchestration remains in `cmd`. | Pass: shared parsing and purpose-specific validation are independently testable. |
| III. Contract-first TDD | Pass condition: write interface tests and prove intended failures before implementation. | Pass by design, not yet executed: use the explicit red gate below; planning artifacts are not tests. |
| IV. Simplicity | Pass: reuse current validators, standard CLI handling, and one YAML parser. | Pass: no general framework or new abstraction layer. |
| V. OpenAPI | Pass: no REST interface change. | Pass: CLI/config contract only; existing OpenAPI remains unchanged. |
| VI. Deliberate dependencies | Conditional: evaluate need, maintenance, security, license and existing/standard alternatives. | Research recorded; adoption remains gated on a current advisory scan and license/notice review. |
| VII. Boundary validation | Pass condition: validate file, socket and existing network boundaries. | Pass by design: strict structure, mode-specific semantics, existing credential and network checks, negative tests. |
| VIII. README currency | Pass condition: surgical README update. | Pass: link the design while explicitly retaining the current environment-based usage and planned status. |
| IX. File-based deployment | Pass condition: no environment setting or fallback. | Pass by design: YAML is authoritative; command selection is explicit; database-managed settings stay in SQLite. Current implementation predates this design and is not yet compliant. |

No unjustified design violation is identified. Conditional dependency checks and the red/green evidence are **implementation/merge gates**, not claims they have already been performed. If either fails, stop rather than merge.

## Project Structure

### Documentation (this feature)

```text
specs/002-deployment-config/
├── spec.md
├── plan.md
├── research.md
├── data-model.md
├── quickstart.md
└── contracts/deployment-config.md
```

`tasks.md` belongs to the later task-generation phase and is not created here.

### Source Code (repository root)

```text
cmd/smartcar-broker/
├── main.go                 # command dispatch and config selection
├── cli.go                  # existing operator commands
├── operator_init.go        # socket-using bootstrap
├── serve.go                # daemon orchestration and secret resolver
└── *_test.go
internal/
├── config/listeners.go     # existing listener normalization; add config loader nearby
├── broker/                 # redirect, secret references and managed settings
├── clientapi/ ingress/ operator/ server/ smartcar/ startup/ storage/ web/
tests/
├── contract/               # external command/config contract tests first
└── integration/            # deployed CLI/service, listener, DB and secret scenarios
README.md                   # current guidance; update again on implementation
go.mod, go.sum              # prospective reviewed parser dependency
```

**Structure Decision**: Extend existing Go packages, not a new project or CLI framework. Preserve existing operator socket authorization and DB logic; reuse listener normalization and provider credential resolver. Update existing tests that currently inject legacy environment configuration after establishing the new interface's red tests.

## Phase 0: Research

Completed in [research.md](research.md): environment inventory and mapping, CLI grammar, strict YAML behavior, validation split, secret/error handling, persistent-state boundary and dependency review. All design choices are resolved; dependency adoption is explicitly conditional on a fresh security/notice check.

## Phase 1: Design

Completed in [data-model.md](data-model.md), [contracts/deployment-config.md](contracts/deployment-config.md), and [quickstart.md](quickstart.md). No application or test implementation is part of this phase.

### Implementation sequence and gates

1. Review the dependency against current advisories and redistribution notices; stop if the selected version is unacceptable.
2. Before changing implementation or adding the parser, author black-box config/CLI contract tests that build against the current tree. Run the new tests and record the commands and failures: they must compile and fail because the old binary rejects `--config` or uses environment configuration, not because of compilation, missing fixtures or unrelated setup. Include tests for strict structure, mode split, defaults, legacy environment isolation, protected secrets and safe diagnostics. This is the mandatory **red gate**; do not start implementation without it.
3. Implement bounded strict parsing and shared type checks in `internal/config`; add separate service validation and socket-only validation; remove application environment reads. Keep provider contents resolution inside daemon orchestration.
4. Wire selection/dispatch, preserve existing listener/credential/socket/database checks, and migrate environment-dependent test fixtures. Make the same contract tests pass, then run package, integration and race checks plus the validation guide.
5. Update README current-use and migration guidance only when behavior is implemented. Verify no REST contract changes and that DB-managed values survive restart. Review dependency notices and boundary tests before merge.

## Scope and Known Limitations

No automatic environment import, config reload, config owner/mode enforcement, provider secret values in YAML, DB-state migration, new REST interface, or implementation in this planning phase. Relative non-credential paths preserve existing working-directory behavior; absolute paths are recommended for deployments. Human migration usability target SC-005 and live network behavior require a later operator exercise; they cannot be established from a design document.

## Complexity Tracking

No constitutional exception or extra project/layer is proposed.
