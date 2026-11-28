# Research: Deployment Configuration

## Repository evidence and deployment inventory

At the time of this inventory, `cmd/smartcar-broker/main.go` chose `serve` or the operator CLI and obtained the legacy socket from the environment. `cmd/smartcar-broker/serve.go` loaded the remaining deployment settings, checked three separate protected credential files, and opened SQLite. `internal/config/listeners.go` handles listener defaults and validation. `internal/operator/socket.go` protects the socket and its directory. `internal/broker/model.go` validates redirect URIs and credential references. Existing connection records can contain credential *references* and redirect URI, and the startup threshold and other managed state are DB-managed: leave existing storage behavior intact, not a new YAML source for managed state.

| Legacy application environment setting | YAML field |
|---|---|
| `SMARTCAR_BROKER_WEBHOOK_ADDRESSES`, `_PORT`, `_TLS_CERT`, `_TLS_KEY`, `_TRUSTED_TERMINATOR` | `webhook.addresses`, `.port`, `.tls_cert_file`, `.tls_key_file`, `.trusted_terminator` |
| `SMARTCAR_BROKER_API_ADDRESSES`, `_PORT`, `_TLS_CERT`, `_TLS_KEY`, `_TRUSTED_TERMINATOR` | corresponding `api.*` fields |
| `SMARTCAR_BROKER_DATABASE` | `database.path` |
| `SMARTCAR_BROKER_SOCKET`, `SMARTCAR_BROKER_OPERATOR_GROUP_ID` | `operator.socket_path`, `.group_id` |
| `SMARTCAR_BROKER_APPLICATION_ID_FILE`, `_CLIENT_SECRET_FILE`, `_MANAGEMENT_TOKEN_FILE` | Copy the three file values into the protected YAML referenced by `provider.credentials_file`. |
| `SMARTCAR_BROKER_REDIRECT_URI` | `provider.redirect_uri` |

Each abbreviated name above includes the full `SMARTCAR_BROKER_` prefix. See the [contract](contracts/deployment-config.md) for precise types, defaults and validation.

## Decisions

### Parser and dependency

- **Decision**: Propose `go.yaml.in/yaml/v3` v3.0.6, with a bounded YAML node/structure pass and strict typed decoding, not added during planning. Recheck advisories and license/notice obligations immediately before adoption. This is a conditional engineering decision, not a claim of final security approval.
- **Rationale**: Go's standard library has no YAML decoder; YAML is required, and `go.mod` has no existing YAML package. This mature Go library exposes `Decoder.KnownFields`; a node pass is still needed for a deliberately narrow scalar grammar, explicit duplicate/alias/merge rejection and safe diagnostics. [Package documentation](https://pkg.go.dev/go.yaml.in/yaml/v3) identifies the YAML-organization successor, v3.0.6, its maintainer transition and YAML 1.1 compatibility; its `yes`/`no` and legacy octal handling must not silently broaden this contract. The [upstream README](https://github.com/yaml/go-yaml/blob/main/README.md) says v3 is frozen and receives security fixes only; v4 gets routine fixes and new features. Reassess v3's maintenance on upgrade.
- **License**: The [v3.0.6 LICENSE](https://github.com/yaml/go-yaml/blob/v3.0.6/LICENSE) assigns MIT to the listed ported files and Apache-2.0 to the rest; this is a mixed-license package, not a choice between licenses. Both are FOSS and compatible with the project's GPL-3.0-or-later distribution, subject to retaining required copyright, license and applicable NOTICE text. Confirm packaged notices for the exact downloaded version before redistribution.
- **Security evidence and limitation**: [GO-2022-0603](https://pkg.go.dev/vuln/GO-2022-0603) records a malformed-input panic in older `gopkg.in/yaml.v3`, fixed before its v3.0.1 release. Review of the public Go vulnerability module index during research did not show an entry for the successor import path; this is not proof of no vulnerabilities. The successor contains code descended from the old parser: confirm fix provenance and run `govulncheck ./...` and review upstream/GitHub advisories for the exact chosen version at implementation time; the GitHub advisory database was not independently queried in this planning phase. Block adoption if checks reveal an unresolved applicable vulnerability. Bound input to 1 MiB and reject aliases, anchors and merges; add malformed-input/fuzz coverage. No audit or fuzz run was performed here.
- **Alternatives considered**: `encoding/json` is standard library but JSON-only rejects ordinary YAML and violates the requested format; hand-writing YAML is complex and unsafe. Archived `gopkg.in/yaml.v3` has an older upstream without ongoing fixes. `go.yaml.in/yaml/v4` is actively developed but newer, with more APIs and less track record for the narrow use; reconsider if v3 maintenance/security becomes inadequate. `sigs.k8s.io/yaml` adds a YAML-to-JSON conversion layer and is unnecessary for this schema.

### Pre-adoption review (T001, 2026-11-28)

- **Exact candidate**: `go.yaml.in/yaml/v3` v3.0.6, module tag commit `5a62aba63b773192cd10ab954e21e143d7b00c7a`, published 2026-10-13; `go list -m -json go.yaml.in/yaml/v3@v3.0.6` resolves this tag and reports Go 1.16 compatibility.
- **Security/advisories**: Checked the Go vulnerability database report [GO-2022-0603](https://pkg.go.dev/vuln/GO-2022-0603), the GitHub Go advisory search for `go.yaml.in/yaml/v3` (two search results were unrelated to this module), and the upstream v3.0.6 release/source. GO-2022-0603 concerns the old `gopkg.in/yaml.v3` path before the upstream fix at `8f96da9f5d5eff988554c1aae1784627c4bf6754`; it does not identify v3.0.6 as affected. No applicable version-specific advisory was identified in these checks. This is not a substitute for the required whole-module `govulncheck ./...` in T025.
- **Maintenance**: The upstream `v3.0.6` README identifies YAML-organization maintainers. The current upstream v4.0.0 release (2026-11-04) states that v2/v3 APIs are frozen and their branches receive security fixes only; routine fixes and new work are in v4. The v3 branch remains supported for security fixes, but this maintenance limitation must be reconsidered on any later upgrade or if T025 identifies an applicable issue. The selected stable v3 API is acceptable for this narrowly scoped use; v4's very recent release and broader changed API are not a reason to block the already-reviewed v3 candidate.
- **Exact-version license**: The v3.0.6 upstream `LICENSE` explicitly assigns MIT to the listed files ported from libyaml and Apache-2.0 to the remaining files. Both are FOSS and GPL-3.0-or-later compatible. Preserve the complete v3.0.6 upstream `LICENSE` text whenever distributing a copy/substantial portion of the dependency or a binary distribution that requires its notices; do not describe the dependency as exclusively MIT or exclusively Apache-2.0. Source evidence: [v3.0.6 LICENSE](https://raw.githubusercontent.com/yaml/go-yaml/v3.0.6/LICENSE), [Go module metadata](https://pkg.go.dev/go.yaml.in/yaml/v3@v3.0.6).
- **Repository distribution/notice mechanism**: The repository tracks no vendored dependency source, third-party notice file, release packaging workflow, or binary distribution artifact; `README.md` documents building locally from the Go module manifest and the root `LICENSE.md` covers this project. Thus there is no existing bundled-notice path to extend and no new notice location is invented by this review. For any future project-produced redistribution of the dependency or built binary, its full exact-version upstream `LICENSE` must accompany that distribution; T004 must document this limitation and the handling without claiming an in-repository notice bundle exists.
- **Decision**: **Approve v3.0.6 for adoption**, conditional on the contract red gate (T003), recording the exact-version license handling in T004, and a clean applicable advisory result in T025. The review found no unresolved applicable vulnerability or license incompatibility; stop adoption if T025 changes that finding.

### Adoption and redistribution (T004)

The downloaded `go.yaml.in/yaml/v3` v3.0.6 module contains both `LICENSE`
(covering its MIT and Apache-2.0 portions) and `NOTICE` (Canonical's copyright
and Apache-2.0 notice). The repository distributes neither vendored sources nor
prebuilt binaries and has no existing third-party notice bundle. Any future
distribution incorporating the module must include the exact-version
`LICENSE` and applicable `NOTICE` alongside the distribution. A whole-module
vulnerability check remains required under T025.

### Whole-module vulnerability check (T025, 2026-11-28)

`govulncheck` was not installed, so
`go run golang.org/x/vuln/cmd/govulncheck@latest ./...` was used. With the
locally selected Go 1.26.8 toolchain it reported 13 reachable standard-library
vulnerabilities (including GO-2026-6859, fixed in Go 1.26.11), and two
additional imported-package vulnerabilities not reached by this code. It
reported zero vulnerabilities in required modules.

`GOTOOLCHAIN=go1.26.11 go run golang.org/x/vuln/cmd/govulncheck@latest ./...`
reported **No vulnerabilities found**. Build and deploy using Go 1.26.11 or
newer with current security fixes; a binary built using the older local
toolchain is not covered by that clean result. The exact v3.0.6 module still
contains both `LICENSE` and `NOTICE`, which must accompany applicable future
redistributions as described above.

### CLI selection

- **Decision**: Accept `--config PATH` or `--config=PATH` exactly once as a global option before `serve` or a socket-using command; default to `/etc/smartcar-broker/config.yaml`. Reject missing/empty values, repetitions and misplaced options without connecting or starting. `connect` remains a UI-only diagnostic and needs no config; invalid commands do not connect. Contract spells out precedence.
- **Rationale**: One parsing rule works with existing positional subcommand grammar and command-specific options such as `--label`. It avoids guessing whether a value after a subcommand is a global option. Select exactly one file, with no fallback.
- **Alternatives considered**: Allowing the flag at arbitrary positions complicates collisions with subcommand flags and positional arguments; per-command parsers would multiply handling.

### YAML format and safe errors

- **Decision**: One non-empty mapping document with only defined fields; reject duplicates at every depth, unknown keys, nulls, aliases, anchors, merges, explicit tags, wrong types, additional documents, and inputs above 1 MiB. Booleans are literal `true`/`false`; integers are unsigned decimal digits. Enforce types across the file for both modes, but semantic requirements differ by mode. Do not echo raw file contents, scalar values, parser snippets, or untrusted unknown keys in errors.
- **Rationale**: Consistent schema detection prevents typos while not requiring operator read access to secret files. A bounded, limited YAML subset avoids ambiguity, coercion and alias amplification. Diagnostics can report selected file, trusted schema field and line/column or generic unknown-field position without disclosing embedded secret values.
- **Alternatives considered**: Permissive typed decoding alone can coerce scalars and admit aliases or implementation-specific forms; treating all YAML values as valid reduces predictability.

### Service versus CLI

- **Decision**: Shared load checks file access, YAML structure, fields and types. Service applies all semantic requirements and existing security validation before serving; CLI validates only `operator.socket_path`, uses its default when absent, and never opens or stats credential files or runs provider, database or listener validation. Known non-socket fields may be semantically invalid or omitted for CLI, but must have the correct structural type. No application ownership/mode check for the config itself.
- **Rationale**: An operator needs only the target socket, while daemon startup needs complete valid configuration and protected credentials. The OS still controls access to the config; administrators protect it.
- **Alternatives considered**: Full daemon validation in CLI would require unnecessary secret access and reject harmless service-only omissions.

### Persistence, listeners and runtime

- **Decision**: Reuse existing listener normalization, TLS and socket security, credential resolver, redirect validator and SQLite open path. The file selects the DB path; no freshness threshold or other managed state is represented in YAML. Preserve existing connection-record references and redirect behavior instead of purging or overwriting records during config load. Resolve credentials only in the daemon and sanitize errors.
- **Rationale**: This preserves existing settings and state through restart while eliminating the environment as a deployment source.
- **Alternatives considered**: Loading managed values from YAML or rebuilding a database on open failure could silently overwrite operator choices.
