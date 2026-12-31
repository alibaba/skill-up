# Contributing

This document explains the directory layout of the **skill-up** repository and the responsibilities of each directory in the overall architecture, helping you locate code and submit changes.

## How to Contribute

We welcome bug reports, feature requests, documentation improvements, and code contributions. The general workflow is:

1. **Open an issue first** for non-trivial changes (new features, behavior changes, breaking refactors), so we can align on direction before you invest time. Typo fixes and small bug fixes can go directly to a PR.
2. **Fork** this repository and clone your fork locally.
3. Create a topic branch from the latest `main`. Suggested naming:
   - `feat/<short-description>` for new features
   - `fix/<short-description>` for bug fixes
   - `docs/<short-description>` for documentation-only changes
4. Make your changes. Before committing, run:
   ```bash
   make fmt       # format Go files
   make verify    # fmt-check + vet + revive + golangci-lint
   make test      # unit tests with race detector
   # If you touched anything under e2e/ or internal/runner/, also run:
   make e2e
   ```
   On Windows, `make` is unavailable by default — use the PowerShell scripts
   in `scripts/windows/` (`verify.ps1`, `lint-tools.ps1`, `hooks.ps1`) and the
   standard `go build` / `go test -race ./...` commands. The `make e2e`
   equivalent is `go test -tags e2e -v ./e2e` (with the same env vars the
   Makefile target sets). See the
   [Windows support guide](docs/guide/windows.md).
5. Commit using **Conventional Commits** (enforced by `.githooks/commit-msg`). See the *Commit Message* section below for the allowed types and examples.
6. Push your branch to your fork and open a Pull Request against `main`. Fill out the PR template, link any related issues, and describe the user-visible impact.
7. Update [`CHANGELOG.md`](CHANGELOG.md) in the same PR if your change is user-visible.
8. CI must pass (`make verify` + `make test`) before a maintainer reviews. Address review feedback by pushing additional commits to the same branch; we squash on merge by default.

### Sign-off / CLA

This repository uses [CLA Assistant](https://cla-assistant.io/alibaba/skill-up)
to check whether contributors have signed the applicable Contributor License
Agreement (CLA). Before contributing, review the agreement linked there. When
you open a Pull Request, follow the CLAassistant bot's instructions to complete
any required signing steps and check the `license/cla` status on your PR.

If you are contributing work on behalf of your employer, or your employer may
own rights to the contribution, confirm that you have the necessary authorization
before submitting the contribution or signing an agreement. If you are unsure
which agreement applies, ask the maintainers before proceeding.

The CLA is separate from the project's [Apache-2.0 License](LICENSE). A DCO
`Signed-off-by` commit trailer is not currently required and does not replace
the CLA process.

### Reporting security issues

Do **not** file public issues for security vulnerabilities. Follow the disclosure process described in [`SECURITY.md`](SECURITY.md).

## Directory Overview

```text
skill-up/
├── cmd/skill-up/          # CLI executable entry point (main)
├── internal/                # Implementation code used only by this repo (no public stable API)
│   ├── cli/                 # Cobra subcommands: run / validate / list-cases / report
│   ├── config/              # Loading, schema, and validation of eval.yaml and case YAMLs
│   ├── credential/          # Model credential resolution (CLI / env vars / user config)
│   ├── runtime/             # Eval runtime: none / opensandbox
│   ├── agent/               # Agent Engine adapters (claude_code, codex, custom)
│   ├── evalevent/           # Internal evaluation event protocol and JSONL publisher
│   ├── measurement/         # Validation of engine-reported runtime measurements
│   ├── skillactivation/     # Normalized Skill activation evidence from native transcripts
│   ├── judge/               # Evaluators: rule_based, agent_judge, script
│   ├── report/              # Report output: JSON, JUnit, HTML
│   ├── runner/              # End-to-end orchestration (config → environment → cases → report)
│   ├── mcp/                 # MCP Server configuration (mocked / real)
│   └── skill/               # Install Skill into each Engine's conventional directory (excluding evals/)
├── pkg/transcript/          # Reusable transcript parsing and helpers (publicly importable package)
├── skills/                  # Distributable Agent Skills
│   └── skill-upper/         #   Canonical source for the eval workflow Skill
│       ├── SKILL.md         #     Skill definition (workflow; language policy inside)
│       ├── assets/          #     YAML templates (eval.yaml.tmpl, case.yaml.tmpl)
│       ├── references/      #     Reference docs for CLI, schema, judges, migration
│       └── evals/           #     Evals for the skill-upper Skill itself
├── plugins/                 # Optional Agent-harness integrations
│   ├── codex-skill-up/      #   Codex adapter; release adds shared Skill/schema
│   └── dsh-skill-up/        #   DSH bundle; its Skill copy is generated into dist/
├── docs/                    # VitePress documentation site (guide/, zh/, user-manual/, .vitepress/, public/)
├── schemas/                 # Evaluation-event and host-neutral observation contracts
├── .githooks/               # Git hooks (commit message, pre-commit checks); see "Engineering Constraints" below
├── .github/workflows/       # CI (build & test) and Release (GoReleaser)
├── Makefile                 # Common build and check commands
├── .golangci.yml            # golangci-lint rules
├── .editorconfig            # Basic editor conventions (indentation, line endings, etc.)
├── .goreleaser.yaml         # Configuration for releasing binaries and archives
├── go.mod / go.sum          # Go module and dependency lockfile
├── README.md                # Project introduction and quick start
└── LICENSE                  # License (Apache 2.0)
```

## Directory Descriptions

### `cmd/skill-up/`

- **Meaning**: The `main` package of the CLI program; responsible for starting the process and invoking `internal/cli`.
- **Convention**: Keep it minimal; business logic belongs in `internal/`.

### `internal/cli/`

- **Meaning**: Cobra-based command-line interface that defines the root command, subcommands, flags, and help text.
- **Relation to design**: Corresponds to the CLI in the design doc (`validate`, `list-cases`, `run`, `report`).

### `internal/config/`

- **Meaning**: Reads `evals/eval.yaml` and `cases/*.yaml`, performs schema alignment, default values, and reference checks; `cases.files` is relative to the directory containing `SKILL.md`, and fixture-style references are also relative to that directory.
- **Relation to design**: Corresponds to the "Config Loader" and the `v1` configuration model (with `v1alpha1` compatibility).

### `internal/credential/`

- **Meaning**: Resolves API keys and similar credentials by priority (CLI flags, env vars, `~/.skill-up/credentials.yaml`, etc.).
- **Relation to design**: Corresponds to credential management in the CLI design.

### `internal/runtime/`

- **Meaning**: Abstracts "the environment required for one evaluation": lifecycle and workspace for a local temp directory or remote sandbox.
- **Relation to design**: Corresponds to `environment.type` (`none` / `opensandbox`).

### `internal/agent/`

- **Meaning**: Invokes each Agent Engine, turning prompts and workspace constraints into a session execution and collecting a contract-compliant `SessionResult` (with transcript).
- **Relation to design**: Corresponds to the "Engine Adapter" and the custom Engine contract.

### `internal/evalevent/`

- **Meaning**: Defines the internal typed evaluation event envelope and payloads, invocation lifecycle state, publisher, and JSONL sink. It is not a public stable API.
- **Relation to design**: Implements the producer-side protocol defined by SUP-0005 without coupling it to CLI, runner, evaluator, report, or UI packages.

### `internal/measurement/`

- **Meaning**: Strictly validates the optional `measurements` object of a custom engine's `SessionResult` and defines the form stored in `result.json`: named scalars and series with units, plus a diagnostic for every rejection. It depends on no other internal package.
- **Relation to design**: Implements the Measurements contract in `docs/design/custom-engine.md`. Measurements are informational and never reach grading.

### `internal/skillactivation/`

- **Meaning**: Normalizes engine-native Skill activation evidence (`loaded`, `load_failed`, `invoked`, `absent`, `unknown`, `unsupported`) from structured transcripts and parse-completeness signals. It depends only on the standard library and `pkg/transcript`.
- **Relation to design**: Implements the internal activation evidence model for routing evaluations (#524) without coupling activation evidence to task grading.

### `internal/judge/`

- **Meaning**: Performs evaluation on top of Engine output: `rule_based`, `agent_judge`, `script`, producing results aligned with `grading.json`.
- **Relation to design**: Corresponds to the "Judge Runner" and the three evaluation types.

### `internal/report/`

- **Meaning**: Aggregates case results and generates JSON, JUnit, HTML, and other reports.
- **Relation to design**: Corresponds to the "Report Generator" and `report.formats`.

### `internal/runner/`

- **Meaning**: Stitches together config loading, runtime preparation, Skill installation, MCP, per-case execution, and reporting; one of the main orchestration entry points for the CLI `run` command (the final implementation is authoritative).
- **Relation to design**: Corresponds to the orchestration and case loop in the overall execution flow.

### `internal/mcp/`

- **Meaning**: Prepares MCP (mock or real) according to configuration, used by Skills that depend on MCP during evaluation.
- **Relation to design**: Corresponds to the "MCP Provisioner" in the flow.

### `internal/skill/`

- **Meaning**: Copies Skill files to the installation path according to each Engine's convention, ensuring `evals/` is excluded.
- **Relation to design**: Corresponds to the "Skill Installer".

### `pkg/transcript/`

- **Meaning**: A **publicly reusable** toolkit for transcript parsing and querying; other Go projects that need to be compatible with the same format may depend on this package.
- **Difference from `internal`**: `internal/` does not expose a stable API; packages in `pkg/` are intended to be importable, versionable library boundaries.

### `skills/skill-upper/`

- **Meaning**: A **distributable Agent Skill** that teaches AI agents (Cursor, Claude Code, Qoder, etc.) how to scaffold, run, and interpret skill-up evaluations on behalf of a user. It is consumed at runtime by Agent Engines — not compiled into the Go binary.
- **Contents**: `SKILL.md` (workflow and language policy), `assets/` (YAML templates for `eval.yaml` and `case.yaml`), `references/` (CLI, schema, judge, and migration docs), and `evals/` (the Skill's own evaluation suite).
- **Maintenance advice**: This directory is the only editable source for `skill-upper`. When CLI flags, schema fields, judge types, or report formats change, update the corresponding `references/` docs and the workflow steps in `SKILL.md` in the same commit. Keep templates in `assets/` consistent with the latest `v1` schema, then run `make bundle-plugins` to prepare plugin build artifacts.

### `plugins/`

- **Meaning**: Contains Agent host plugin sources. Packaging assembles installable bundles with Skills, lifecycle hooks, scripts, schemas, and MCP server configuration.
- **Maintenance advice**: Validate each manifest and bundled Skill with the repository's documented plugin and Skill validators. Keep hook trust, compatibility, and local data behavior explicit in the plugin README. The source tree does not contain a plugin-local `skill-upper`; `make package-plugins VERSION=<version>` assembles the self-contained Codex and DSH release archives under ignored `dist/` output.

### `plugins/dsh-skill-up/`

- **Meaning**: An optional DeepSeek Harness bundle that registers structured `skill-up` tools and packages the canonical `skill-upper` Skill. It is distributed independently from the Go binary.
- **Maintenance advice**: Keep its subprocess boundary argv-based, confine selected files to the caller's DSH workspace, and run `npm test` from the plugin directory after changing the plugin or `skills/skill-upper/`. Its ignored `dist/skill-upper/` copy is generated by the shared repository bundle script during tests and packing.

### `plugins/codex-skill-up/`

- **Meaning**: The Codex host adapter. It uses lifecycle hooks and a local MCP server for explicitly attributed observation capture, review, and approved candidate-case writes.
- **Maintenance advice**: Keep Codex payload handling in this adapter. Shared observation schemas and conformance fixtures belong under `schemas/skill-observation/`; the canonical Skill remains under `skills/skill-upper/`.

### `docs/`

- **Meaning**: VitePress-powered documentation site (English `guide/`, Chinese `zh/guide/`, legacy `user-manual/`); built and deployed to GitHub Pages by `.github/workflows/docs.yml`. Not part of `go build`.
- **Maintenance advice**: User-visible behavior changes should be reflected in the relevant pages under `docs/guide/` and `docs/zh/guide/` (and the legacy `docs/user-manual/` where applicable) in the same commit.

### `schemas/evalevent/`

- **Meaning**: Publishes the common envelope schema and one schema for every supported evaluation event/version tuple.
- **Maintenance advice**: Keep the schema bundle aligned with SUP-0005 and `internal/evalevent`; known event schemas must remain forward-compatible with additive fields.

### `schemas/skill-observation/`

- **Meaning**: Owns the host-neutral persisted observation contract and cross-host conformance fixtures.
- **Maintenance advice**: Host adapters may implement the contract in different languages, but each must validate the shared fixtures. Packaging copies the schema into host bundles; never edit a bundled copy.

### `.github/workflows/`

- **Meaning**: Continuous integration (e.g. `go test`, `go vet`, build) and tag-triggered release pipelines.
- **Convention**: When changing release behavior, also check `.goreleaser.yaml`.

## Engineering Constraints

### Commit Message (Conventional Commits)

**Requirement**: The first line (subject) must conform to [Conventional Commits](https://www.conventionalcommits.org/), in the form:

```text
<type>(<optional-scope>): <description>
```

**Allowed types**: `feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, `revert`.

**Examples**:

- `feat(cli): add validate command`
- `fix(config): correct default timeout`
- `docs: update CONTRIBUTING`

**Exceptions**: Git-generated `Merge …` and `Revert …` commits are not validated.

The repository uses `.githooks/commit-msg` to reject non-conforming commits locally; run `make hooks` once after cloning to enable it (see below).

### Code Formatting and Static Analysis

| Tool            | Purpose                                                              |
| --------------- | -------------------------------------------------------------------- |
| `gofmt`         | Official Go formatting; `make fmt` formats automatically, `make fmt-check` only checks without modifying |
| `go vet`        | Standard static analysis                                             |
| `golangci-lint` | Aggregates multiple linters (see `.golangci.yml` at the repo root)   |

**Local checks aligned with CI**:

```bash
make verify    # fmt-check + vet + golangci-lint (matches CI gating)
```

Install **golangci-lint** (the version must match CI; currently CI uses **v2.11.4**, see `GOLANGCI_LINT_VERSION` in the `Makefile`):

- [Installation guide](https://golangci-lint.run/welcome/install/) (Homebrew, binary, `go install`, etc.)
- Example with `go install`: `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.11.4`
- Or run `make lint-tools` to let the Makefile install the tool at the pinned version into `.tools/bin/`.

### Git Hooks (Recommended)

Register this repository's hooks directory with Git once:

```bash
make hooks
```

After enabling:

- **pre-commit**: runs `make verify` (format, `go vet`, golangci-lint)
- **commit-msg**: validates that the first line conforms to Conventional Commits

If `golangci-lint` is not installed, `pre-commit` will fail; install it before committing, or rely on CI to surface issues for fixing later.

## Governance and Maintainers

Project roles, decision-making, and the maintainer nomination process are documented in [`GOVERNANCE.md`](GOVERNANCE.md). Current maintainers are listed in [`MAINTAINERS.md`](MAINTAINERS.md), and path ownership is tracked in [`.github/CODEOWNERS`](.github/CODEOWNERS).

## Local Development Tips

- Build and check: `make build`, `make test`, `make fmt`, `make verify` (see `Makefile` for details).
- The module path is `github.com/alibaba/skill-up`; import paths must match.

Contributions via Issues and Pull Requests are welcome. Please make sure `make verify` and tests pass locally or in CI before merging.
