---
description: "Implementation tasks for deployment configuration"
---

# Tasks: Deployment Configuration File

**Input**: Design documents in `specs/002-deployment-config/` (spec.md, plan.md, research.md, data-model.md, contracts/deployment-config.md, quickstart.md)

**Tests**: Required by the feature plan and constitution. Establish the compiling contract-test red gate before implementation; then extend tests per story and prove the green result.

**Organization**: Tasks are grouped by user story after shared setup and the contract-first gate. Stories are priority ordered; the dependency notes explain where implementation components necessarily build on one another.

## Phase 1: Setup

**Purpose**: Verify implementation prerequisites and define a compiling, black-box contract baseline without changing runtime behavior.

- [X] T001 [P] Review the proposed `go.yaml.in/yaml/v3` version against current Go vulnerability and upstream advisories, maintenance status, license and redistribution notices; record the exact-version adoption decision and evidence in `specs/002-deployment-config/research.md` and stop adoption if any applicable issue remains unresolved.
- [X] T002 [P] Add compiling black-box tests for the specified CLI/config contract—including selection grammar, defaults, environment isolation, strict YAML, mode-specific validation, secrets and safe failures—in `tests/contract/deployment_config_test.go`; ensure fixtures and assertions compile against the unchanged executable. The expanded suite was added after the initial red gate and subsequently compiled and run against pre-migration commit `28da18c`; successful default-path operation remains an isolated-host check in T026.
- [X] T003 Run `go test ./tests/contract -run TestDeploymentConfigContract -count=1 -v` against the unchanged implementation and record the command and intended `--config`/YAML or environment-isolation failures in `specs/002-deployment-config/quickstart.md`; do not begin implementation unless tests compile and the failures are behavioral rather than setup or compilation failures.

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: Add the reviewed parser and reusable structural loader after the tests-first red gate. This phase blocks all story implementation.

- [X] T004 Add the reviewed `go.yaml.in/yaml/v3` v3.0.6 dependency to `go.mod` and `go.sum` after T001 approves adoption and T003 establishes the red gate; record exact-version license/NOTICE handling and the repository's applicable redistribution mechanism in `specs/002-deployment-config/research.md` without inventing a new notice location if none exists.
- [X] T005 Implement the shared bounded, single-document YAML reader, strict key/type checks, duplicate/alias/tag/merge rejection and safe structural errors in `internal/config/deployment.go`; represent all sections without applying service-only semantics (see `data-model.md`: Deployment configuration, `Listener.addresses`, `Listener.port`, `Listener.tls_cert_file`, `Listener.tls_key_file`, `Listener.trusted_terminator`, `Database.path`, `Operator.socket_path`, `Operator.group_id`, `Provider.application_id_file`, `Provider.client_secret_file`, `Provider.management_token_file`, `Provider.redirect_uri`).

**Checkpoint**: Reviewed dependency decision, compiling red contract suite, and shared loader are ready. Do not bypass T003's red gate.

---

## Phase 3: User Story 1 - Configure a deployment from one file (Priority: P1) 🎯 MVP

**Goal**: Start the daemon from its selected YAML file or the documented default, with no environment-sourced configuration and existing listener/runtime behavior preserved.

**Independent Test**: Start the service using a complete fixture config and conflicting legacy environment variables; verify selected/default file behavior, listener setup, and that absent file settings are not filled from the environment. The service must reject invalid or incomplete settings before serving.

### Tests for User Story 1

- [X] T006 [P] [US1] Add service contract and isolated integration coverage for default/explicit config paths, environment conflicts, complete listener/database/provider mapping, defaults, invalid service settings and startup-before-serving behavior in `tests/contract/deployment_config_test.go`, `internal/config/deployment_service_test.go`, `cmd/smartcar-broker/serve_test.go`, and `tests/integration/deployment_secrets_state_test.go`. Successful startup using the default path remains an isolated-host acceptance check in T026.

### Implementation for User Story 1

- [X] T007 [US1] Implement service-only semantic validation for listener addresses/ports/TLS choices, required database and provider settings, callback URI, and operator group defaults in `internal/config/deployment_service.go` (see `data-model.md`: `Listener.addresses`, `Listener.port`, `Listener.tls_cert_file`, `Listener.tls_key_file`, `Listener.trusted_terminator`, `Database.path`, `Provider.application_id_file`, `Provider.client_secret_file`, `Provider.management_token_file`, `Provider.redirect_uri`, `Operator.group_id`).
- [X] T008 [US1] Wire daemon selection to load the chosen file, replace the environment-backed listener loader, and pass validated settings into existing listener, storage, redirect and runtime setup without changing database-managed state in `cmd/smartcar-broker/main.go`, `cmd/smartcar-broker/serve.go`, and `internal/config/listeners.go` (see `data-model.md`: `Listener.addresses`, `Listener.port`, `Listener.tls_cert_file`, `Listener.tls_key_file`, `Listener.trusted_terminator`, `Database.path`, `Operator.group_id`, `Provider.redirect_uri`).
- [X] T009 [US1] Migrate daemon-side environment-dependent callers and fixtures so no legacy variable supplies or supplements settings; update `cmd/smartcar-broker/serve.go`, `cmd/smartcar-broker/serve_test.go`, and `internal/config/listeners_test.go` to use explicit config fixtures and retain regression coverage.

**Checkpoint**: The daemon independently uses the selected file and rejects invalid service configuration; no environment fallback remains on the service path.

---

## Phase 4: User Story 2 - Use local operator commands with the selected deployment (Priority: P1)

**Goal**: Make every socket-using local command load the same selected config and connect to the configured/default socket, while preserving authorization and avoiding unnecessary access to service-only resources.

**Independent Test**: Run a service on a non-default socket and invoke an authorized command with the selected file plus a conflicting socket environment variable; verify the intended socket is used. Confirm CLI rejects malformed structure/socket settings before connecting but accepts typed service-only omissions or inaccessible credential paths.

### Tests for User Story 2

- [X] T010 [P] [US2] Add CLI tests for both `--config` forms, default/custom socket, option placement/errors, conflicting legacy socket environment, service-only omissions, inaccessible provider paths and no connection on invalid input in `tests/contract/deployment_config_test.go`, `tests/contract/deployment_config_errors_test.go`, and `internal/config/deployment_service_test.go`. Default socket selection is unit-tested; successful default-path operation remains an isolated-host check in T026.

### Implementation for User Story 2

- [X] T011 [US2] Parse the global config option exactly once before supported commands, enforce the specified grammar/default path, and retain the UI-only `connect` diagnostic behavior in `cmd/smartcar-broker/main.go` (see `data-model.md`: `Deployment configuration`).
- [X] T012 [US2] Implement CLI-specific structural-load and socket-only validation, resolving the configured or default socket without validating listeners/database/provider semantics or opening/statting credential files, in `internal/config/deployment_cli.go` and `cmd/smartcar-broker/cli.go` (see `data-model.md`: `Operator.socket_path`).
- [X] T013 [US2] Migrate environment-dependent CLI callers and tests to selected config fixtures and verify local authorization behavior remains unchanged in `cmd/smartcar-broker/operator_init.go`, `tests/contract/cli_contract_test.go`, and `tests/integration/cli_operator_test.go`.

**Checkpoint**: Socket-using CLI commands independently use the selected socket, reject invalid inputs before connecting, and do not require provider credential access.

---

## Phase 5: User Story 3 - Protect provider credentials and existing managed settings (Priority: P1)

**Goal**: Keep provider credential values in separately protected files and preserve database-managed settings/state across config migration and restart.

**Independent Test**: With a pre-existing database containing a non-default freshness threshold and representative state, start and restart using file references to protected dummy credentials; verify existing state and operator management persist, and each bad credential-file case fails without exposing a sentinel value.

### Tests for User Story 3

- [X] T014 [P] [US3] Add integration coverage for each provider credential file's missing, unreadable, non-regular, insecure and invalid-content failures, output redaction, and database threshold/state preservation across restart in `tests/integration/deployment_secrets_state_test.go` and `tests/contract/deployment_config_test.go`.

### Implementation for User Story 3

- [X] T015 [US3] Wire service validation to the existing protected-file resolver using absolute paths, preserving ownership/mode/regular-file/single-line checks and sanitized failures; never inspect credential files from CLI code in `cmd/smartcar-broker/serve.go` (see `data-model.md`: `Provider.application_id_file`, `Provider.client_secret_file`, `Provider.management_token_file`).
- [X] T016 [US3] Preserve existing SQLite open and managed-state behavior when using `database.path`; ensure config loading neither imports nor overwrites the freshness threshold, connections, registrations, tokens or observations in `cmd/smartcar-broker/serve.go`, `internal/storage/sqlite.go`, and `internal/storage/startup.go` (see `data-model.md`: `Database.path` and Database-managed configuration and state).
- [X] T017 [US3] Verify the configured provider redirect reference and credential references continue through existing connection workflows without replacing database-held records in `internal/broker/model.go` and `cmd/smartcar-broker/serve.go` (see `data-model.md`: `Provider.redirect_uri`, `Provider.application_id_file`, `Provider.client_secret_file`, `Provider.management_token_file`).

**Checkpoint**: Provider secrets remain separate and protected; DB-managed settings and records survive restart and remain managed through existing interfaces.

---

## Phase 6: User Story 4 - Diagnose invalid configuration safely (Priority: P2)

**Goal**: Fail safely and actionably for invalid selected files or resources, without fallback, unintended connection/serving, config ownership checks, or disclosure of untrusted values.

**Independent Test**: Exercise missing, unreadable, empty, malformed, duplicate/unknown, wrong-type and invalid semantic configs against service and CLI; verify nonzero exit, no fallback/action, safe field/category diagnostics, and acceptance of a readable config regardless of owner/mode.

### Tests for User Story 4

- [X] T018 [P] [US4] Add negative contract cases for all structural and diagnostic rules, service-versus-CLI semantic differences, readable config owner/mode independence, and no fallback/no side effect in `tests/contract/deployment_config_errors_test.go`.

### Implementation for User Story 4

- [X] T019 [US4] Sanitize YAML, filesystem, redirect and validator errors so diagnostics identify only trusted field paths/categories and safe location metadata, never raw values, unknown keys, snippets, credential contents or unsafe underlying messages, in `internal/config/deployment.go`, `internal/config/deployment_service.go`, and `cmd/smartcar-broker/serve.go`.
- [X] T020 [US4] Ensure selected config loading does not enforce owner or mode on the YAML file while preserving OS read access and all separate credential protections; cover this contract through `internal/config/deployment.go` and `tests/contract/deployment_config_errors_test.go`.
- [X] T021 [US4] Verify argument/config/resource failures exit nonzero before service startup or socket connection and never retry another path or environment source in `cmd/smartcar-broker/main.go`, `cmd/smartcar-broker/cli.go`, and `cmd/smartcar-broker/serve.go`.

**Checkpoint**: Both invocation modes fail safely and diagnostically, with no unintended fallback or operation.

---

## Phase 7: Polish & Cross-Cutting Concerns

**Purpose**: Update operator guidance for the implemented behavior and complete end-to-end verification.

- [X] T022 Update root `README.md` with the implemented config-file setup, CLI selection and migration guidance, replacing only environment-based instructions made obsolete by the feature and retaining accurate DB/credential/listener guidance.
- [X] T023 Update `specs/002-deployment-config/quickstart.md` with final runnable validation commands and scenarios; clearly distinguish automated checks from operator-only acceptance such as the SC-005 migration exercise.
- [X] T024 [P] Verify the feature against the contract inventory and run `go test ./tests/contract/... ./tests/integration/...`, `go test ./...`, `go test -race ./...`, and `go build -o ./bin/smartcar-broker ./cmd/smartcar-broker`; record results in `specs/002-deployment-config/quickstart.md`.
- [X] T025 [P] Run `govulncheck ./...` and recheck the selected dependency's exact-version advisories and packaged license/NOTICE obligations; record evidence and any merge-blocking issue in `specs/002-deployment-config/research.md`.
- [ ] T026 Perform the documented isolated end-to-end checks for default and explicit config selection, listener behavior, environment isolation, authorized custom-socket operation, secrets and database restart persistence using `specs/002-deployment-config/quickstart.md`; record outcomes without using production credentials or a production `/etc` path.

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (Phase 1)**: T001 dependency review and T002 contract authoring can start in parallel. T003 depends on T002 and must pass the compile check while showing intended behavioral failures.
- **Foundational (Phase 2)**: T004 depends on T001 approval and T003 red-gate evidence. T005 depends on T004. No user-story implementation starts before T003.
- **User Stories (Phases 3–6)**: All depend on T005. US1 and US2 can begin from the shared loader; prioritize US1 because daemon and CLI command dispatch share files, and serialize edits to those shared files. US3 depends on US1 daemon wiring for credential and database integration. US4 verifies the completed mode split and safe failure behavior, so it follows US1–US3. Isolated test authoring in US2/US3 may begin after the shared loader and in parallel if files/fixtures do not conflict.
- **Polish (Phase 7)**: Documentation and final verification follow implementation. T024–T026 require story work to be complete; T025 is independent of test execution after dependency adoption.

### User Story Dependencies

- **US1 (P1)**: Starts after the shared loader; provides daemon service config and is the MVP story.
- **US2 (P1)**: Starts after the shared loader and is independently testable. Prefer implementation after US1 to avoid conflicts in shared command dispatch; test authoring can proceed independently.
- **US3 (P1)**: Builds on daemon config wiring from US1; keeps secret resolution and SQLite-managed state behavior intact.
- **US4 (P2)**: Cross-cuts service and CLI error paths and depends on completion of US1–US3.

### Within Each User Story

- Contract tests and integration tests must compile and test intended behavior; the initial black-box suite must demonstrate its expected red result before implementation.
- Implement structural parsing before semantic validation; keep service and CLI semantic validation separate.
- Migrate all environment-dependent callers and test fixtures; do not retain environment fallback.
- Verify no provider credential access is introduced in CLI paths; preserve existing local authorization.
- Update implementation-facing documentation only when behavior is implemented.

### Parallel Opportunities

- T001 and T002 can run in parallel because they update different files and neither relies on the other.
- T006, T010, T014, and T018 target separate story test files; after T003/T005, their test-writing work may be split across contributors, subject to fixture conflicts.
- T024 and T025 are independent final verification activities once implementation is complete.
- No production-code tasks touching shared command dispatch or daemon orchestration are marked parallel because they may edit the same files or depend on one another.

### Parallel Examples

```text
# Before implementation, independent prerequisite work:
T001 Review dependency evidence in specs/002-deployment-config/research.md
T002 Author compiling red-gate tests in tests/contract/deployment_config_test.go

# After T003 and T005, isolated test suites can be prepared independently:
T006 Service tests in tests/contract/deployment_service_config_test.go and tests/integration/deployment_service_config_test.go
T010 CLI tests in tests/contract/deployment_cli_config_test.go
T014 Credential/state tests in tests/integration/deployment_secrets_state_test.go
T018 Safe-error tests in tests/contract/deployment_config_errors_test.go
```

---

## Implementation Strategy

### MVP First (User Story 1 Only)

1. Complete dependency review and compiling contract suite; run and record the intended red gate.
2. Add the approved YAML dependency and shared strict loader.
3. Implement US1 daemon config mapping and service validation, including environment isolation.
4. **Stop and validate US1 independently** with the service config contract/integration tests and conflicting legacy environment values.
5. Deliver the daemon configuration MVP only when its required settings, listeners, and behavior pass independently; do not claim CLI migration complete until US2 is finished.

### Incremental Delivery

1. Red gate → shared loader → US1 daemon configuration.
2. Add US2 socket-using CLI config selection and validate the custom-socket path independently.
3. Add US3 credential and persistent database guarantees.
4. Add US4 diagnostics/no-fallback verification.
5. Update README and quickstart for implemented behavior, then run all suites and isolated acceptance checks.

---

## Notes

- `[P]` means the task touches a distinct file set and has no dependency on unfinished work.
- Every implementation task cites constrained fields through `data-model.md` and the exact `Entity.field` names implemented.
- `data-model.md` and `contracts/deployment-config.md` remain canonical for field constraints; this task list does not duplicate their numeric/security rules.
- The config file itself has no application-enforced owner/mode rule; credential-file protections remain mandatory.
- Do not add a dependency before the pre-adoption review and do not begin runtime implementation before the expected-failure red gate.
