# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Persist the per-case pass counts of `skill-up run --iteration N` (N > 1) as
  `stability.json` in the workspace root next to the `iteration-N/`
  directories. Each case records how many of its samples passed (k of n) plus
  the full status distribution, so later tooling such as `compare` can read
  the samples from disk instead of re-deriving them from the terminal summary
  (#431). The classification rules of `compare` are unchanged.

## [0.17.0] - 2026-12-08

### Security

- Upgrade the pinned Claude Code CLI to 2.1.251 in model E2E dependencies
  and the GitHub Action runner image to address CVE-2026-88968
  (GHSA-5xjx-9qx6-jcrv).

### Added

- Add opt-in named metrics for script judges on the local `none` runtime.
  A `judge.metrics` registry declares required scores, minimum thresholds and
  evidence requirements; scripts return invocation-bound JSON through
  `EVAL_METRICS_RESULT_PATH`. Validate payloads and individual metric slots,
  retain independently valid scores, and persist metrics and execution
  metadata in JSON reports and per-case evaluation records for single and
  grouped judges. Missing scores are not fabricated as zero, and timeout
  provenance remains visible when valid scores are recovered (#347).

- A mocked MCP tool in a fixture's `tools` map can return a failed tool call.
  `is_error: true` sends the tool's `response` with MCP's `isError: true`, so
  a case can check how a Skill handles a tool that ran and failed. The field
  is optional; `tool_responses` entries keep succeeding (#357).

- Record the agent that graded each `agent_judge` case in its `judge_context`:
  the `engine`, plus the `provider` and `model` that skill-up forwarded to it. A
  value skill-up did not forward is omitted, so a Codex judge given a model
  override without a provider override is written with `model` and no
  `provider`. `observed_model` is added only when the adapter captures a model
  reported by the engine; when it is absent, the model that ran is unknown. A
  judge configured with the evaluated agent's own model grades its own output
  and tends to favor it; until now the grading output did not say which model
  graded the run (#364).

- Report per-rule gate failure and timing evidence in `summary.json`,
  `benchmark.json` and human summaries. Every gate that trips now retains its
  rule identifier, expected state and the candidate value that tripped it, so
  users can inspect gate rejections without re-running with `--verbose` (#371).

### Fixed

- Support agent judge runs on machines where the default shell is `dash` or
  another strict POSIX shell that does not implement `pipefail`. The prompt
  delivery shim now uses POSIX-standard pipeline constructs, allowing script
  evaluations to succeed on Debian-family Linux distributions (#379).

- Tolerate unresolvable workspaces when classifying relative skill install
  targets on Windows. When `filepath.EvalSymlinks` fails on an NTFS directory
  junction, classify the target against the lexical workspace root rather than
  aborting the installation (#383).

### Changed

- Mark `claude-code` provider support as verified for the `none` and
  `opensandbox` runtimes following qualification against the 2.1.x CLI release
  line (#388).
