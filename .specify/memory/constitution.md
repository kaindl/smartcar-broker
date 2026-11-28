# smartcar-broker Constitution

## Core Principles

### I. FOSS Libraries Only
The project MUST use only free and open-source software libraries. Before adoption,
each library's license MUST be identified and confirmed compatible with the project's
license and distribution model. Rationale: dependencies must preserve users' freedom
and allow lawful redistribution.

### II. Library-First Architecture
Reusable capabilities MUST be designed and implemented as libraries with clear
responsibilities and independently testable interfaces. Application-specific
orchestration MUST remain outside reusable library code. Rationale: a library-first
design makes capabilities easier to reuse and verify.

### III. Contract-First TDD
For every new or changed interface, contract tests MUST be written before its
implementation, and the tests MUST demonstrate the expected failure before
implementation begins. Implementation MUST then satisfy those tests. Rationale:
tests-first development makes intended behavior explicit and guards compatibility.

### IV. Simplicity and Direct Framework Use
Solutions MUST prefer the simplest design that meets the requirements. Developers
MUST use established framework features directly and MUST NOT add abstraction layers
without a concrete, documented need. Rationale: unnecessary indirection increases
maintenance cost without improving required behavior.

### V. OpenAPI-Documented REST
Every REST API exposed by the project MUST have an OpenAPI description that
documents its operations, request and response schemas, and relevant error
responses. API changes MUST keep that description and its contract tests in sync.
Rationale: a machine-readable contract makes APIs discoverable and verifiable.

### VI. Deliberate Dependencies
The project MUST keep its dependency set minimal. Before adding a dependency,
contributors MUST evaluate its necessity, maintenance health, security posture,
license compatibility, and the cost of an existing or standard-library alternative.
The evaluation and reason for adoption MUST be recorded in the change. Rationale:
every dependency adds maintenance, security, and licensing obligations.

### VII. Validated Interface Boundaries
All data crossing an interface between a local tool and an internet service MUST be
validated at the boundary, in both directions. Validation MUST check the expected
structure, types, and permitted values before data is consumed or forwarded; unsafe
or malformed data MUST be rejected safely. Boundary changes MUST include tests for
valid and invalid data. Rationale: explicit boundary checks reduce risks from
untrusted or unexpected remote and local inputs.

### VIII. README Currency
Every project change MUST include an update to the root `README.md`. The update
MUST describe the change's impact on the project's purpose, features, setup,
configuration, usage, or validation as applicable. This requirement applies to
code, tests, specifications, contracts, dependencies, tooling, and documentation;
no change is exempt because it is internal or has no user-visible behavior.
Rationale: the GitHub project landing page must remain a reliable guide to the
current project and every contribution.

### IX. File-Based Deployment Configuration
All application configuration not stored in the database MUST be specified in
the application configuration file. Environment variables MUST NOT supply,
override, or supplement configuration values. Selecting the configuration
file by command-line path is permitted. Sensitive credential contents MAY remain
in separately protected files referenced by paths in the configuration file.
Rationale: one authoritative deployment configuration makes settings
discoverable and prevents hidden environment-dependent behavior.

## Implementation Constraints

- Library selection and dependency additions MUST conform to Principles I and VI.
- REST API definitions MUST use OpenAPI as the authoritative documented contract.
- Interface data received across process or network boundaries MUST be validated
  before use.
- Every project change MUST update the root `README.md` in accordance with
  Principle VIII.
- Deployment configuration outside the database MUST follow Principle IX;
  configuration file references do not replace required secret-file protection.

## Development Workflow

- For interface work, contributors MUST establish or update the contract tests
  before implementation and verify the tests fail for the intended missing or
  incorrect behavior.
- Every change MUST update the root `README.md`; the update is required even
  when the change does not alter user-visible behavior.
- Changes MUST include tests that exercise affected behavior and MUST pass the
  relevant automated checks before merge.
- Code review MUST check these principles, API documentation, dependency rationale,
  and boundary validation where applicable. A nonconforming change MUST NOT merge
  until it is brought into compliance or the constitution is amended.

## Governance

This constitution governs project architecture and development practices. Amendments
MUST document their rationale and impact and receive maintainer approval before
adoption. Changes to implementation and dependent guidance MUST be checked for
consistency with the amended constitution.

The version uses semantic versioning: MAJOR for backward-incompatible governance
changes, MINOR for new principles or materially expanded requirements, and PATCH for
clarifications or non-semantic wording changes. Every amendment MUST update the
version and last-amended date. Contributors and reviewers MUST assess compliance
with the constitution during implementation and review; deviations require an
approved amendment before the nonconforming change is merged.

**Version**: 2.2.0 | **Ratified**: 2026-11-24 | **Last Amended**: 2026-11-28
