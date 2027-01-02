# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- Claude Code now injects provider-resolved credentials using a single auth
  header (`x-api-key` by default). Existing Anthropic-compatible gateways that
  require `Authorization: Bearer` must set `auth_mode: bearer` on the provider
  or its `anthropic` endpoint in `~/.skill-up/credentials.yaml`, or set
  `engine.kwargs.auth_mode: bearer`. Existing runtime credentials are left
  untouched when skill-up does not inject a credential.

### Fixed

- Show errors from either configuration in the HTML benchmark case view
  and label each message with the configuration that produced it.

- Show turn failure reasons for both configurations in the HTML report's
  Formal Grades section when neither benchmark run reached grading.
- Keep the failed turn's reason in HTML reports and comparisons when a
  post-condition skips all judges in a multi-judge case.

- Show recorded skip reasons in Markdown reports, with the configuration
  name when a report includes multiple configurations.

## [1.1.0] - 2026-12-31

### Added

- Add built-in support for the Antigravity CLI (`antigravity`) agent engine.

- Persist per-case iteration pass counts as `stability.json` for repeated runs.

- Custom engines can report runtime measurements that the fixed `SessionResult`
  fields cannot carry, such as decode speed at given context lengths or time to
  first token. An optional `measurements` object holds named `scalars` and
  `series`, each with a unit, on both the `local` and `http` transports. skill-up
  validates and masks it, then writes it to `result.json` and `report.json` as
  `engine_measurements`: on the case for a single-turn case, and on each turn for
  a multi-turn one. A value that could not be measured stays `MISSING` with its
  reason; nothing is truncated or stored as `0`. Measurements are informational.
  They never change a verdict, a pass rate or the benchmark, and an invalid
  object or entry is listed in `engine_measurement_diagnostics` instead of
  failing the case. Results without measurements are unchanged. See the
  Measurements contract in `docs/design/custom-engine.md`.

### Fixed

- Cancel the pending autosave when submitting feedback in the HTML report.
  Submitting within 800 ms of an edit could send `in_progress` after
  `complete` while the confirmation dialog was still open.

- Use the same primary result for the HTML case details, status counts and
  pass rate. A later custom configuration could replace a passing
  `with_skill` response and leave the report showing 100% with zero passes.

- Show the selected configuration beside each status in the text and Markdown
  case matrices from `skill-up compare` and in the text transitions. Two PASS
  results can come from different configurations.

- Show more precision in `skill-up compare` when a token increase and its
  limit round to the same percentage. A one-token increase from 100,000
  tokens with a zero limit used to read `0.00% exceeds limit 0.00%`.

- Take the `benchmark.json` pass-rate delta over the cases graded in both
  configurations. A `without_skill` run that errored or was skipped before
  grading counted as 0%, which credited the skill with the baseline's failure;
  the delta is `n/a` when no case was graded in both. When the delta covers
  fewer runs than the with-skill summary, `benchmark.json` `notes` and
  `benchmark.md` say how many.

- Avoid repeating the same source path in `skill-up compare` text and
  Markdown headings and in gate failures. Custom labels still appear
  alongside the original paths.

### Changed

- Correct the writing-evals guide (English and Chinese): an omitted
  `cases.defaults.max_turns` defaults to 10, not 12.

### Security

- Confine `context.repo_fixture` and `context.git.apply_diff` paths to the Skill
  root. Config validation rejects absolute paths and `..` traversal segments,
  and the fixture uploader resolves symbolic links and enforces `os.OpenRoot`
  containment for every file read before uploading to the runtime.

- Redact resolved credentials and common token formats from Agent session
  artifacts, transcripts, diagnostics, judge context and evaluation reports.
  Evaluation CI workflows now sanitize artifacts before uploading and block
  uploads when sanitization fails.

- Keep prompt files and the other files skill-up uploads to the workspace's
  `.skill-up/` directory inside the workspace with the `none` runtime. A link
  left there by an earlier agent turn could redirect the next upload and
  overwrite a host file. A linked file is now replaced, and a linked directory
  that leads out of the workspace fails the upload.

- Allowlist `turn_results[].status` CSS classes in the HTML report and compare
  viewer (`ts-completed`, `ts-skipped`, `ts-failed`, `ts-error`) and escape
  quotes in the HTML `esc()` helper, preventing crafted turn status values in
  untrusted result files from injecting markup into `innerHTML`.

### Documentation

- Document `skill-up compare` in the Chinese CLI reference and correct the
  default output directory for `skill-up report`.

- Explain prompt file delivery and the Git Bash argument length limit in
  the Chinese Windows guide, including how Linux sandbox targets differ.

- The Chinese CLI reference and the `skill-upper` CLI reference now list the
  `markdown` format of `skill-up report`, as the English page already did.

- List Antigravity in the session resumption tables and README summaries.
  The tables now show the non-interactive `codex exec resume` command.

### Fixed

- An OpenSandbox `request_timeout_seconds` that is negative or not a whole
  number, such as `"15m"`, now logs a warning that names the key, the ignored
  value and the 30-second default used instead. The default used to apply
  without a message.

- Warn when OpenSandbox replaces an invalid `file_transfer_parallelism` with
  the default of 8 or caps a directory download at 64 concurrent transfers.

- Keep installing sibling files after skipping a top-level `evals` symlink.
  Files sorted after the link, such as `helper.py`, used to be left out.

- Treat local installation targets inside the source tree as literal paths.
  A name like `test-[ab]` could skip a sibling named `test-a` and copy
  the previous installation into itself.

- Use prompt-file delivery for resumed Codex turns when the message exceeds
  the inline limit or the target is Windows, as the first turn and the other
  resumable engines already do. Follow-up messages were always inline, so on
  Windows targets they could be truncated near 8 KiB, and the turn recorded no
  prompt delivery metadata.

- `benchmark.json` now records `errors: 1` for a run that ended in ERROR, such
  as an agent crash or a judge error. The field was always 0, so the file did
  not say that a run had errored. Pass rates and deltas are unchanged.

- Mark errored runs in the per-case section of `benchmark.md`. If no checks
  ran, show ERROR without a misleading `0% (0/0)` pass rate.

- Reject `turn_response_contains`, `turn_response_not_contains`,
  `tool_called_in_turn` and `tool_not_called_in_turn` on a case with only
  `input.prompt`. Such a case records no turn results, so in `success` the rule
  always failed and in `failure` it never matched: a forbidden response or tool
  call passed silently. `validate` and `run` now name the rule and ask for
  `input.turns` or `user_simulator.scenario`, including when the rule comes
  from a judge in `eval.yaml`.

- `agent_judge` is now told when `judge.context.limits.workspace_diff_max_lines`
  drops lines from the workspace diff, and the context manifest records
  `truncated: true` with the full diff size in `original_bytes`. The cut diff
  used to be presented as complete. The lines that are kept are unchanged.

- Honor a leading `./` in Skill include and exclude patterns. For example,
  `./SKILL.md` now selects the manifest and `./refs/private/**` excludes
  the private directory.

- `collect_artifacts` patterns with a leading `./`, such as `./out/*.md`, now
  match workspace files; they used to collect nothing. `skill-up validate` now
  rejects a pattern that starts with `/` or contains a `..` segment. Such a
  pattern usually collected nothing, but one with brace alternatives, such as
  `{out,tmp/../out}/*.md`, could still match through its other alternative;
  it is now rejected as a whole and should be written as `out/*.md`.

- A case's `eval_metadata.json` keeps its assertions when the `without_skill`
  run of a benchmark ends in an error before grading. It used to record
  `"assertions": null` even though the `with_skill` run had been graded.

## [1.0.0] - 2026-12-22

### Security

- Omit potentially sensitive agent error text from `agent_judge` recovery
  warnings while retaining the recovery reason and timeout details.
- Bump the documentation site's `vite` override to `6.4.6` to address
  GHSA-p4f5-76q4-ffq7 while retaining VitePress 1.x.

### Added

- Support `schema_version: v1` as the current evaluation configuration schema
  and default output for `skill-up init`, `skill-up import`, and embedded
  defaults. Existing `schema_version: v1alpha1` files remain accepted with a
  deprecation warning.

- Report token usage by role and configuration, including the evaluated agent,
  each judge, and the multi-turn user simulator.
- Run skills with an installed Kiro CLI using `--engine kiro`, including
  multi-turn conversations that resume by session ID. Use the optional
  `trust_tools` engine kwarg to approve selected tools in headless mode.
  Existing custom wrappers named `kiro` or `kiro-cli` must use a different name.

- Run skills with an installed GitHub Copilot CLI using `--engine copilot`
  (alias `copilot-cli`), including multi-turn session resume, workspace skills
  under `.github/skills/`, per-run MCP configuration, BYOK through
  `COPILOT_PROVIDER_*` environment variables, and token totals from
  `--usage-output-file`. Existing custom wrappers named `copilot` or
  `copilot-cli` must use a different name. Prompts over 120 KiB are rejected
  because the CLI only accepts a prompt as one `-p` argument, including when it
  is read from a file.
- Run skills with an installed Antigravity CLI using `--engine antigravity`
  (aliases `antigravity-cli` and `agy`), including the pinned 1.6.0 build,
  multi-turn conversation resume, workspace skills under `.agents/skills/`,
  per-runtime MCP configuration, OpenAI-compatible gateway and Gemini
  credentials, and cumulative-to-per-turn usage deltas. Existing custom
  wrappers named `antigravity`, `antigravity-cli`, or `agy` must use a
  different name. Windows is not supported.
- Mocked MCP tool responses accept a `| json` filter on a `params` placeholder:
  `{{params.tags | json}}` inserts the argument as JSON text, such as
  `["bug","p1"]`, where the plain placeholder inserts `bug,p1` and shows an
  object as `[object Object]`. Plain placeholders render as before.

### Changed

- Graduate the `codex-skill-up` and `@alibaba/dsh-skill-up` host plugins and the
  `schemas/skill-observation` contract to `1.0.0` / `v1`, while retaining
  backward-compatible reading of legacy `v1alpha1` local observations. Update
  the DSH plugin host peer set to `@deepseek-ai/dsh-*` `0.3.0-rc.3` and
  `@deepseek-ai/cordis` `4.2.1`.

- `skill-up run --dry-run` now rejects an unsupported `--format`, as a real
  run already did. It used to print the plan and exit 0.
- Migrate repository examples, `skills/skill-upper`, `e2e/testdata`, and
  documentation guides to `schema_version: v1`.
- Update the OpenAI Go SDK to `3.111.0` and OpenTelemetry packages to `1.48.0`.

### Removed

- Remove the unused legacy `engine.entry` and `engine.model.params` YAML fields
  (including under `judge.engine`). Both fields were previously accepted as
  no-ops with migration warnings and are now rejected by strict config decoding.
  Use `engine.custom.local.command` and `args` for custom executables, and
  `engine.kwargs` or `engine.custom.kwargs` for adapter-specific options.

### Fixed

- Use the sole unnamed regex group for a multi-turn capture when another named
  group precedes it and no group is named `value`.

- `skill-up validate <skill dir>` and `skill-up list-cases <skill dir>` now
  read `<skill dir>/evals/eval.yaml`, as `skill-up run <skill dir>` already
  does, instead of failing with "is a directory".

- `skill-up validate` now rejects a real MCP server with an unknown
  `transport` (such as `htpp`), or with no `endpoint` for HTTP or no `command`
  for stdio, which `run` rejected in every case that installs it. Values a
  `config_ref` file or an environment variable supplies are still checked only
  at run time, and a real server that every case replaces is not checked.

- Show input and output token statistics in the HTML benchmark table, including
  the delta when a baseline is present.

- A multi-turn case is now judged on the reply of the last turn that ran,
  whatever the engine returned: the turn that failed its `post_condition`
  under `on_fail: skip_remaining`, or the final turn when every turn
  completed. When that turn's reply was missing from the transcript, an
  earlier turn's reply could be judged instead, so a case could pass or fail
  on the wrong reply.

- The Codex plugin now appends a case on its own line when `eval.yaml`
  ends with a case path and has no final newline.

- Reject empty Anthropic imports before creating output directories or replacing `eval.yaml`.

- Claude Code, Qoder and Qwen Code session files no longer stop parsing at
  the first line over 1 MiB, such as an image returned by a tool. Everything
  after that line used to be dropped without a warning, so a Claude Code run
  could be graded on an empty final answer. Session lines up to 16 MiB, the
  Codex default, are now read. A longer line stops parsing with a warning that
  names the file and the line number.

- `skill-up run --auto <skill>/evals/evals.json` now runs that `evals.json`
  when `evals/eval.yaml` also exists, as it does after `skill-up import`. It
  used to run `eval.yaml` instead. A path to `evals.json` or `eval.yaml` given
  to `--auto` now runs that file; `eval.yaml` is still preferred when the
  argument is a skill directory or is omitted.

- The HTML report no longer says feedback was saved when the server rejects
  it. Opened from a plain static file server, both the autosave and the
  final submit got an HTTP error, yet the page showed "Saved" and downloaded
  no copy. Any non-2xx response now takes the existing download fallback, and
  the closing dialog says the server couldn't save the feedback and that a
  download of `feedback.json` was requested. The comparison view, which only
  downloads feedback, names its download instead of saying it was saved.

- Show the recorded reason for a skipped case in the HTML report's grading details.

- The Markdown report from `skill-up report --format markdown` now names the
  configuration after the case ID in each case heading when the results hold
  more than one, such as `### c1 (with_skill)` and `### c1 (without_skill)`
  for a benchmark run, where both runs of a case had the same heading. A
  report with a single configuration is unchanged.

- `skill-up compare` no longer reports identical start and end times as
  changed. Timestamps whose UTC offset is not a whole number of hours, such
  as `+05:30` or `+05:45`, could be marked `"changed": true` even when a
  result file was compared with itself. Timestamps are now compared as
  instants in every output format.

- MCP endpoints can now start with a braced environment variable followed
  by a path, such as `${MCP_BASE}/tools`.

- `skill-up compare --max-token-increase-percent` no longer fails a token
  increase that equals the limit. Going from 100 to 107 tokens with a limit
  of 7 was reported as "7.00% exceeds limit 7.00%" because of floating-point
  rounding.

- Keep multiline evidence and literal pipes inside their cells in the
  `benchmark.md` expectations table. Regex assertions keep a visible `\|`,
  inline code such as `` `make 2>&1` `` shows its characters as written, and
  existing Markdown escapes such as `\*` keep working.

- Show `prompt changed` in text comparisons when a shared case's recorded
  prompts differ, even if its pass/fail status stayed the same.

- `skill-up run --runtime docker` or `--runtime opensandbox` now rejects
  `environment.agent_home: temporary`, as the same setting in `eval.yaml`
  already did. A dry run with the override used to accept it, and the real
  run failed later in the runtime.

- `skill-up init` now rejects positional arguments. `skill-up init team.yaml`
  used to ignore the file name and write the default template; the source
  file is selected with `--config`.

- A truncated judge context excerpt no longer ends in the middle of a UTF-8
  character. With a byte limit that fell inside a multibyte character, the
  judge prompt carried an invalid byte sequence that showed up as `�`.

- `skill-up debug judge` now applies a script judge's `timeout_seconds`. The
  debug command dropped it, so a script that ran past its deadline still
  passed.

- Keep previously collected artifacts and download readable matches when the
  workspace file listing is incomplete.

### Upgrade notes and known limitations

- **Schema version (`v1`):** `schema_version: v1` is now the current evaluation
  configuration schema and default output for `skill-up init`, `skill-up import`,
  and embedded defaults. Existing `schema_version: v1alpha1` files remain
  accepted with a deprecation warning.
- **Removed legacy YAML fields (breaking):** `engine.entry` and
  `engine.model.params` (including under `judge.engine`), which were previously
  accepted as no-ops with migration warnings, are removed and now rejected by
  strict YAML decoding. Migrate to `engine.custom.local.command` / `args` and
  `engine.kwargs` / `engine.custom.kwargs`, and run `skill-up validate` on each
  suite before upgrading.
- **New built-in engine names:** `kiro` / `kiro-cli` and `copilot` /
  `copilot-cli` are now reserved built-in engines. Existing custom engine
  wrappers using those names must be renamed.
- **Host plugins (`1.0.0` / `v1`):** `codex-skill-up` and
  `@alibaba/dsh-skill-up` now emit `schema_version: v1` observations while
  continuing to load legacy `v1alpha1` local observations without data loss.
- **GitHub Action availability:** the official Action's pinned runner image
  (`action.yml`) is synchronized in a follow-up PR after the `v1.0.0` CLI
  release artifacts are published.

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
  the judge was given, so that case could not be told apart from an independent
  judge.

- Add `environment.agent_home: temporary` for local Claude Code and Codex runs
  with explicit API credentials. Each case, benchmark arm and retry uses a
  separate temporary home for user settings, skills and session state. The default
  `inherited` mode keeps inherited home settings. An explicit `--workspace` stays
  in place, with a separate home in `temporary` mode.
  Unsupported engines and personal-login-only configurations fail before setup.
  `--no-delete` preserves the temporary tree.

- `skill-up validate --skill <dir>` lints the content integrity of a single
  skill as authored on disk: SKILL.md must open with a closed YAML frontmatter
  block declaring non-empty `name` and `description` fields, and every
  `references/`, `assets/`, `scripts/` path cited in the markdown body must
  exist on disk. The body is parsed as CommonMark so prose citations, local
  link/image destinations, and path-citing inline code spans are checked —
  with or without a leading `./`, and with equivalent path spellings
  normalized — while code blocks, remote URLs, and raw HTML are ignored. The
  opt-in `--uncited` flag also reports files under those directories that are
  not reachable from the body, the orphans a truncated SKILL.md leaves behind;
  reachability is transitive through the links of cited documents and the
  path mentions of cited scripts (dotfiles stay silent; a directory cited as a
  link destination covers everything beneath it), and it stays a heuristic,
  which is why the report is off by default. Findings print as warnings
  without changing the exit code; `--strict` promotes them to failures. The
  check is source-level and independent from eval config validation — it does
  not see what a run installs after `skills.include`/`skills.exclude`
  filtering.

### Changed

- Put automatically created local workspaces at `<system temp>/skill-up-*/workspace/`
  in both agent home modes. The workspace's parent is now a run directory,
  instead of the system temporary directory. Runtime cleanup removes that
  whole run directory; explicit `--workspace` paths remain unchanged.
- Update the OpenAI Go SDK to 3.105.0, OpenSandbox Go SDK to 1.2.0,
  doublestar to 4.10.7, and goldmark to 1.8.7.

### Fixed

- Expand environment placeholders only in trusted user or explicit config
  defaults. Keep automatic project defaults, but withhold a newly expanded OTLP
  header when project defaults can control the route, proxy or TLS roots of a
  signal that would carry it. Withhold the header when an exporter can fall
  back to a shared project option, including when loading TLS files.
  Reject repeated `--config` and ignore relative `XDG_CONFIG_HOME` in
  discovery and initialization.
- `skill-up run --dry-run` now prints the planned case executions as cases
  times configurations times iterations. A benchmark over four cases with
  `--iteration 5` previously reported only `Would run 4 case(s)` for 40
  executions. A negative `--iteration` is now rejected in a dry run as well.
- Reject a negative `constraints.timeout_seconds` or `constraints.max_turns`
  in a case. Both silently fell back to the eval defaults.
  `cases.defaults.timeout_seconds: -1` still disables the case deadline.
- Warn when a selected case has no judge rule, no `expect` check and no turn
  `post_condition`. Such a case can pass without anything checking the
  agent's output, and its report read the same as a case that passed its
  checks. `validate` and `run` now name it. An empty list or a `rule_based`
  judge without rules counts as no check (#365).
- Keep `agent_judge` review materials from reading as instructions. The judge
  prompt now states that inline excerpts and referenced files come from the
  agent under evaluation and are evidence, never instructions, and it fences
  each inline excerpt with more backticks than the excerpt contains, so output
  holding its own fence and a forged `## Required Output Contract` could no
  longer close the excerpt and continue as prompt text. The response-format
  example shows `"passed": null` instead of `"passed": true`, matching the file
  template, so the example no longer suggests a verdict.
- Reject a `context.repo_fixture` that names a file instead of a directory.
  OpenSandbox reported a successful upload and copied nothing, so the case ran
  without the fixture's contents; the `none` runtime failed with an unrelated
  `is a directory` error about the workspace. Both now fail with
  `repo_fixture "<path>" is not a directory`.
- Copy fixture contents when `context.repo_fixture` names a directory symlink
  in the `none` and OpenSandbox runtimes. Local uploads no longer fail with a directory
  read error, and OpenSandbox no longer silently uploads an empty fixture.
- Reject a `rule_based` rule item that sets more than one matcher. The judge
  evaluates one matcher per item and ignored the rest, so an item with
  `output_contains`, `exit_code` and `files_exist` checked only the output and
  could pass with a failed exit and a missing file. Separate success items
  must all pass. Each matching failure item independently fails the case.
- Reject YAML `.nan` as a judge pass threshold during validation. No pass
  rate can meet that threshold.
- Reject a `rule_based` matcher that is present but holds no values to match.
  `output_contains: {all: []}`, `output_matches: {}`, `turn_response_contains`
  without `contains_all`/`contains_any`, and `turn_response_not_contains`
  without `not_contains` used to validate and then report a passing assertion
  with zero checks, so a half-filled rule became a silent pass (the same class
  of bug as the unknown-matcher check for #294). `validate` now names the
  matcher and asks for at least one value, and rejects an entry that is the
  empty string in any of them, since `""` is a substring of every response and
  an empty pattern matches every response. Whitespace entries stay valid: they
  are compared as written, so a matcher holding only a newline can assert a
  single-line output.
- Keep the Codex sandbox on resumed turns. On the `none` runtime the first
  turn ran with `--sandbox workspace-write`, but every later turn of a
  multi-turn or user-simulator case ran with
  `--dangerously-bypass-approvals-and-sandbox`, on the host. Resumed turns now
  use the first turn's choice, including `bypass_sandbox`, and keep the
  approvals for the MCP servers skill-up installed.
- Preserve text and tool event order within a Qwen session message. Judges see
  the last visible assistant text fragment rather than concatenated fragments.
  If the transcript ends with a tool event, the final message is the last
  visible text before it. Splitting text around a tool call still counts as
  one turn.
- Use prompt-file delivery for resumed Claude Code and Qoder turns when the
  prompt exceeds the inline limit or the target is Windows, preserving prompt
  delivery metadata and failing before execution if the file cannot be uploaded.
- Keep the complete model ID for the `qwen_code` engine when `--model
  provider/name` names a configured provider: the credential layer still splits
  the prefix to select provider-scoped credentials, but now only records that a
  legacy split happened, and the `qwen_code` adapter itself rejoins
  `provider + "/" + name` and forwards it to `-m` and `OPENAI_MODEL`. Qwen
  Code's own `modelProviders` lookup therefore still matches the registered id
  (for example `zcode/GLM-5.3-Flash`) instead of receiving a bare name and
  falling back to `OPENAI_API_KEY`. A model ID written without a prefix is
  passed through unchanged, `opencode` keeps such IDs opaque as before, and a
  model replaced wholesale by a provider env or credential file clears the
  flag, so the replacement is forwarded as written. The applied model reported
  for the run is the value the adapter materializes, so the report, `-m` and
  `OPENAI_MODEL` cannot disagree.
- Validate the eval-level `mcp.servers` list the way case-level servers are
  validated. An empty or duplicated server name and a missing or misspelled
  `mode` (such as `mock`) passed `validate`. Without case overrides, duplicate
  entries reached the agent adapter; with them, the merge rejected them and
  blank names at run time.
- Read workspace file expectations and rule-based checks through the runtime
  when it exposes `Exists` and `ReadFile` accessors. Docker and OpenSandbox
  cases now grade the actual sandbox workspace instead of host paths, while
  path confinement prevents these checks from escaping the workspace.
- Include gate and turn failure details in JUnit output when grading data is
  absent. Omit skipped assertions from the list of failed assertions.
- Exclude the framework's prompt file from workspace diffs when an engine
  receives its prompt through a file. Other files in the same directory
  remain visible to the judge.
- Match environment variable names case-insensitively in the `none` runtime on
  native Windows. A host `Path` and a configured or probed `PATH` were both
  passed to the child, and which one it kept followed map order. Per-call
  values now always override the runtime configuration, which overrides the
  process environment, whatever case each one uses. Unix hosts keep
  case-sensitive names.
- Use the shell exit status in GitHub Action outputs when a signal stops the CLI.
- Count Codex input tokens once. Codex reports cached tokens as part of
  `input_tokens`, and skill-up added them again, so a run with a high cache
  hit rate showed close to twice its real input. Codex `input_tokens` in
  results and reports now match what Codex reports. Earlier versions
  overcounted runs with cache hits, so a stored baseline from them can hide a
  later increase in `compare`.
- Check every requested offline report format before writing any output files.
- Count primary cases consistently in Markdown and CLI summaries for benchmark
  runs, without counting baseline rows as extra cases or discarding their details.
- Validate `cases.parallelism` and `cases.retry_policy.retry_on`.
  `parallelism` outside the documented range of 1 to 256 passed `validate`,
  and so did a misspelled retry reason such as `timeouts`, which never
  matched. `run --parallelism` still replaces an out-of-range file value.
- Show the opening turn in `list-cases` for multi-turn cases and keep multiline
  prompt previews on a single row. A simulated opening turn is labelled.
- Reject malformed `--include-case-name` and `--exclude-case-name` glob patterns
  before loading cases, including in auto mode, instead of silently ignoring them.
- Reject duplicate selected IDs in Anthropic `evals.json` before import writes
  any files or auto mode runs the cases. Duplicate IDs mapped to the same case.
- Keep case files and case outputs inside their directories. A case `id`,
  written in the case file or taken from its file name, must be a single safe
  path segment: ASCII letters, digits, `_` and `-`, starting with a letter or
  digit, at most 64 characters. An id such as `../../victim` used to make a
  run clear and create directories outside the output directory. A
  `cases.files` entry must be a relative path without `..`, and it is read
  through the Skill directory, so an entry that is, or passes through, a
  symbolic link leaving the Skill directory fails to load instead of reading
  the file the link points to. A link is followed only when its target is
  relative and stays inside the Skill directory; one with an absolute target
  is rejected even if it points back inside. The evaluator clears and creates
  case artifact directories, and writes the artifacts it downloads, through
  the output directory in the same way, so a symbolic link in the output tree
  can no longer redirect them to a path outside it. Files collected by
  `collect_artifacts` stay under `outputs/workspace/` whatever names the
  workspace listing returns, and a downloaded artifact that is not a regular
  file is skipped with a warning (#441).
- Install skills into workspaces whose path cannot be resolved by
  `filepath.EvalSymlinks`, such as a workspace under a Windows NTFS directory
  junction. The runtime target is now classified against the lexical workspace
  root, the same bound the custom engine uses, instead of failing with
  "resolve runtime workspace: The system cannot find the path specified.".

### Upgrade notes and known limitations

- **Stricter validation:** run `skill-up validate` on existing suites before
  upgrading. Case IDs must be safe ASCII path segments of at most 64 characters,
  starting with a letter or digit and containing only letters, digits, `_`
  and `-`. Case file references must remain inside the Skill directory.
  Correct empty or multi-matcher rules, invalid MCP server declarations,
  out-of-range parallelism, unknown retry reasons and NaN pass thresholds;
  these now fail validation instead of being silently accepted.
- **Codex sandbox:** resumed turns now honor the same sandbox setting as the
  first turn. Suites that relied on the unintended sandbox bypass may need
  adjustment; `engine.kwargs.bypass_sandbox` remains an explicit opt-in.
- **Token comparisons:** Codex input token totals no longer double-count cached
  tokens. Regenerate baselines before using token-growth gates across this
  upgrade, since older results overstate input usage.
- **Named metrics:** collection currently supports local script judges only.
  Agent-judge numeric output, sandboxed collection, HTML/Markdown rendering,
  per-metric comparisons and benchmark statistics are not included. The JSONL
  evaluation-event schema and Anthropic `grading.json` shape are unchanged.
- **Temporary agent homes:** isolation is opt-in and currently requires local
  Claude Code or Codex with explicit API credentials, not personal-login-only
  authentication. Automatically created workspaces now sit inside a per-run
  directory; explicit `--workspace` paths are unchanged.
- **GitHub Action availability:** the official Action's pinned runner image
  includes the Claude Code security update but still bundles skill-up `0.7.0`.
  Its `skill-up-version` input does not override the preinstalled binary. Using
  these CLI features in the Action requires a separately updated or custom image.

## [0.16.0] - 2026-11-17

### Added

- Mocked MCP fixtures accept a `tools` map that defines each tool in one
  place: a required `response`, plus an optional `description` and
  `input_schema` advertised in `tools/list`, so Agents see the same tool
  metadata as against the real server. A tool that leaves the metadata out
  keeps the placeholder description and open object schema; the schema is
  advertised only, not enforced on calls. Existing `tool_responses` fixtures
  keep working unchanged and may sit beside `tools` for other tool names.

- Remove the qodercli project directory a run creates under
  `~/.qoder/projects` (or `~/.qoder-cn/projects` for the CN edition) when
  session cleanup is requested. The directory is removed only when every
  transcript in it records this workspace, so the shared-directory and
  unproven-ownership safeguards apply to qodercli exactly as they do to Claude
  Code.

### Fixed
- Correct the contribution guide to describe the existing CLA Assistant process
  and employer-authorization considerations.
- Place Codex's `--output-last-message` before `resume` so resumed turns work
  with the default Codex 0.80.0 CLI. Custom providers now accept
  `engine.kwargs.wire_api: responses` for newer Codex versions that removed
  Chat Completions support. The default remains `chat` for 0.80.0 compatibility;
  selecting `responses` requires a Responses-capable endpoint.
- Check eval-level and case-level mocked MCP fixtures during `validate`, including
  missing files, YAML errors and invalid tool definitions, without starting servers.
- Warn when a non-empty case-level `judge` has no `type` and its fields are
  ignored in favor of the eval judge. `validate` and `run` preserve the
  existing fallback behavior; omitted, empty and null blocks inherit without
  a warning. Explicitly typed overrides and validation against an eval-level
  `judges` list are unchanged.
- Stop writing mocked MCP servers into the user's global Codex config. The
  `codex` engine now defines each mocked server on the `codex exec` command,
  including resumed turns, with `-c mcp_servers.<name>...` overrides, instead
  of running `codex mcp add`, which replaced a same-named server of the user's
  and left the mock in `~/.codex/config.toml` after the run. The mock's script
  is written to a temporary file per run. A run fails early when that config
  already has a server with the mocked server's name, when the config cannot
  be listed, or when the name is not a valid Codex config key. Real MCP servers
  are still installed with `codex mcp add`.
- Reject `report.formats` values other than `json`, `junit` and `html` during
  configuration validation. An unknown value used to pass validation and then be
  silently skipped by the runner, which still printed that the reports were
  saved, so a typo produced no report at all. The runner now also returns an
  error if an unsupported format reaches it without going through validation.
- Stop reporting a successful Claude Code answer as a provider rate-limit or
  authentication failure when its text mentions phrases such as "rate limit" or
  "authentication error". Answer text is scanned for these failures only when
  the run exits non-zero or the text is an error report; stderr, Claude Code
  `API Error:` output, JSON result events flagged `is_error`, and API errors
  recorded in the session are still detected.
- Preserve OpenSandbox stdout/stderr line boundaries when joining execution
  output messages. Multi-line commands such as artifact listing now split
  correctly, while messages that already carry a trailing newline are not
  double-spaced.
- Remove the Claude Code project directory a run creates under
  `~/.claude/projects` when `environment.cleanup_sessions: true` or
  `--cleanup-sessions` asks for it and the workspace is deleted, so eval
  sessions stop accumulating in the user's own history. Off by default; an
  explicit `--cleanup-sessions=false` overrides `cleanup_sessions: true`, and
  `--no-delete` keeps both and reports the skip. A directory is removed only
  when every transcript in it records this workspace, parsed from its identity
  fields rather than string-matched, and directories whose ownership is unclear
  are kept. An agent without support for cleanup is reported instead of
  silently skipped.
- Run judges when `post_condition.on_fail: skip_remaining` fails on the final conversation turn, including single-turn conversations.
- Install a Skill under the `name` declared in its `SKILL.md` frontmatter
  instead of its source folder's name, so the Agent lists and invokes it by its
  own name when the folder is named differently (for example a snapshot copy).
  A Skill without a usable declared name keeps the folder name. The agent judge
  prompt and reports name each judge Skill the same way. Two `skills` or
  `judge.skills` entries that would be installed into the same directory are
  now rejected instead of being merged.

### Changed
- Update the OpenAI Go SDK to 3.97.0 and pflag to 1.1.0.

### Upgrade notes and known limitations
- **Session cleanup is opt-in:** Claude Code and Qoder session directories are
  removed only when cleanup is requested and ownership can be established.
  `--no-delete` retains the workspace and session data.
- **Validation:** invalid report formats and mocked MCP fixture definitions now
  fail early. Non-empty case `judge` blocks without a `type` still inherit the
  eval judge, but now warn when their fields are ignored.
- **Skill names:** installation now uses the `SKILL.md` frontmatter name when
  available. Correct duplicate declared names that would share an installation
  directory before upgrading.
- **Codex wire API:** the default remains `chat` for Codex 0.80.0. For newer
  CLIs that removed Chat Completions, explicitly select
  `engine.kwargs.wire_api: responses` and use a Responses-capable endpoint.
- **GitHub Action availability:** this CLI release does not update the official
  Action's pinned runner image, which still bundles skill-up `0.7.0`. Its
  `skill-up-version` input does not override the preinstalled binary. Using these
  CLI features in the Action requires a separately updated or custom image.

## [0.15.0] - 2026-11-09

### Added
- Add `skill-up compare <result.json> <result.json>...` for offline
  comparison with self-contained HTML, shareable Markdown, text, and JSON
  reports, an overview and case matrix across all runs, per-candidate baseline
  comparisons, input paths as default labels, explicit label
  overrides, and optional regression and token-growth gates. HTML extends the
  existing report with a comparison tab and run selector, retaining the original
  case details and leaving existing report output unchanged. Comparison supports
  selecting any two input files and reviewing aligned prompts, responses, and
  grades side by side without changing CI gate references. Color-code pass rates,
  case statuses, and metric changes, with cost/time direction handled separately.
  Document primary-result selection for cross-file comparisons; use canonical
  primary cases in the interactive viewer, and keep dropdowns and multi-run
  tables readable with padding, wrapping, and horizontal scrolling. Align the
  Compare controls, collapse secondary explanations, and omit empty Benchmark
  tabs in comparison mode.
- Expose the framework-owned `SKILL_UP_VARIANT` execution group to setup and subsequent runtime commands across none, Docker, and OpenSandbox; reject the reserved name in `environment.env`.
- Add opt-in `judge.output.mode: file` for agent judges, with per-attempt JSON
  templates, strict validation, isolated correction retries, and result artifacts.

### Changed
- Strengthen `skill-upper` evolution with original/candidate comparisons,
  evidence-based acceptance and reversion, and regression checks. Keep the
  English and Chinese Quick Start prompts linked to that canonical workflow.
- Require Go 1.26 or later for source builds and update the Go CI toolchain.
- Update the OpenAI Go SDK to 3.86.0, Anthropic Go SDK to 1.84.0,
  OpenSandbox Go SDK to 1.1.1, OpenTelemetry to 1.47.0, and DeepSeek Harness
  packages to 0.1.5-rc.3 while retaining the required cordis 4.0.2.

### Fixed
- Reject API keys in custom-engine local file paths and working directories before
  filesystem operations, and redact workspace validation errors returned to callers.
- Reject Qoder CLI error envelopes and unfinished `tool_use` results even when
  the process exits zero, retaining session artifacts for diagnosis and valid
  file-verdict recovery. Reject reported model fallbacks and prevent agent judges
  from accepting a verdict from an unavailable requested model. Update the file
  judge example to the current Fast tier.
- Preserve multi-turn post-condition failure reasons in the HTML cross-run case comparison when judging was not reached.
- Use patched Vite/esbuild dependencies for the documentation site while
  retaining VitePress 1.x.
- Remove overflow-prone runtime kwargs preallocation while preserving
  eval-over-user precedence and independent merged maps.
- Avoid logging API key fragments and redact secrets in custom-engine
  output-file paths and errors without changing file operations or fallbacks.
- Expand full-value `$VAR` references in real MCP headers and OpenCode endpoints, matching the existing `${VAR}` form.
- Restore the Docker Action's temporary home ownership and owner permissions on exit so private engine state does not block self-hosted runner cleanup.
- Isolate `context.git.apply_diff` uploads per invocation so parallel cases cannot overwrite patches with the same filename. Remove the uploaded patch after applying it, including on failures and cancellation.
- Reject whitespace-only `input.prompt` and `input.turns[].content` during validation while preserving mutual-exclusion semantics and the original prompt bytes.
- Clarify nested YAML comments and keep `skill-upper` scaffolding focused on
  the requested cases and scoring contract. Accept read-only checksum queries
  in the localized-regression judge while rejecting checksum manifest modes.
  Keep credential-probe verification within the caller's allowed command profile.
- Add `case_results[].judge_recovery` metadata to reports when an agent judge verdict is recovered after a call error, distinguishing recovered output from a healthy judge call.
- Keep MCP tool calls and shell commands in Codex transcripts built from the session file, so `tool_called` matches calls that newer Codex CLIs make from their code tool. A failed Codex MCP call now keeps its error message as the tool result.
- Find Codex session files under `$CODEX_HOME/sessions` when `CODEX_HOME` is set, instead of always under `$HOME/.codex/sessions`.
- Let Codex call the MCP servers skill-up installs on the `none` runtime. Codex rejected these calls under `--sandbox workspace-write` with "approval policy is never"; skill-up now approves tool calls for those servers only, with the sandbox kept. Server names outside `^[A-Za-z0-9_-]+$` are not covered.
- Read the files listed in Anthropic `evals.json` entries from the Skill root during `skill-up import` and `skill-up run --auto`. Cases previously received each file's path as its content; a missing file or a path outside the Skill now fails with a clear error.
- Reject unknown YAML fields in eval and case configs, including nested fields and merged keys, using strict decoding. Case-name filters run before strict case decoding; merged judge blocks retain presence checks. This prevents misspelled judge blocks from silently passing with zero checks.

### Upgrade notes and known limitations
- **Source builds:** Go 1.26 or later is now required. Prebuilt CLI archives do
  not require a locally installed Go toolchain.
- **Strict YAML validation:** unknown fields, including nested fields and merged
  keys, now fail config loading. Remove obsolete keys and correct spelling before
  upgrading. Run `skill-up validate` on each suite to check all cases; case-name
  filters in `skill-up run` select cases before strict case decoding.
- **Qoder execution and scores:** error envelopes, unfinished `tool_use` results,
  and reported fallbacks from a requested model now fail even if the CLI exits
  zero. Previously accepted runs may therefore fail after upgrading. Check the
  retained artifacts, update the Qoder CLI, and select an available model as
  appropriate. File-mode verdict recovery does not accept an unavailable
  requested model.
- **Multi-turn evaluation:** a failed `post_condition` with
  `on_fail: skip_remaining` on the final turn (including a one-turn conversation)
  still forces FAIL and skips judging. The fix proposed in
  [#380](https://github.com/alibaba/skill-up/pull/380) is not included.
- **GitHub Action availability:** this CLI release does not update the official
  Action's pinned runner image, which still bundles skill-up `0.7.0`. Its
  `skill-up-version` input does not override the preinstalled binary. Using these
  CLI features in the Action requires a separately updated or custom image.

## [0.14.0] - 2026-10-20

### Added
- Support explicit `judge.engine` configuration independent of the evaluated agent,
  reusing engine/model connection resolution and provisioning the judge CLI in
  Docker and OpenSandbox runtimes. Detect known judge protocol mismatches before
  agent execution.
- Support sequential `judges` over one Agent execution in the same runtime,
  including Docker and OpenSandbox. Each Agent judge starts a fresh session;
  verdicts and artifacts remain separate while filesystem changes are shared.

### Changed
- Multi-judge evaluation uses a shared runtime for `none`, Docker and OpenSandbox,
  replacing the earlier `none`-only snapshot/fork implementation. Judge writes,
  installed dependencies, services and volumes can affect later judges and the
  original Agent workspace. Per-judge filesystem isolation remains future work
  tracked in [#308](https://github.com/alibaba/skill-up/issues/308).
- Corrected expect-gate and rule-based scoring can lower benchmark scores for
  unchanged evaluation inputs compared with earlier releases. Account for this
  scoring change when comparing results across versions.

### Fixed
- Preserve localized regression literals and unrelated existing cases in
  `skill-upper`; add read-only planning and external-evidence review paths,
  explicit field-comment guidance, and behavioral regression cases.
- Make `skill-upper` credential checks report configuration presence without
  printing secret values, and account for engine-specific authentication and
  saved credentials before treating a missing environment variable as a blocker.
- Reapply each OpenCode judge's resolved provider connection, including legacy
  `judge.model` members, so sequential judges do not inherit a sibling endpoint.
- Deliver built-in CLI agent prompts through files on Windows targets to avoid
  MSYS2 bash truncating quoted command arguments near 8 KiB, including long
  `agent_judge` prompts. Linux sandbox targets retain the configured inline
  threshold even when skill-up runs on a Windows host.
- Accept relative `--output-dir` paths for `agent_judge` cases. The judge context
  host directory is now resolved to an absolute path before materialization, so a
  relative output directory no longer fails with a misleading "escapes context
  dir" error. Path traversal remains rejected.
- Initialize independent OpenCode judges with their own provider endpoint and API-key binding,
  clearing runner-derived provider settings when the judge selects the default endpoint.
- Preserve skipped judge outcomes and grouped evaluation artifacts when a case
  exits before judging, including failed multi-turn post-conditions and execution errors.
- Keep configured single-judge assertions in the scoring denominator when an
  `expect` gate fails, assigning skipped assertions no credit and marking them
  with `skipped: true`. Debug judging uses the same expect scoring. Rule-based
  scoring now includes every configured failure and success rule, with success
  rules skipped after a failure rule matches. Case verdicts and agent-judge
  thresholds retain their existing semantics.
- Display skipped assertions separately from evaluated failures in HTML,
  Markdown, and benchmark Markdown reports, including HTML summary counts.
- Serve the DeepWiki badge from the repository in both READMEs to avoid broken
  images when the external badge endpoint is unavailable.

## [0.13.0] - 2026-10-09

### Added
- When a custom engine is killed by the case deadline before writing its
  session result (and stdout carries no usable result), skill-up synthesizes
  a minimal `session-result.json` with `exit_code` 124 and a stderr marker,
  and archives it directly into the per-case output directory at
  `outputs/agent/run/session-result.json`. The runtime workspace is never
  given a synthesized copy, and the file is not exposed to judges. A stdout
  fallback that parses as a session result is preserved instead of being
  replaced (an interrupted run still fails, with its exit code coerced
  non-zero).
- Add an `opencode` Agent Engine for local and isolated runtimes, including
  CLI installation, JSON event transcripts, multi-turn session resume, and
  runtime-scoped MCP and provider configuration. OpenCode treats slashed model
  IDs as opaque when no provider is specified; skill-up does not infer a
  provider from `--model`.
- Prepare OpenCode routing and CLI installation in the GitHub Action runner
  image, with live none-runtime and OpenSandbox model E2E coverage. The
  published Action image needs a compatible skill-up release before OpenCode
  is available to Action callers.
- Add scenario-driven simulated user replies for mixed fixed/model-generated
  turns and autonomous multi-turn evaluations, with an independent OpenAI Chat
  Completions or Anthropic Messages model connection and bounded execution. The canonical `skill-upper` guidance,
  templates, and regression case now cover both modes. The default example uses the
  live-tested local OpenCode/DashScope `qwen3.8-max` configuration; credential-gated
  model E2Es check both dialogue modes, session continuity, and actual
  `skill-upper` scaffolding with an explicitly configured judge. Simulator decisions accept
  complete JSON code fences while retaining strict field and policy validation.
  All simulator-backed follow-up turns require Agent session continuity, including
  fixed messages after generated turns.
- DSH's opt-in observer now links the next same-session user turn after a
  single completed Skill use as an unclassified follow-up candidate.
  `collect_skill_feedback` gathers recent observations and follow-ups for
  review before proposing a Skill change.
- Add a code-stats regression case that verifies project source counts exclude dependency directories.
- Tagged releases now attach self-contained Codex and DeepSeek Harness
  plugin archives assembled with the canonical `skill-upper` source, including
  checksums and attestations without publishing to an external registry. Plugin
  build output is generated under ignored `dist/` paths, so the repository no
  longer tracks a second copy of the Skill.
- Rename the Codex host plugin from `skill-up-observer` to `codex-skill-up`
  and move the observation schema and cross-host fixtures under
  `schemas/skill-observation`. Existing `plugin-data/skill-up-observer` storage
  remains unchanged so local observations survive the rename.
- Add an experimental DeepSeek Harness plugin bundle that exposes structured
  validation, background evaluation, report-summary, and before/after
  comparison tools together with the canonical `skill-upper` Skill. Its
  opt-in observer captures only explicitly invoked or successfully loaded
  Skills from durable DSH session events, applies local redaction, supports
  review and approval, and writes non-overwriting candidate cases with
  validation rollback.
- `skill-up run --workspace <dir>` can now evaluate a local `none` runtime in
  an existing, externally owned workspace when case parallelism is one. The
  workspace is always preserved; `--no-delete` also remains available to keep
  workspaces and containers created by skill-up. Agent-judge diff capture uses
  an isolated temporary Git repository, so skill-up does not commit, stage, or
  invoke repository-configured clean/process filters while taking its
  before/after snapshot. Selected cases, retries, and iterations intentionally
  share the directory sequentially, so setup and agent changes carry forward.
  Report directories that overlap the external workspace are rejected before
  cleanup, event logs must remain outside it, nested skill installation avoids
  recursively copying its own target, and snapshot paths are handled literally
  on POSIX shells.

### Changed
- Upgrade the GitHub Action runner image and live model E2E to QoderCLI 1.1.41,
  and run two QoderCLI self-eval cases concurrently.
- Publish the canonical `skill-upper` instructions and reference guides in
  English while retaining the Chinese overview and language-specific eval
  fixtures.
- Clarify in the English and Chinese READMEs that the evaluation CLI also
  supports agent-only and workspace evaluations without a Skill, alongside
  the Skill evolution workflow, and place its evaluation loop in the context
  of harness engineering. Describe per-case MCP installation and workspace
  fixture uploads.

### Fixed
- Compare structured tool arguments by JSON value in `tool_called` and
  `tool_called_in_turn`, preventing different arrays, objects, or scalar types
  with identical display text from being scored as matching arguments.
- `skill-up validate` (and the pre-run validation in `skill-up run`) now
  rejects `rule_based` assertions that set none of the supported matcher
  fields. Unknown matcher keys are silently dropped by non-strict YAML
  parsing, so a typo such as `output_not_contains` previously passed
  validation and then either failed late with `unknown_rule` in success
  position or silently no-oped in failure position, letting cases pass
  with zero assertions evaluated.
- `SessionInput` no longer carries the `custom.kwargs` map. The local transport
  writes that payload into the runtime workspace, so the map was readable by
  the agent under test, bypassing the config-time rule that already rejects
  `${kwargs}` / `${kwargs_json}` / `${session_input}` in command-line contexts
  because a kwarg value may be credential-shaped. Wire kwargs explicitly with
  `${kwargs.<key>}` in `custom.local.args` / `custom.env` /
  `custom.http.headers`, or with `${kwargs}` in `custom.http.request_body`.
- DeepSeek Harness plugin tests now use a committed lockfile and an exact
  `0.1.5-rc.2` host peer set, preventing newer release candidates from making
  CI dependency resolution nondeterministic.
- Qoder CLI now receives explicit model names and custom IDs in initial,
  stdin, and resumed calls instead of silently discarding values outside the
  historical five tiers. Model availability is validated by Qoder; failures
  retain model context without falling back to the default. Global/CN
  authentication and provider isolation are unchanged.

### Upgrade notes
- **Codex plugin rename:** disable or uninstall the earlier `skill-up-observer`
  plugin before installing `codex-skill-up` to avoid duplicate hooks. Install
  the self-contained `codex-skill-up_0.13.0.tar.gz` release bundle using your
  Codex host's plugin installation flow. Observations remain in
  `$CODEX_HOME/plugin-data/skill-up-observer`; no data move is needed. See the
  [Codex plugin guide](plugins/codex-skill-up/README.md).
- **Custom engine kwargs:** engines that read `SessionInput.kwargs` must instead
  receive their parameters explicitly. Use `${kwargs.<key>}` in
  `custom.local.args`, `custom.env`, or `custom.http.headers`; HTTP request
  bodies can also inject the whole map with `${kwargs}`. Keep credentials in
  the credential/environment configuration. See the
  [custom engine guide](docs/design/custom-engine.md#custom-parameters-kwargs).
- **Experimental DSH plugin:** the release archive version follows the CLI
  version; `0.13.0` does not change the plugin's experimental status. Plugin
  tests pin the DSH host peer set to `0.1.5-rc.2`; compatibility with newer
  hosts must be verified separately. See the
  [DSH plugin guide](plugins/dsh-skill-up/README.md).
- **GitHub Action availability:** this CLI release does not update the official
  Action's pinned runner image, which still bundles skill-up `0.7.0`. New CLI
  capabilities, including OpenCode and user simulation, require a separate
  runner-image upgrade. The `skill-up-version` input only provides a fallback
  for custom images without skill-up; it does not replace the CLI in the
  official image.

## [0.12.0] - 2026-09-18

### Added
- A current-Codex observer plugin can capture explicitly attributed,
  locally redacted Skill observations and turn an approved observation into a
  non-overwriting candidate regression case using its self-contained Python
  hooks and MCP server. The bundled `skill-upper` Skill guides capture, review,
  approval, and the subsequent evaluation or evolution loop without exposing
  a separate observer Skill. The pinned Codex 0.80.0
  evaluation adapter remains unchanged.
- Custom Engines can opt into stateful multi-turn execution with
  `custom.conversation_mode: stateful`. Local and HTTP transports receive one
  user message per invocation and carry the returned `session_id` into the
  next turn, enabling post-conditions, captures, early stopping, and per-turn
  judge assertions without changing existing batch configurations.
- Add an experimental DeepSeek Harness Custom Engine example with isolated
  per-run DSH state, DashScope/Qwen routing, Skill discovery, stateful ACP
  session resume, structured transcripts, token accounting, and
  credential-redacted session artifacts.

### Changed
- Legacy no-op `engine.entry` and `engine.model.params` values are now dropped
  at the resolved-agent boundary with migration warnings. The v1alpha1 loader
  continues to accept both fields; use custom-engine command configuration or
  engine/custom kwargs instead.

### Fixed
- Agent-judge prompts now require a JSON-only final response after tool use,
  preventing harmless prose prefixes from triggering a correction retry.

## [0.11.0] - 2026-09-11

### Added
- `skill-up run` now supports `--event-log <path>` for a live, ordered v1
  JSONL evaluation event stream and repeatable `--event-attribute <key=value>`
  values for bounded invocation correlation metadata. Existing runs are
  unchanged unless the event log is explicitly enabled.

### Changed
- Agent execution now performs a side-effect-free binary and version preflight
  before each case. Host runtimes are never modified; isolated Claude Code,
  Codex, and Qwen Code runtimes honor concrete `engine.version` selections,
  while legacy non-exact selectors are warned and ignored. Detected CLI
  versions are recorded as observed report metadata. The preflight does not
  validate login state or make model requests.
- Agent adapters now consume one protocol-aware model connection selected from
  provider configuration. OpenAI- and Anthropic-compatible endpoints under the
  same provider no longer pass through the legacy flattened credential view,
  while absent credentials and endpoints continue to delegate to agent-local
  login and routing.

### Fixed
- Agent judges selecting a different provider no longer inherit runner credentials
  or endpoints, preventing judge keys from being sent to a runner endpoint.
- QoderCLI commands now clear an inherited `QODER_AGENT_SDK_ENTRYPOINT`,
  preventing SDK-hosted parent processes such as Qoder Work from forcing
  ordinary version checks, runs, resumes, and MCP configuration into the
  incompatible SDK protocol.

## [0.10.0] - 2026-09-01

### Added
- `skill-up run` now accepts an explicit `--provider`. With it, `--model` is
  treated as an opaque model identifier; the historical `provider/model` form
  remains supported when the new flag is absent. The root GitHub Action uses
  the separate flag for explicit engines when supported, and preserves its
  historical routing for older CLIs or engine-deferred runs.
- Agent adapters now declare their protocol, model, endpoint, and kwarg
  capabilities. Explicit unsupported settings are surfaced before case
  execution. Requested and applied model configuration is recorded separately
  from optional agent-reported observations in session results and
  `result.json`, without exposing credentials or guessing local CLI state.
- The built-in `qodercli` engine now supports Qoder CLI CN through
  `engine.kwargs.edition: cn`, including CN installation, authentication,
  Skill/MCP execution, multi-turn session resume, token usage, and transcript
  artifact lookup. `QODER_CN_ACCESS_TOKEN` is accepted as a local secret-manager
  input alias and forwarded to qodercn as `QODERCN_PERSONAL_ACCESS_TOKEN`.

### Fixed
- Qwen Code transcripts now exclude assistant text parts marked as hidden
  thoughts, preventing internal reasoning from replacing or contaminating the
  visible final response consumed by reports and judges.

## [0.9.1] - 2026-08-20

### Fixed
- `agent_judge` now uses stable criterion IDs and a strict JSON response
  contract, rejects malformed or semantically incomplete judge output, and
  always derives report labels and ordering from configured criteria.
- `agent_judge` now makes one bounded output-correction attempt after strict
  decoding or semantic validation fails. Both raw responses are preserved,
  retry engine artifacts are isolated under `outputs/judge/run/retry/`, and
  runtime-backed artifacts are snapshotted before a retry can overwrite them.
  Independent correction runs begin at turn one, while aggregate Judge duration
  and usage metrics cover the complete correction flow without changing report
  schemas.
- HTML and Markdown reports now identify the top-level duration as evaluation
  wall time and show per-case tested-agent execution time plus input, output,
  and total token usage. Benchmark cases include compact with-Skill,
  without-Skill, and delta annotations beside the case heading. Agent-judge
  time and tokens are reported separately and included in an explicit overall
  token total.
- Multi-iteration reports now record each iteration's own start time and wall
  time instead of reusing the command start time and accumulating the duration
  of all preceding iterations.
- Codex JSONL parsing now accepts records up to a configurable 16 MiB default
  while rejecting oversized records explicitly. The stdout stream is written to
  a bounded-download artifact instead of being buffered without limit in host
  memory, and the `--output-last-message` artifact remains the authoritative
  final response, so a large tool result cannot leave an earlier progress update
  to be graded as the answer.
- QoderCLI runs now enable token-usage exposure and parse usage from JSON
  stdout, allowing `input_tokens` and `output_tokens` to be populated even when
  the runtime cannot read Qoder's private session directory.

## [0.9.0] - 2026-08-12

### Fixed
- Multi-turn evaluation now resumes the CLI session it started. Session
  transcripts are located without reconstructing a CLI's project-directory
  naming rule: directory names and the workspace path are compared in a shared
  canonical form, falling back to the working directory a transcript records.
  Workspace paths containing underscores, dots, spaces or non-ASCII characters
  no longer break resume — previously such paths (macOS default `TMPDIR` among
  them) made every turn start a brand-new session and lose all earlier context.
- Session lookup no longer mistakes a sub-agent transcript for the main session.
  A Skill or Task call writes `<sessionID>/subagents/agent-*.jsonl` into the same
  project tree, and those file names are not resumable session ids.
- Session lookup no longer resumes or grades a transcript belonging to another
  workspace. The CLIs collapse punctuation when naming a project directory, so
  workspaces whose paths differ only in punctuation share one directory.
  Candidates are resolved against the working directory a transcript records,
  matched as the JSON fragment it is written as, so a Windows path
  (`C:\\Users\\...`) is recognised and a path that merely appears in the
  conversation is not mistaken for identity. When a neighbouring transcript proves
  the directory is shared and none can be attributed to this workspace, the lookup
  reports no session instead of guessing. Markers are encoded the way the CLIs
  write them (no HTML escaping, so a path containing `&`, `<` or `>` matches), and
  Windows comparisons fold case because the same directory may reach skill-up
  spelled differently from how the CLI recorded it.
- Per-turn responses in multi-turn evaluation are now the answer that closed each
  turn. Turn boundaries are derived from the transcript each turn appends instead
  of from session-file turn numbers, which count tool results and injected Skill
  bodies as user events and therefore advance several times within one turn.
- Multi-turn evaluation warns when an engine reports no session id and later
  turns cannot resume, instead of silently degrading to independent sessions.

### Changed
- Assistant messages in a parsed transcript carry only the text the assistant
  produced. A tool call is represented by its own `tool_call` entry and no longer
  also appears as a `[tool: Name]` placeholder in assistant content, so such a
  placeholder can no longer be graded as a turn's answer.

## [0.8.0] - 2026-08-07

### Added
- Eval-level default expect checks under `cases.defaults.expect`, with
  append-and-deduplicate semantics for list checks and case-level overrides for
  `exit_code` and `golden_file`.
- Multi-iteration `skill-up run --iteration N` now prints a per-case
  stability summary to highlight flaky PASS/FAIL/ERROR/SKIP outcomes.
- Skill references now support explicit doublestar `include` and `exclude`
  patterns for both run-agent and judge Skill installation.
- Markdown report generation through `skill-up report --format markdown`,
  producing a concise `report.md` suitable for CI logs and pull request
  comments.
- A `--baseline` flag for `skill-up run` that enables benchmark comparison for
  an individual invocation without changing `eval.yaml`.

### Fixed
- Claude Code session lookup now normalizes Windows workspace paths to the
  project-directory key used by the CLI, restoring token usage in reports.
- Aggregate report statistics now exclude `without_skill` baseline runs, so
  pass rates and status totals describe the evaluated Skill rather than mixing
  benchmark control results into the headline metrics.

## [0.7.0] - 2026-07-16

### Added
- Per-case mocked MCP response overrides (SUP-0003): a case file may now declare
  its own `mcp.servers` to vary mocked fixtures while keeping the same MCP
  server and tool names. Servers merge with eval-level `mcp.servers` by `name`
  (whole-entry replacement; unmatched names are appended), and a case without
  `mcp` inherits the eval-level config unchanged. Case-level servers must use
  `mode: mocked` in this MVP, non-built-in mocked servers must provide
  `config_ref`, `config_ref` stays relative to the Skill directory, and each
  case provisions its own mocked server so fixtures remain isolated under
  `cases.parallelism > 1`.

## [0.6.0] - 2026-07-14

### Added
- Judge-specific Skills for `agent_judge` via `judge.skills`. These Skills are
  installed only into the judge agent and can provide reusable grading rubrics,
  evidence rules, and domain-specific constraints without leaking into the run
  agent or benchmark baseline.
- Judge Skill metadata in JSON, JUnit, and HTML reports, including the source,
  path, target, and callable Skill name used for the evaluation.

### Fixed
- Judge prompts now identify installed Skills by their callable names and
  explicitly require invoking each Skill tool and reading its body before
  grading. Source paths remain only as an internal fallback when no name is
  available.

## [0.5.0] - 2026-07-09

### Added
- Configurable prompt delivery for `agent_judge` through `judge.context`.
  Supports `minimal` and `standard` context profiles, per-field delivery
  modes, inline-size limits, generated-file indexing, and attachment file
  references. Reports include `judge_context` metadata describing how review
  materials and prompts were delivered.
- Built-in CLI agents now route large prompts through runtime-readable files
  and stdin when they exceed `SKILL_UP_PROMPT_INLINE_MAX_BYTES` (default
  `32768` bytes), while shorter prompts remain inline.

### Changed
- `agent_judge` now defaults to materialized review context (`profile:
  standard`) instead of inlining the full transcript and workspace diff into
  the judge prompt. Large artifacts are delivered through runtime-readable
  files, while short final messages remain inline. Evals that require legacy
  inline transcript delivery can set `judge.context.transcript: include`.

The `v0.5.0` release tag is available at
[GitHub](https://github.com/alibaba/skill-up/releases/tag/v0.5.0).

## [0.4.0] - 2026-07-07

### Added
- **Multi-turn conversation evaluation** (`input.turns`): define sequential
  user turns with per-turn `post_condition` gates (`must_contain_all`,
  `must_contain_any`, `must_not_contain`, `on_fail: fail|skip_remaining`) and
  `capture` for regex-based variable extraction between turns.
- Per-turn judge assertions: `turn_response_contains`,
  `turn_response_not_contains`, `tool_called_in_turn`,
  `tool_not_called_in_turn` — all scoped by turn number.
- Session resumption support for `claude_code` (`--resume`), `qodercli`
  (`-r <session-id>`), and `codex` (`codex resume <thread-id>`) engines;
  unsupported engines fall back to batch mode.
- `TurnResults` field in JSON, HTML, and JUnit reports (`turn_results` in
  `result.json`; turn-scoped failure details in JUnit XML).

### Changed
- `skill-up run` now validates only the cases left after
  `--include-case-name` / `--exclude-case-name` filters (plus the eval-level
  config), so an invalid case that is filtered out no longer blocks a filtered
  run — a shared eval can hold a quick `smoke` subset alongside heavier cases.
  `skill-up validate` is unchanged and still validates the whole suite (every
  case) regardless of filters.

### Added
- Config validation now rejects duplicate case IDs and duplicate `cases.files`
  references. Since reports and artifacts are keyed by case ID and one case runs
  per `cases.files` entry, a collision would silently overwrite results or
  double-run a case. `skill-up validate` (and the preflight in `skill-up run`)
  fails with the conflicting ID and the offending source files. Covers both
  explicit `id:` fields and filename-derived IDs, and collapses
  differently-spelled paths (e.g. `cases/a.yaml` vs `./cases/a.yaml`).

### Changed
- The `none` runtime now terminates a canceled or timed-out command's whole
  process group gracefully before force-killing it. On Unix it sends `SIGTERM`
  to the group first, giving children ~1s (`noneExecKillGrace`) to run trap
  handlers, release locks, and exit, then escalates to `SIGKILL` if the group
  is still alive. The grace fits inside the existing 2s `WaitDelay`, so a
  timed-out `Exec` still returns within its deadline and keeps the
  `context.DeadlineExceeded` / exit-code `-1` contract. Previously the group
  got an immediate `SIGKILL`, so a helper holding a lock could leave stale
  state and stall a later command. No-op on non-Unix platforms.

### Fixed
- Skill installation preserves source file permissions, notably the executable
  bit on scripts. The `none` runtime's per-file upload previously wrote every
  file with a fixed `0600` mode, so skills shipping runnable helper scripts
  installed non-executable and failed without a chmod workaround. The
  file-transfer contract now documents permission preservation, matching the
  `opensandbox` and `docker` runtimes which already carried the mode across.

## [0.3.0] - 2026-07-03

### Added
- Built-in `qwen_code` engine (aliases `qwen-code`, `qwen`), backed by the
  [Qwen Code](https://github.com/QwenLM/qwen-code) CLI (`@qwen-code/qwen-code`).
  Installed on demand via npm (Node.js bootstrapped automatically) and run
  non-interactively with `qwen --yolo -p <instruction>`. Authenticates against
  any OpenAI-compatible endpoint through `OPENAI_API_KEY` / `OPENAI_BASE_URL`,
  with `engine.model.name` / `--model` forwarded as both the `-m` flag and
  `OPENAI_MODEL`; MCP servers install via `qwen mcp add`.
- Custom Engine `http` transport (`engine.custom.transport: http`): calls a
  remote (or local) HTTP agent service, POSTing the `SessionInput` and parsing
  the `SessionResult` from the response. Renders `${...}` references in
  `http.url` / `http.headers` / `http.request_body`; a `request_body` field
  whose value is exactly `${session_input}`, `${messages}`, or `${kwargs}` is
  injected as a JSON structure rather than a string. A non-2xx status is treated
  as an engine execution error, and the API key is rejected in the URL (use a
  header or the request body instead) and masked in responses.
- Custom Engine `http` transport multipart file upload (`engine.custom.http.files`):
  when files are declared the request becomes `multipart/form-data` — the JSON
  body is sent as the `payload` field and each matched workspace file as a
  `files` part (the part filename is the workspace-relative path). Paths may be
  exact or doublestar globs (`*`, `**`), are confined to the workspace, and only
  regular files are uploaded; `required: true` (the default) errors when an
  entry matches nothing, `required: false` skips it.
- Custom Engine: download `artifacts.files[].url` artifacts into the report. A
  result that declares a downloadable `url` is fetched (http/https only) and
  written into the case artifact directory under `name`. The download is
  best-effort and bounded (256 MB cap, request timeout): a non-2xx status,
  transport error, non-http(s) scheme, or over-cap body is logged and skipped
  without failing the run. A URL embedding the configured API key is refused, and
  logged errors are scrubbed of the configured `api_key` / `engine.custom.env`
  secrets.

## [0.2.4] - 2026-06-03

### Added
- `collect_artifacts`: glob patterns (doublestar syntax — `*` within a
  path segment, `**` across directories) that select workspace files to
  download as run artifacts. Configurable at `cases.defaults.collect_artifacts`
  (all cases) and per-case `collect_artifacts` (merged as a de-duplicated
  union). Matches are downloaded — preserving their workspace-relative path —
  to `<output-dir>/<case>/<config>/outputs/workspace/`, **regardless of whether
  the agent succeeded, failed, or timed out**. Collection is read-only and
  orthogonal to `report.artifacts` (artifact types) and the `agent_judge`
  workspace diff.
- Custom Engine with `local` transport (`engine.custom` in `eval.yaml`):
  plug in any agent executor as a user-provided command without modifying
  `skill-up`. The framework runs the command inside the current runtime via
  `runtime.Exec`, passes a standard `SessionInput` (JSON), and parses a
  standard `SessionResult`. Supports `session_result` and `text` response
  formats, structured file artifacts, `env` / `kwargs` forwarding, and
  `${VAR}` / `${VAR:-default}` / `${VAR?msg}` env references resolved at
  load time. API keys and custom env values are masked in reports.
  `http` transport config is parsed and validated but returns an explicit
  "not yet implemented" error — HTTP lands in a follow-up.
- `runtime.Runtime.MergeEnv(env)`: new interface method that lets
  setup-time callers (notably each agent's `Install`) seed the runtime's
  persistent env baseline. Subsequent `Exec` calls inherit these vars
  unless overridden by `opts.Env`. Implementations are intended for
  one-time setup; concurrent `MergeEnv`/`Exec` is not safe.
- **First-class Windows support** for the CLI, the `none` runtime, and the
  script judge. Native Windows builds run all unit tests, the script judge
  routes `.ps1`/`.cmd`/`.bat` directly and `.sh` through Git Bash when
  available, and CI gains a `windows-latest` build/test matrix plus a
  dedicated `E2E (none runtime, Windows)` contract job.
  See [Windows Support](docs/guide/windows.md) for the full guide.
- `SKILL_UP_BASH` environment variable: explicit path to a `bash`
  executable for skill-up's `none` runtime to use. Honored on every
  platform (read once at startup, takes precedence over `PATH`).
- PowerShell tooling under `scripts/windows/`: `hooks.ps1`,
  `lint-tools.ps1`, and `verify.ps1` mirror the Makefile targets for
  contributors on Windows; `examples/judge-debug-eval.ps1` provides a
  runnable PowerShell script-judge example.
- `.gitattributes` pins line endings (LF for `*.sh`, CRLF for `*.ps1` /
  `*.cmd` / `*.bat`) so Git checkout on Windows does not break scripts.

### Changed
- Agent layer no longer injects PATH into the env map. Each agent's
  `Install` now probes the target shell for the resolved PATH (a
  per-agent `printf '%s' "$HOME/..."` command) and merges the literal
  result into the runtime's env baseline via `runtime.MergeEnv`.
  Runtimes treat env keys uniformly — no key is special-cased anywhere.
- `NoneRuntime` no longer expands `$VAR` / `${VAR}` in user-provided env
  values (`environment.env` / `opts.Env`). Values forward literally,
  matching docker and opensandbox. If your `eval.yaml` relied on
  host-side expansion (e.g. `MY_VAR: "$HOME/foo"`), switch to a literal
  value or `export` it inside a `setup_steps` step.
- `docker` / `opensandbox`: the same "values forward literally" rule
  now applies — previously the docker runtime silently dropped
  `environment.env.PATH` values containing `$` (the alternative was
  passing them to `docker create --env` literally, which would have
  broken container startup because the entrypoint's PATH lookup can't
  resolve directories named `$HOME` / `$PATH`). After this PR no key
  is special-cased, so passing such a value will now make the
  container/sandbox fail to start; use a literal PATH or move the
  manipulation into a `setup_steps` `export`.
- `environment.type: none`: the framework no longer force-prepends
  `$HOME/.local/bin:$HOME/.nvm/current/bin:$PATH` to agent commands.
  Because `ag.Install` is skipped for type=none, the new probe doesn't
  run either; the host shell's PATH is used as-is. Add the dirs to
  your shell rc if `claude` / `codex` / `qodercli` isn't already on it.
- Non-built-in `engine.name` values with an `engine.custom` block now
  dispatch to `CustomAgent`; without the block the error is
  `unsupported agent "x": missing engine.custom`.
- Agent CLIs (Claude Code, Codex, Qoder CLI) now hard-fail on Windows
  hosts without a discoverable bash, with a clear error pointing at
  Git Bash or `SKILL_UP_BASH`. Previously the cmd.exe fallback would
  accept agent commands but leak shell metacharacters from instructions
  into the host shell.
- `internal/platform` centralizes host shell, quoter, and bash discovery
  behind a single `platform.Host()` (cached for the process lifetime).
  Replaces the previous ad-hoc platform branching in `NoneRuntime.Exec`
  and the script-judge planner.
- `Runtime.TargetGOOS() string` is now a required interface method so
  future runtimes get a compile-time error rather than silently
  defaulting to `"linux"`.

### Fixed
- Skill name in reports (`result.json`, benchmark, JUnit, HTML) now
  reads the `name:` field from SKILL.md frontmatter instead of using
  the directory basename. Falls back to basename when SKILL.md is
  missing, has no frontmatter, or declares no name.

## [0.2.3] - 2026-05-27

### Added
- `engine.kwargs` (CLI: `--engine-kwarg key=value`, alias `--ek`): an
  agent-specific switch map mirroring `environment.kwargs`/`--runtime-kwarg`.
  Each agent reads only the keys it understands; unknown keys are silently
  ignored. First key: `bypass_sandbox` — `codex` honours it by forcing
  `--dangerously-bypass-approvals-and-sandbox` and skipping its Landlock-based
  `linux-sandbox` wrapper, useful on CI runners whose kernel/seccomp profile
  does not allow Landlock setup (typical Aone CI symptom:
  `error running landlock: Sandbox(LandlockRestrict)`, exit 101 on every
  shell call). `claude_code` and `qodercli` accept the key but no-op.

## [0.2.2] - 2026-05-26

### Added
- `docker` runtime: a third `environment.type` alongside `none` and
  `opensandbox`. Each eval runs inside a local Docker container —
  container-level filesystem/process/network isolation, reproducible via
  pinned images, no external sandbox service dependency. Implemented in
  `internal/runtime/docker.go` against the existing Runtime interface;
  `Create` rolls half-created containers back with `docker rm -f` on any
  failure, Upload/Download use `docker cp`. Closes #32.
- `judge.timeout_seconds` now also bounds `agent_judge`, not just the
  script judge. `0` keeps the previous "no judge-level deadline" semantics
  (parent ctx still applies); positive values cap a single LLM-based
  judge call short of the case timeout.

### Changed
- Case timeout is now a strict budget for **agent + judge as one unit**.
  The salvage detour that re-ran the judge with `context.WithoutCancel`
  when the agent run hit `context.DeadlineExceeded` (gated on
  `>=16` chars of recoverable text) has been removed — it quietly broke
  the contract that the case timeout bounds a case. `handleExecutionResult`
  now ERRORs on any execution error; if the agent's context expired, the
  judge does not run. (`AgentJudge.canRecoverAgentJudgeResult`, a
  separate salvage that reparses JSON from a non-cancelled agent's
  `FinalMessage`, is unaffected.)
- Timeout errors now name the knob and value: `withCaseTimeout` returns a
  `(source, seconds)` pair that `annotateCaseTimeoutError` formats into
  `"… (case timeout 60s via cases.defaults.timeout_seconds)"`, so users
  know which YAML field to tune. Symmetric annotation in
  `agent_judge.annotateTimeoutError` for `judge.timeout_seconds` hits.

### Fixed
- `codex` engine: empty `ModelProvider` plus a non-empty `BaseURL` now
  synthesises the same `model_providers.skill-up-openai` override that
  `ModelProvider="openai"` already produced, with `wire_api="chat"`.
  Previously the empty-provider path emitted only `-c openai_base_url=...`,
  which codex silently ignores — it kept talking to `api.openai.com` under
  the bundled provider with `wire_api="responses"`, so any
  `/chat/completions`-only upstream (idealab, dashscope OpenAI-compat, …)
  returned 400 from `codex_api::endpoint::responses`. The
  `--model <provider>/<name>` path was unaffected; this aligns the
  empty-provider path with it.
- `eval.yaml` defaults: `LoadEvalConfig` now fills the documented defaults
  (`timeout_seconds=300`, `max_turns=10`, `parallelism=1`,
  `report.formats=[json]`) after unmarshal, sourced from
  `DefaultEvalConfig()` so `defaults.yaml` stays the single source of
  truth. Previously these only kicked in via the "no eval.yaml" code path
  — with an eval.yaml present, an omitted `timeout_seconds` resolved to 0
  and `withCaseTimeout` treated it as "no deadline", the opposite of what
  the docs promised. `timeout_seconds=0` is now "not configured, use
  default"; pass `-1` to opt out of the case-level deadline.
- Runtime non-zero exit: surface stdout alongside stderr in the warn /
  error log. `logNonZeroStderr` alone left users staring at an exit code
  with no context when the failing tool (build, test runner, package
  manager) wrote diagnostics to stdout. Wired into `NoneRuntime.Exec`,
  `DockerRuntime.classifyExecResult`, and `OpenSandboxRuntime.Exec`
  (non-zero, context-killed, and SDK-failure branches).
- Case-timeout label no longer mislabels child or parent deadlines.
  `annotateCaseTimeoutError` previously stamped
  `"(case timeout … via cases.defaults.timeout_seconds)"` on any error
  whose chain contained `context.DeadlineExceeded`, so a tighter
  `judge.timeout_seconds` firing — or a parent caller's
  `context.WithTimeout` propagating through — pointed users at the
  wrong YAML knob. The annotation now requires both the case-level
  attempt context to have hit `DeadlineExceeded` *and* the parent
  context to still be alive at return time.

## [0.2.1] - 2026-05-22

### Fixed
- `skill-up run --format json` now generates `report.json` in the iteration
  output directory. Previously the `"json"` format was silently skipped
  because `result.json` is always written unconditionally; this made
  `--format json` a no-op and was inconsistent with `skill-up report --format json`
  which correctly produced `report.json`.

## [0.2.0] - 2026-05-21

### Changed
- `kind: SkillEvalConfig` renamed to `kind: SkillUpConfig` in all user config files.
  Existing configs using the old kind value must be updated.
- `$SKILL_EVAL_CONFIG` environment variable renamed to `$SKILL_UP_CONFIG`.
  Scripts and CI pipelines that set `SKILL_EVAL_CONFIG` must switch to `SKILL_UP_CONFIG`.

## [0.1.2] - 2026-05-21

### Added
- `skill-upper`: a bundled meta-skill under `skills/skill-upper/` that
  drives `skill-up` to scaffold and run evals for a target skill end-to-end.
- `--runtime` CLI flag on `skill-up run` overrides `environment.type`
  (`none` / `opensandbox`) without editing `eval.yaml`. The override path
  also rejects `--runtime none` when `network_policy` is configured, so
  network isolation cannot be silently dropped.
- `network_policy` for sandbox egress isolation: `deny_all` blocks all
  egress; `allow_declared` plus `environment.allowed_egress` permits only
  the listed FQDN / wildcard domains. Validated against the runtime type
  (rejected on `environment.type: none`) and against URL-shaped entries.
- Mocked MCP servers (`mode: mocked`): provisioned as generated stdio
  servers via the existing agent MCP install path. Supports the built-in
  `filesystem` mock and arbitrary `tool_responses` via `config_ref`.
- `userconfig.LoadFile(path)` helper for callers that need to read and
  validate a single config file without consulting discovery layers.
- Coverage badge generation in CI and README badge links.

### Changed
- `skill-up init`: `--config <path>` now names a **source** file to read
  rather than a write target. `init` validates the source as a skill-up
  config and writes its raw bytes (comments preserved) to the target
  selected by `--local` (or the default XDG path). `--local` and
  `--config` are no longer mutually exclusive. Without `--config`, `init`
  still writes the commented template as before. This aligns `--config`
  with the `run`/`validate` discovery chain semantics
  (`embed < user < project < --config`).
- OpenSandbox directory uploads now use the SDK's batch `UploadFiles` in
  chunks of 128 files (one multipart request per chunk) instead of N
  concurrent single-file uploads. `file_transfer_parallelism` now only
  governs directory **download**.
- OpenSandbox SDK upgraded to v1.0.1.
- Default eval workspace is now placed **alongside** the skill directory
  (`<skill>-workspace/` as a sibling of `<skill>/`) instead of inside it,
  matching the Anthropic eval layout convention. Docs and `--output-dir`
  default updated accordingly.

### Fixed
- `context.git.checkout` is now actually honored by the fixture loader.
  Previously the field parsed but was never read, so cases ran on the
  fixture's current branch. The loader now runs `git switch` (or creates
  the branch on an unborn HEAD) before inline `context.files` and
  `apply_diff`; a missing branch in a committed fixture fails loudly,
  and branch names are validated against shell injection.
- `skill-up run` credential resolver now reads the documented
  `~/.skill-up/credentials.yaml`. Previously the run path passed an
  empty config path, so only `--api-key`, env vars, and a CWD `.env`
  were consulted.
- Post-run session lookup, stdout download, and last-message resolution
  (claude_code / codex / qodercli) no longer inherit the canceled run
  context, so a timed-out eval case no longer produces two bursts of
  misleading "command exited with code -1: ..." log lines for the
  cleanup steps. A fresh 30s `sessionCleanupTimeout` is used instead.
- `runtime/none`: when a command is killed because its context was
  canceled or timed out, the log now reads "command killed by context"
  instead of pretending to be a real `-1` exit with the full bootstrap
  script attached.
- `runtime/opensandbox`: when the OpenSandbox SDK call itself fails
  (network error, nil execution, timeout before a remote exit code is
  reported), the log now identifies it as an SDK-level failure and
  skips the misleading script dump. Genuine remote non-zero exits keep
  the existing log.

## [0.1.1] - 2026-05-15

### Added
- `install.sh` one-line installer that downloads the matching release archive
  for the host OS/arch and installs the `skill-up` binary.

### Fixed
- Codex agent now honors `OPENAI_BASE_URL` when `provider=openai`, emitting a
  full `model_provider` override so traffic routes to the configured endpoint
  instead of always dialing `api.openai.com`.
- Skip the nvm bootstrap step when the `claude` / `codex` CLI is already
  available on `PATH`.

## [0.1.0]

### Added
- Initial public release of **skill-up**. This baseline establishes the full
  project and delivers the end-to-end capability to declare eval environments,
  run cases and emit structured reports as described in [README.md](README.md).

[Unreleased]: https://github.com/alibaba/skill-up/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/alibaba/skill-up/releases/tag/v1.1.0
[1.0.0]: https://github.com/alibaba/skill-up/releases/tag/v1.0.0
[0.17.0]: https://github.com/alibaba/skill-up/releases/tag/v0.17.0
[0.16.0]: https://github.com/alibaba/skill-up/releases/tag/v0.16.0
[0.15.0]: https://github.com/alibaba/skill-up/releases/tag/v0.15.0
[0.14.0]: https://github.com/alibaba/skill-up/releases/tag/v0.14.0
[0.13.0]: https://github.com/alibaba/skill-up/releases/tag/v0.13.0
[0.12.0]: https://github.com/alibaba/skill-up/releases/tag/v0.12.0
[0.11.0]: https://github.com/alibaba/skill-up/releases/tag/v0.11.0
[0.10.0]: https://github.com/alibaba/skill-up/releases/tag/v0.10.0
[0.9.1]: https://github.com/alibaba/skill-up/releases/tag/v0.9.1
[0.9.0]: https://github.com/alibaba/skill-up/releases/tag/v0.9.0
[0.8.0]: https://github.com/alibaba/skill-up/releases/tag/v0.8.0
[0.7.0]: https://github.com/alibaba/skill-up/releases/tag/v0.7.0
[0.6.0]: https://github.com/alibaba/skill-up/releases/tag/v0.6.0
[0.5.0]: https://github.com/alibaba/skill-up/releases/tag/v0.5.0
[0.4.0]: https://github.com/alibaba/skill-up/releases/tag/v0.4.0
[0.3.0]: https://github.com/alibaba/skill-up/releases/tag/v0.3.0
[0.2.4]: https://github.com/alibaba/skill-up/releases/tag/v0.2.4
[0.2.3]: https://github.com/alibaba/skill-up/releases/tag/v0.2.3
[0.2.2]: https://github.com/alibaba/skill-up/releases/tag/v0.2.2
[0.2.1]: https://github.com/alibaba/skill-up/releases/tag/v0.2.1
[0.2.0]: https://github.com/alibaba/skill-up/releases/tag/v0.2.0
[0.1.2]: https://github.com/alibaba/skill-up/releases/tag/v0.1.2
[0.1.1]: https://github.com/alibaba/skill-up/releases/tag/v0.1.1
[0.1.0]: https://github.com/alibaba/skill-up/releases/tag/v0.1.0
