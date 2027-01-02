# Writing Evals

This page describes how to author a complete evaluation config for your Skill: how to declare the runtime environment, write cases, and configure grading strategies.

---

## Directory layout

Evaluation files live under the `evals/` folder of your Skill:

```text
my-skill/
  SKILL.md                        # Skill definition
  evals/
    eval.yaml                     # Entrypoint config (required)
    cases/                        # One file per case
      basic-success.yaml
      edge-case-null.yaml
      regression-001.yaml
    fixtures/                     # Optional test resources
      repos/                      # Repository templates
        sample-project/
      diffs/                      # Patch files
        null-check.patch
      scripts/                    # Grading scripts
        check-output.sh
      mcp/                        # MCP server configs
        github.json
```

> **Naming convention:** the case file basename (without `.yaml`) is the case ID. For example, `basic-success.yaml` defines a case with ID `basic-success`.

---

## eval.yaml — entrypoint config

`eval.yaml` is the global config: *which environment*, *which engine*, *how to grade*.

### Minimal config

```yaml
schema_version: v1

environment:
  type: none

engine:
  name: opencode
  model:
    provider: dashscope
    name: qwen3.8-max
    base_url: https://dashscope.aliyuncs.com/compatible-mode/v1

cases:
  files:
    - evals/cases/my-test.yaml
```

### Full reference

```yaml
# ========== 1. Schema version ==========
schema_version: v1                # Current schema version (legacy v1alpha1 still accepted with a deprecation warning)

# ========== 2. Runtime environment ==========
environment:
  type: none                      # none / opensandbox / docker

# ========== 3. MCP servers ==========
mcp:
  servers:
    - name: github                # MCP server name
      mode: real                  # real / mocked
      transport: http             # http / stdio; inferred from endpoint/command if omitted
      config_ref: evals/fixtures/mcp/github.yaml  # Path to config file

# ========== 4. Skill installation ==========
skills:
  - source: local_path            # local_path (a directory on disk)
    path: .                       # Path to the Skill
    include:                      # Optional doublestar globs relative to path; empty means all files
      - SKILL.md
      - references/**
      - scripts/**
    exclude:                      # Optional; applied after include, so exclude wins
      - references/drafts/**
      - .qoder/repowiki/**

# ========== 5. Agent Engine ==========
engine:
  name: opencode                  # claude_code / codex / copilot / antigravity (agy) / kiro / opencode / qodercli / qwen_code
  version: 1.14.24                # Optional concrete CLI version; see version lifecycle below
  model:
    provider: dashscope
    name: qwen3.8-max
    base_url: https://dashscope.aliyuncs.com/compatible-mode/v1
  # kwargs: { ... }               # Agent-specific switches — see "Engine kwargs" below

# ========== 6. Cases ==========
cases:
  files:                          # Case file paths (relative to the Skill root)
    - evals/cases/basic-success.yaml
    - evals/cases/edge-case.yaml
  defaults:
    timeout_seconds: 300          # Per-case timeout, default 300s
    max_turns: 12                 # Max conversation turns, default 10
    collect_artifacts:            # Glob patterns selecting workspace files to download (see below)
      - "**/*.json"
      - "report/**"
    expect:                       # Default expect checks applied to all cases (see Expect section)
      exit_code: 0
      must_not_contain:
        - "TODO"
        - "I cannot"
  parallelism: 2                  # Case parallelism, default 1
  retry_policy:
    max_retries: 1
    retry_on: [timeout, error]

# ========== 7. Benchmark (optional) ==========
benchmark:
  enabled: false                  # When true, runs both with_skill and without_skill

# ========== 8. Reports ==========
report:
  formats: [json, html]           # json / junit / html
  artifacts: [transcript]
```

`report.formats` only accepts `json`, `junit` and `html`; any other value is a
configuration error, because the runner would otherwise skip the unknown format
and still report that the reports were saved.

`skills[].include` and `skills[].exclude` use
[doublestar](https://github.com/bmatcuk/doublestar) syntax (`*` matches one
path segment and `**` crosses directories). Patterns are relative to
`skills[].path`, use `/` separators, and `exclude` takes precedence over
`include`. File and directory patterns can start with `./`. For example,
`./refs/**` and `refs/**` match the same files. When `include` is omitted,
every file is selected by default.
The evaluation harness directory `evals/` is always excluded. If an include
list is provided, include `SKILL.md` explicitly so the installed directory
remains a valid Skill. The same fields are supported by `judge.skills`.

By default a Skill is installed into the Agent's skills directory under the
`name` declared in its `SKILL.md` frontmatter. The Agent then sees it under
the name its own text uses, even when the source folder is named differently
(for example a snapshot copy). The declared name is used when it has only
ASCII letters, digits, `-` and `_`, starts with a letter or digit, is at most
64 characters, and is not a Windows device name such as `CON`; otherwise the
source folder's name is used. Two entries without a `target` that would be
installed into the same directory are rejected: rename one Skill or give it an
explicit `target`. `judge.skills` follows the same rules.
When the install directory is inside the source tree on the `none` runtime,
the installer skips that exact directory on subsequent copies. Brackets in
the directory name are literal, so skipping `test-[ab]` leaves `test-a` eligible.

`cases.parallelism` is the file-level default. To override it for a single run, use `skill-up run --parallelism N` without modifying `eval.yaml`. Allowed range: **1 to 256**.

### Engine version lifecycle

Before each case, skill-up checks that the selected CLI is installed and reads
its version with a static `--version` command. This does not validate login or
make a model request. With `environment.type: none`, skill-up never changes the
host installation; a configured concrete `engine.version` must already match.
In an isolated runtime, Claude Code, Codex, Copilot, and Qwen Code install the
requested version before validation. QoderCLI versions are observed in reports,
but its installer does not support selecting `engine.version`, so an explicit
value is ignored with a warning.

For supported adapters, only one exact semantic version (for example, `2.1.0`
or `2.1.0-beta.1`) is applied. For backward compatibility, tags and ranges such
as `latest` or `^2.1.0` are accepted but ignored with a warning. Reports retain
the original value as requested configuration and leave the applied version
empty.

### Engine kwargs (agent-specific switches)

`engine.kwargs` is a free-form string map. Each agent reads only the keys it recognises; unknown keys are ignored. Unrecognised keys (typos like `bypas_sandbox`) emit a DEBUG log line — run with `-v` to surface them. CLI override: `--engine-kwarg key=value` (alias `--ek`), repeatable. Precedence: `--engine-kwarg` > `engine.kwargs` > default.

| key | agent | configured behaviour | default |
| :---: | :---: | :--- | :--- |
| `bypass_sandbox` | `codex` | Forces `--dangerously-bypass-approvals-and-sandbox`; overrides the runtime-derived choice. Use when the host kernel lacks Landlock support (e.g. some CI containers) | Default: `none` runtime → `--sandbox workspace-write`, with tool calls approved for the MCP servers skill-up installed whose names match `^[A-Za-z0-9_-]+$` (other names cannot be addressed by a Codex `-c` override, so Codex still rejects their calls); other runtimes already bypass |
| `bypass_sandbox` | `claude_code` | No-op — claude already runs with `--permission-mode=bypassPermissions` | No-op |
| `bypass_sandbox` | `copilot` | No-op — `copilot` always passes `--allow-all-tools`; approval is not a sandbox boundary (see [GitHub Copilot CLI](#github-copilot-cli)) | No-op |
| `bypass_sandbox` | `antigravity` | No-op — antigravity always passes `--dangerously-skip-permissions`; approval is not a sandbox boundary (see [Antigravity CLI](#antigravity-cli)) | No-op |
| `bypass_sandbox` | `qodercli` | No-op — no equivalent flag | No-op |
| `bypass_sandbox` | `qwen_code` | No-op — `qwen_code` never imposes its own sandbox (`--yolo` only auto-approves tool calls; it does **not** isolate). Like `claude_code`/`qodercli`, isolation is the runtime's job | No-op |
| `trust_tools` | `kiro` | Pass comma-separated tool IDs to `--trust-tools` for [headless approval](#kiro-cli) | Keep Kiro permissions |
| `edition` | `qodercli` | Set to `cn` to use Qoder CLI CN (`qodercn`); switches the installer, credential env, user config/session root, MCP command, and run/resume command together | `global` (Qoder CLI from qoder.com) |
| `auth_mode` | `claude_code` | Select `api_key` (`ANTHROPIC_API_KEY` / `x-api-key`) or `bearer` (`ANTHROPIC_AUTH_TOKEN` / `Authorization: Bearer`) for Bearer-only Anthropic-compatible proxies. Overrides provider-level `auth_mode` in `~/.skill-up/credentials.yaml` | `api_key` |

For custom Codex providers (including `openai` with a custom `base_url`),
`engine.kwargs.wire_api` selects `chat` or `responses`. The default is `chat`
for the pinned Codex 0.80.0. Newer Codex versions, including 0.169.0, removed
Chat Completions support: set `wire_api: responses` and use a backend that
implements the Responses API. This option does not translate a Chat-only
endpoint into a Responses endpoint. With the built-in OpenAI provider and no
custom URL, Codex's own protocol configuration is left unchanged.

```yaml
engine:
  name: codex
  version: "0.169.0"
  kwargs:
    wire_api: responses
```

The required CI matrix runs real Codex 0.169.0 (`responses`) and 0.80.0
(`chat` and `responses`) against a local SSE provider. It checks the exact CLI
version and verifies that the second request contains the first user message,
the first assistant reply, and the second user message in order. The 0.80.0
jobs temporarily restore the original option ordering, require this same test
to fail on turn two with the parser error, then restore the fix and require a pass.

To reproduce with a preinstalled CLI:

```bash
SKILL_UP_CODEX_COMPAT_E2E=1 SKILL_UP_CODEX_EXPECTED_VERSION=0.80.0 \
  SKILL_UP_CODEX_WIRE_API=chat \
  go test -race -tags e2e -count=1 -v -run '^TestCodexCLICompatibility$' ./e2e
```

The manual **Model E2E** workflow's `codex` suite separately runs real
DashScope two-turn recall with 0.169.0 (`responses`) and 0.80.0 (`chat`).
It requires `DASHSCOPE_API_KEY`; a local fixture pass does not establish
live-provider compatibility. Responses access also depends on the endpoint,
model, and the API key's workspace binding. Workflow inputs `codex_base_url`
and `codex_model` can select the appropriate workspace endpoint and model.
The default engine remains 0.80.0
with `chat` to preserve existing Chat-only configurations.

Codex also accepts byte limits for its JSONL artifacts:

| key | default | behaviour |
| :--- | ---: | :--- |
| `max_jsonl_record_bytes` | `16777216` (16 MiB) | Maximum size of one physical stdout or session JSONL record. An oversized record returns an explicit parsing error. |
| `max_jsonl_output_bytes` | `268435456` (256 MiB) | Maximum size of a complete stdout or session JSONL artifact before it is downloaded from the runtime. |

Both values must be positive decimal integers. Invalid values fall back to the
defaults with a warning.

```bash
# One-off override at the call site
skill-up run evals/eval.yaml --engine-kwarg bypass_sandbox=true
```

### Collecting workspace artifacts (`collect_artifacts`)

`collect_artifacts` declares glob patterns that select files from the case workspace to download as run artifacts. After every agent run — **whether it succeeded, failed, or timed out** — matching files are copied to:

```
<output-dir>/<case-id>/<configuration>/outputs/workspace/<relative-path>
```

The matched file's path **relative to the workspace root is preserved**, so `report/run-1/summary.json` lands at `outputs/workspace/report/run-1/summary.json`.

- **Glob syntax** uses [doublestar](https://github.com/bmatcuk/doublestar): `*` matches within a single path segment, `**` matches across directories. Examples: `*.md`, `src/**/*.go`, `report/**`, `**/*.json`.
- **Patterns are relative to the workspace root.** A leading `./` is ignored, so `./out/*.md` matches the same files as `out/*.md`. `skill-up validate` rejects a pattern that starts with `/` or, when split on `/`, has a segment equal to `..`. The check reads the pattern as written, so `{out,tmp/../out}/*.md` is rejected although its first alternative alone would match: write `out/*.md`.
- **Two layers, merged as a union.** `cases.defaults.collect_artifacts` applies to every case; a case may add its own:

  ```yaml
  # in a case.yaml
  collect_artifacts:
    - "out/**"
  ```

  The per-case list is appended to the defaults and de-duplicated (defaults first).
- **Always collected**, independent of the judge type and of whether the workspace is a git repo. Collection is read-only — it never modifies the workspace.
- The workspace `.git/` directory is **excluded** (an `agent_judge` run commits a baseline there), so a broad pattern like `**` won't sweep VCS internals into the artifacts.

When the case deadline kills a custom engine before it writes its session result, skill-up synthesizes a minimal `session-result.json` (`exit_code` 124) and archives it directly at `<output-dir>/<case-id>/<configuration>/outputs/agent/run/session-result.json`. It is never written into the workspace, so `collect_artifacts` globs cannot — and should not — match it.

> **Not to be confused with `report.artifacts`** (which selects artifact *types* like `transcript`/`logs`), or with the git workspace diff used by `agent_judge` (a diff *string* fed to the judge, not downloaded files). `collect_artifacts` downloads actual file contents and is orthogonal to both.

### Custom Engine

When `engine.name` is not one of the built-ins (`claude_code`, `codex`, `copilot`, `antigravity (agy)`, `kiro`, `opencode`, `qodercli`, `qwen_code`), declare an `engine.custom` block so skill-up knows how to invoke your agent. Both `transport: local` (run a command inside the runtime) and `transport: http` (call an HTTP agent service) are supported.

```yaml
engine:
  name: my-agent
  model:
    provider: dashscope
    name: qwen3.8-max
  custom:
    transport: local             # local | http
    conversation_mode: batch     # batch (default) | stateful
    response_format: session_result   # session_result (default) | text
    timeout_seconds: 300
    env:                         # credentials and secrets — NEVER reference these in command/args
      MY_AGENT_TOKEN: ${MY_AGENT_TOKEN}
    kwargs:                      # non-secret knobs exposed as ${kwargs.<key>}
      profile: production
    local:
      command: /opt/my-agent/bin/run
      args:
        - --input
        - ${input_file}          # path to the SessionInput JSON skill-up writes
        - --output
        - ${output_file}         # path your agent should write its SessionResult JSON to
      cwd: ${workspace}          # optional; confined to the runtime workspace
      input_file: inputs/messages.json   # optional override (relative to workspace)
      output_file: outputs/session-result.json   # optional override
```

Key fields (full contract in [docs/design/custom-engine.md](../design/custom-engine.md)):

- **`transport`** (required) — how skill-up invokes your agent.
  - `local`: run `local.command` inside the current runtime via `runtime.Exec`. The agent process can read the runtime workspace, installed skills, fixtures, MCP config, and process environment variables.
  - `http`: POST the `SessionInput` to a remote (or local) HTTP agent service and read its `SessionResult` from the response body. Configure it under `custom.http` (see below).
- **`response_format`** (optional, default `session_result`) — how skill-up parses the agent's output.
  - `session_result`: read a full `SessionResult` JSON from `local.output_file` (when configured) or stdout. Carries `exit_code` / `final_message` / `transcript` / `turns` / `input_tokens` / `output_tokens` / `artifacts`. **Recommended**: keeps the full context for judges and reports.
  - `text`: take stdout verbatim as `final_message`. skill-up synthesises a minimal transcript (input messages + the assistant reply) so judges still receive a conversation. Use only for simple scripts that do not produce structured output.
- **`conversation_mode`** (optional, default `batch`) — how `input.turns` is delivered.
  - `batch`: preserve the existing behavior and invoke the Custom Engine once with every configured message.
  - `stateful`: invoke the same local command or HTTP endpoint once per user turn. The first `SessionInput` omits `session_id`; each later invocation receives the ID returned by the preceding `SessionResult`. This mode requires `response_format: session_result`.
    A custom HTTP `request_body` can place that value with `${session_id}`; it is an empty string on the first invocation.
- **`timeout_seconds`** (optional) — per-call deadline. Falls back to the case-level timeout when unset; when both are set, skill-up takes the smaller of the two so the value handed to the agent matches the real wall-clock budget.
- **`env`** (optional) — credentials and secret parameters. Values are injected into the agent process as environment variables. **This is the only channel allowed to carry credentials**: `command` / `args` / `cwd` / `input_file` / `output_file` reject secret-shaped values at config load.
- **`kwargs`** (optional) — non-secret knobs exposed to templates as `${kwargs.<key>}`. Unlike `env`, kwargs are subject to the same strict secret-rejection as command-line fields, so they must not carry credentials or credential-shaped keys. kwargs are never embedded in the `SessionInput` payload — the local transport writes that payload into the workspace, where the agent under test can read it — so wire each one into the engine through `${kwargs.<key>}` in `args` / `cwd` / `env` (or `http.headers` / `http.request_body`).

Template variables available in `command` / `args` / `cwd` / `env` / `input_file` / `output_file`:
`${workspace}`, `${input_file}`, `${output_file}`, `${model}`, `${model_provider}`, `${model_name}`, `${case_id}`, `${variant}`, `${max_turns}`, `${timeout_seconds}`, `${kwargs.<key>}`, plus environment variables via `${VAR}` / `${VAR:-default}` / `${VAR?error message}`.

Secret-handling rules (enforced at config load):

- `${api_key}` and any kwarg whose key looks like a credential (`token`, `secret`, `api_key`, `apiKey`, `bearerToken`, …) cannot be referenced from `command` / `args` / `cwd` / `input_file` / `output_file`. Pass them through `engine.custom.env`, where they reach your agent as process environment variables instead of leaking into process listings.
- `${SOMEVAR:-...}` defaults that contain recognizable credential shapes (`sk-...`, `sk-ant-...`, `ghp_...`, `AIza...`, `AKIA...`, JWTs) are likewise rejected in command-line contexts.

**Local adapters: three pitfalls worth knowing.** If your adapter spawns the agent CLI,
close or redirect that child's stdin unless the protocol carries frames over stdin —
several CLIs treat an open stdin pipe as "waiting for input" and block until the case
deadline with no output, which looks like a slow agent. And make the agent
non-interactive: drive it in its most autonomous permission mode and disable
interactive question/approval tools when the CLI has a flag for that, because a
headless run has nobody to answer and only cases that cross an approval point hang.
Autonomous mode is only safe when the runtime isolates the agent: `environment.type:
none` (the default) executes the CLI directly on your host, so pair a `--mode yolo`-style
flag with `environment.type: docker` / `opensandbox` or an explicit tool allowlist —
without either one it merely removes the approval prompt and leaves host privileges in
place, the same warning that applies to `qwen_code` below.
When a call times out, keep the tail of the child's stdout in the failure message; an
empty timeout is the hardest report to debug. A worked local-transport example (the
ZCode CLI) is in
[docs/design/custom-engine.md](../design/custom-engine.md#example-zcode-cli).

For `transport: http`, configure the call under `custom.http` instead of `custom.local`:

```yaml
engine:
  name: remote-review-agent
  custom:
    transport: http
    response_format: session_result
    timeout_seconds: 300
    kwargs:
      profile: production
    http:
      url: ${CUSTOM_AGENT_ENDPOINT}/v1/run   # required
      method: POST                            # only POST is supported
      headers:
        Authorization: Bearer ${api_key}      # reference secrets here, not in the URL
      files:                                  # optional: upload workspace files as multipart
        - path: diff.patch
          required: true
        - path: "src/**/*.go"
          required: false
      request_body: ${session_input}          # optional; defaults to ${session_input}
```

HTTP specifics:

- The request body defaults to the `SessionInput` JSON, which never carries the `custom.kwargs` map. A `request_body` field whose value is exactly `${session_input}`, `${messages}`, or `${kwargs}` is injected as a JSON structure (not a string) — use `${kwargs}` to opt the whole map into the request explicitly.
- With `http.files`, the request becomes `multipart/form-data`: the JSON body moves to the `payload` field and each matched file is uploaded as a separate part under the fixed form field name `files`, with its workspace-relative path carried in that part's `filename` (so the server reads each `files` part's `filename`, not a per-path form key). `path` is a workspace-relative file or glob; `required: false` skips a missing/empty match.
- Credentials must be referenced from `headers` (or `request_body`), never from `http.url` — a URL that renders `${api_key}` is rejected to keep the key out of request logs.
- A non-2xx response is treated as an invocation error. Artifacts the agent returns under `artifacts.files[].url` are GET-downloaded (http/https only, no redirects, size/time bounded) into the report directory.

**Reporting runtime measurements.** With `response_format: session_result`, the
`SessionResult` may carry an optional `measurements` object for numbers the fixed
fields cannot hold, such as decode speed at given context lengths or time to first
token. Every value has a name and a unit. Both transports accept it:

```json
{
  "exit_code": 0,
  "final_message": "Decay sweep finished.",
  "measurements": {
    "schema_version": 1,
    "provenance": {"producer": "dsh-eval-harness", "producer_version": "e90c255"},
    "scalars": [
      {"id": "half_speed_context", "unit": "token", "value": 67000}
    ],
    "series": [
      {
        "id": "decode_tps",
        "unit": "tok/s",
        "axis": {"id": "requested_context_tokens", "unit": "token"},
        "points": [
          {"at": 8192, "value": 178.2},
          {"at": 131072, "value": 67.7},
          {"at": 262144, "availability": "MISSING", "reason": "request_timed_out"}
        ]
      }
    ]
  }
}
```

- `scalars` entries hold one value each. `series` entries hold ordered points along a declared `axis`; `at` must increase from one point to the next.
- A value that could not be measured is reported as `"availability": "MISSING"` with a `reason` code. It is never stored as `0`.
- skill-up validates the object and writes it to `result.json` and `report.json` as `engine_measurements`: on the case for a single-turn case, and on each turn for a multi-turn one. Whatever it rejects is listed in `engine_measurement_diagnostics`.
- Measurements are informational. They never change PASS/FAIL, pass rates or the benchmark, and an invalid `measurements` object never fails the case.
- JSON cannot express `NaN` or `Infinity`. A serializer that writes them as bare tokens (Python's `json.dumps` does by default) makes the whole `SessionResult` unparseable, and the case then errors. Serialize with `allow_nan=False` and report such a value as `MISSING`.

The field rules, unit spellings, size limits and diagnostic codes are in the [Measurements contract](../design/custom-engine.md#measurements-contract).

See `docs/design/custom-engine.md` for the full SessionInput / SessionResult schema your agent must conform to.

### MCP configuration

MCP supports `mode: real` and `mode: mocked`. `real` installs a real MCP server into Agents such as `claude_code`, `copilot`, `qodercli`, `codex`, or `qwen_code`; `mocked` makes `internal/mcp` generate a local stdio mock server that is then installed into the Agent like any other MCP server. For `codex`, a mocked server is instead defined on each `codex exec` command with `-c mcp_servers.<name>...` overrides, so nothing is written to the user's Codex config (`~/.codex/config.toml`). Its script is written to a temporary file for each run. A run fails early if that config already has a server with the same name, or if the mocked server's name is not usable as a Codex config key (letters, digits, `-` and `_`). For `copilot`, real and mocked servers are written to a private per-run file and loaded with `--additional-mcp-config @file`, so the user's Copilot MCP configuration is never modified.

HTTP MCP servers can be declared inline or pulled in via `config_ref`:

```yaml
mcp:
  servers:
    - name: agent-sandbox
      mode: real
      transport: http
      config_ref: evals/fixtures/mcp/agent-sandbox.yaml
```

A `config_ref` file supports:

```yaml
transport: http
endpoint: https://mcp.example.com/mcp?token=${MCP_TOKEN}
required_env:
  - MCP_TOKEN
headers:
  PRIVATE-TOKEN: ${PRIVATE_TOKEN}
```

stdio MCP servers use `command` and `args`:

```yaml
mcp:
  servers:
    - name: marker
      mode: real
      transport: stdio
      command: /usr/bin/python3
      args: [evals/fixtures/mcp/marker_server.py]
```

A mocked MCP server can use the built-in `filesystem` mock server directly:

```yaml
mcp:
  servers:
    - name: filesystem
      mode: mocked
```

Or define the mocked tools through `config_ref`:

```yaml
mcp:
  servers:
    - name: project-mgmt
      mode: mocked
      config_ref: evals/fixtures/mcp/project-mgmt.yaml
```

```yaml
tools:
  create_publish_plan_simple:
    description: Create a publish plan for a project release.
    input_schema:
      type: object
      properties:
        name: {type: string}
        planReleaseDate: {type: string}
      required: [name]
    response:
      default:
        id: 999
        name: "{{params.name}}"
        status: ONGOING
```

Each entry under `tools` defines one tool:

- `response` is required. Every call to the tool returns the value under its `default` key, or the whole value when there is no `default` key. String values can insert call arguments with the `params` template used in the example's `name` field, with an optional `| default:'<value>'` fallback. Adding `| json` to the placeholder inserts the argument as JSON text, such as `["bug","p1"]` for an array, where the plain placeholder inserts `bug,p1` and shows an object as `[object Object]`. The filter quotes and escapes a string, and writes `null` for a missing or null argument unless a `default` is also given. A default that is JSON itself, such as `[]`, is written as is, and any other default text as a quoted string. `response: null` returns null.
- `description` and `input_schema` are optional and set what the Agent sees in `tools/list`. Without them the Agent sees the description `Mocked MCP tool <name>` and an input schema that accepts any object, not the real server's descriptions and parameters, so it may pick tools differently than against the real server. An empty `description` also keeps the placeholder.
- `input_schema`, when set, must be a mapping with `type: object`, because MCP requires an object schema; an empty mapping (`{}`) is an error, while `input_schema: null` keeps the default. Nothing deeper is validated. The schema is advertised only: the mock does not check call arguments against it, so a call with missing or extra arguments still returns the response.
- `is_error: true` returns the `response` as a failed tool call: the result carries MCP's `isError: true`, which is how a real server reports that a tool ran and failed (a record that does not exist, a rejected request). Use it to test how the Skill handles a failing tool. It is optional and defaults to `false`; `is_error: null` keeps the default, and any other value that is not `true` or `false` is an error. `tools/list` does not show it, so the Agent learns of the failure only by calling the tool.
- A tool entry accepts only `description`, `input_schema`, `response` and `is_error`. Any other key, such as the MCP wire name `inputSchema`, is an error.

For example, a lookup that fails:

```yaml
tools:
  get_project:
    is_error: true
    response:
      default: "Project {{params.id}} not found"
```

And a response written as JSON text that echoes an array argument with the `json` filter:

```yaml
tools:
  label_issue:
    response:
      default: '{"labels": {{params.labels | json}}}'
```

A call with `labels: ["bug","p1"]` returns `{"labels": ["bug","p1"]}`.

Fixtures that use the `tool_responses` map keep working unchanged. Each entry there is the tool's `response`, and the tool gets the default metadata and always succeeds:

```yaml
tool_responses:
  create_publish_plan_simple:
    default:
      id: 999
      name: "{{params.name}}"
      status: ONGOING
```

One fixture may use both maps for different tools. A tool name declared under both `tools` and `tool_responses` is an error.

A mocked server built from a fixture behaves as follows:

- It uses stdio only. For `mode: mocked`, skill-up rejects `transport: http`, `endpoint`, `command`, and `args`.
- skill-up starts it with `node`, so `node` must be on `PATH` in the runtime. skill-up sets up Node.js only when it installs Claude Code, Codex, Copilot, Qwen Code, or OpenCode itself. A preinstalled engine CLI or the Qoder CLI does not bring Node.js with it.
- A call to a tool that the fixture does not declare returns an MCP protocol error. That is different from a declared tool with `is_error: true`, which returns a normal result marked as failed.

Environment-variable references support both `${VAR}` and full-value `$VAR` forms; the variable name must match `[A-Za-z_][A-Za-z0-9_]*`. Variables listed in `required_env` are injected into the Agent process; full env-var references inside `headers` are also recorded by name so the Agent can pick the right transport mechanism when installing the MCP server.

#### Per-case mocked MCP overrides

Eval-level `mcp.servers` is the default for every case. A case may declare its own `mcp.servers` to vary the mocked fixture while keeping the same server and tool names (introduced by SUP-0003). Servers are merged by `name`: a case-level entry with a matching name replaces that whole eval-level server, and a new name is appended. A case without `mcp` inherits the eval-level config unchanged.

```yaml
# eval.yaml — default fixture shared by all cases
mcp:
  servers:
    - name: project-mgmt
      mode: mocked
      config_ref: evals/fixtures/mcp/project-default.yaml
```

```yaml
# cases/project-open.yaml — same server/tool, different fixture
id: project-open
input:
  prompt: Check the project status and continue the publish plan.

mcp:
  servers:
    - name: project-mgmt
      mode: mocked
      config_ref: evals/fixtures/mcp/project-open.yaml
```

Rules and constraints:

- Case-level servers must use `mode: mocked` in the current MVP; real MCP per-case overrides are not yet supported.
- Replacement is whole-entry, not a field-level merge: provide the full server entry (`name`, `mode`, `config_ref`).
- `config_ref` is resolved relative to the Skill directory (where `SKILL.md` lives), **not** the case file directory — the same rule as eval-level MCP.
- Each case provisions and installs its own mocked server, so fixtures stay isolated even when `cases.parallelism > 1`.

### Choosing a runtime environment

| Environment   | When to use                                       | Example Skills                              |
| :-----------: | :-----------------------------------------------: | :-----------------------------------------: |
| `none`        | Plain-text I/O, no filesystem dependencies        | Command routing, Q&A, text generation       |
| `opensandbox` | Requires a remote sandbox service                  | Code review, project scaffolding, scripting |
| `docker`      | Local container isolation, no remote dependency    | Custom toolchains, reproducible CI, offline |

> **Tip:** if your Skill does not touch the filesystem, `none` avoids sandbox provisioning and is significantly faster.

#### Local agent home

Automatic local workspaces use `<system temp>/skill-up-*/workspace/`, with a
temporary run directory as their parent. `environment.agent_home` selects how
agent home settings are handled:

- `inherited` (default): keep the inherited home settings.
- `temporary`: use the run directory as a separate home for each case, benchmark
  arm and retry. This mode supports API-key-authenticated Claude Code, Codex,
  and Copilot runs.

Both modes use the same workspace layout, so switching modes does not change the
meaning of `..`. An explicit `--workspace` stays at the supplied path in both modes;
`temporary` gives it a separate temporary home.

```yaml
environment:
  type: none
  agent_home: temporary
```

In `temporary` mode, `HOME`, `USERPROFILE`, `CODEX_HOME`, `COPILOT_HOME`, and
`COPILOT_CACHE_HOME` point to the temporary root, so Codex's `auth.json` and
`sessions/` and Copilot's session state and cache stay outside workspace
artifacts and diffs. Session transcripts are collected from
`$CODEX_HOME/sessions`.

`CLAUDE_CONFIG_DIR`, XDG directories and Windows application-data directories
also live under the temporary home. These settings apply to setup steps, resumed
turns and judges. Environment overrides cannot redirect those paths back to a personal
home. Non-interactive shell startup files (`BASH_ENV` and `ENV`) are disabled.
The existing executable search path and other environment variables are retained.
Setup steps cannot rely on personal Git or package-manager configuration in this
home; supply required settings through setup commands or `environment.env`.

This initial mode requires explicit API credentials: `ANTHROPIC_API_KEY` or
`ANTHROPIC_AUTH_TOKEN` for Claude Code, `OPENAI_API_KEY` for Codex, and
`COPILOT_PROVIDER_BASE_URL` plus `COPILOT_PROVIDER_API_KEY` (or the equivalent
skill-up endpoint and API key configuration) for Copilot. The normal skill-up
credential configuration can supply them too. Codex initializes its API-key
login through stdin inside the temporary home before each invocation.
Personal login files and OS-keychain logins are not copied. Missing credentials
and unsupported run or judge engines fail before setup or agent execution.

In both modes, the whole temporary run directory is deleted when the case runtime
closes. With an explicit `--workspace`, the workspace is preserved and only a
temporary home, if requested, is deleted. `--no-delete` preserves the temporary
tree; temporary home locations are logged during setup.
Treat a preserved home as sensitive because an agent may store keys or session
state there.
This isolates conventional user configuration and state, not filesystem access:
workspace instructions, system-wide configuration and other inherited environment
variables remain available. Use a container for process isolation. Docker and
OpenSandbox reject `agent_home: temporary`.

#### Session cleanup

An evaluation deletes its workspace, but an agent CLI may keep per-workspace state outside it. Claude Code writes a project directory under `~/.claude/projects/<workspace-key>/` with the session transcript and a `memory/` folder, and qodercli writes `~/.qoder/projects/<workspace-key>/` (or `~/.qoder-cn/` for the CN edition) with the transcript, sub-agent transcripts under `<sessionID>/subagents/`, and `*-session.json` metadata, so repeated runs add up in the user's own session history.

`environment.cleanup_sessions: true` (or `--cleanup-sessions`) removes that directory together with the workspace. It is off by default because it deletes user-visible history, and `claude_code` and `qodercli` implement it today:

```yaml
environment:
  type: none
  cleanup_sessions: true
```

An explicit `--cleanup-sessions=false` overrides `cleanup_sessions: true`; only an unset flag falls back to the config.

`--no-delete` wins: the workspace and the sessions are both preserved, and the run reports that cleanup was skipped. Cleanup also does not run for an externally owned workspace (`--workspace`), when the runtime keeps the workspace, or when ownership cannot be proven. Ownership is parsed from each transcript's recorded working directory, not searched for as a string, so a path inside a tool argument never counts; a directory is removed only when every transcript in it records this workspace, and it is kept when the transcripts disagree, do not parse, or record nothing. Two workspaces whose paths differ only in punctuation share one project directory, so it is left untouched. For an agent that does not implement cleanup the run reports that it is unsupported; `qwen_code` falls in that group because its chat files record no working directory, so ownership cannot be proven.

#### Branching setup by experiment group

The framework injects `SKILL_UP_VARIANT` before setup and keeps it available to subsequent runtime commands in `none`, Docker, and OpenSandbox. It identifies the scheduled execution configuration: currently `with_skill` or `without_skill`. Non-benchmark runs use `with_skill`, even when the Skill list is empty; this does not prove that a Skill was installed or invoked. Future configurations may use other names (for example, `v1.0` or `v1.1`); custom groups are not enabled by this variable alone.

`SKILL_UP_VARIANT` is reserved: defining it in `environment.env` is an error, including an empty or matching value. The framework overrides an inherited host value and any MCP-provided value with the actual task configuration, without changing the host process environment. Cases, variants, retries, and iterations receive their own runtime environment.

```yaml
environment:
  type: none
  setup_steps:
    - run: |
        case "$SKILL_UP_VARIANT" in
          with_skill)    bash /opt/eval/init-with.sh ;;
          without_skill) bash /opt/eval/init-without.sh ;;
          *) exit 1 ;;
        esac
benchmark:
  enabled: true
```

The scripts must already exist in the selected runtime; case fixtures are uploaded **after** setup. POSIX shell syntax is shown above. Local qodercli can use this setup with `environment.type: none`; benchmark tasks still use independent workspaces and generate the existing comparison report. The existing restriction on `--workspace` with benchmark remains in effect.

#### OpenSandbox configuration

When `environment.type: opensandbox` is used, sandbox auth is read from the `OPENSANDBOX_API_KEY` environment variable. Non-secret options such as service URL or extension flags belong in `environment.kwargs`. The Agent runtime handles its own binary path; you usually do **not** need to set `PATH` inside the eval config.

> **Known limitation:** OpenSandbox workspace file checks (`Exists` and `ReadFile`) reject paths containing `$` because the service expands environment variables in file paths. A literal filename such as `report-$VERSION.txt` therefore returns an error on OpenSandbox. This is tracked upstream at <https://github.com/opensandbox-group/OpenSandbox/issues/2960>.

```yaml
environment:
  type: opensandbox
  image: registry.example.com/your-org/sandbox-base:latest
  workspace_mount: /workspace
  ready_timeout_seconds: 300
  kwargs:
    base_url: https://agent-sandbox.example.com
    extensions: '{"profile":"ci"}'
    request_timeout_seconds: "900"
    file_transfer_parallelism: "8"
```

Common fields:

| Field | Description |
| --- | --- |
| `image` | Sandbox image; falls back to the OpenSandbox runtime default when omitted. |
| `workspace_mount` | Workspace path inside the sandbox; defaults to `/workspace`. |
| `env` | Environment variables injected into sandbox commands. To extend `PATH`, use `PATH: $CUSTOM_BIN:$PATH` — the runtime expands it inside the sandbox. |
| `setup_steps` | Init commands executed inside the workspace after the sandbox starts. |
| `kwargs.base_url` | OpenSandbox service URL; can also be set via `OPENSANDBOX_BASE_URL`. |
| `kwargs.extensions` | OpenSandbox extension config as a JSON string. |
| `kwargs.request_timeout_seconds` | Request timeout for the OpenSandbox SDK, as a whole number of seconds such as `"900"`. Defaults to 30 seconds when omitted or `"0"`. A negative value or one that is not a whole number, such as `"15m"`, logs a warning and uses the default. |
| `kwargs.file_transfer_parallelism` | Number of concurrent file downloads per directory. Defaults to 8. A nonpositive or invalid value logs a warning and uses 8. Values above 64 log a warning and use 64. |

#### Docker configuration

When `environment.type: docker` is used, the agent runs inside a local Docker container. This provides container-level isolation (filesystem, process, network) without any remote service dependency.

**Prerequisites:** a working `docker` CLI on PATH and a running Docker daemon. The runtime does not pull images automatically — run `docker pull <image>` beforehand.

```yaml
environment:
  type: docker
  image: node:22                    # Required — must be pre-pulled locally
  workspace_mount: /workspace       # Default: /workspace
  env:
    NPM_CONFIG_REGISTRY: https://registry.npmmirror.com
  setup_steps:
    - run: npm install -g typescript
  entrypoint: ["sleep", "infinity"] # Override container entrypoint (default: sleep infinity)
```

Common fields:

| Field | Description |
| --- | --- |
| `image` | **Required.** Docker image name. Must be available locally (pre-pull with `docker pull`). |
| `workspace_mount` | Workspace path inside the container; defaults to `/workspace`. Must be absolute. |
| `env` | Environment variables injected into container commands. |
| `setup_steps` | Init commands executed inside the container after it starts. |
| `entrypoint` | Override the container's ENTRYPOINT. Defaults to `["sleep", "infinity"]`. |
| `network_policy` | `deny_all` creates the container with `--network=none` (no network access). `allow_declared` is not yet supported — use `opensandbox` if you need FQDN-level egress filtering. |

> **Tip:** Docker runtime is a good fit for evaluations that need custom system packages, specific language runtimes, or offline/air-gapped environments. For remote sandboxing with managed infrastructure, use `opensandbox` instead.

---

## case.yaml — evaluation case

Each `.yaml` file under `cases/` defines one case: *what prompt to send* and *how to verify the result*.

### Single-turn case

Most scenarios only need a single-turn prompt:

```yaml
id: find-null-bug
title: Should detect a null pointer bug
description: Verify that the Skill catches null dereferences during code review

input:
  prompt: |
    Review the current diff and report findings.

context:
  repo_fixture: evals/fixtures/repos/null-check-bug    # Load a repo template
  git:
    init: true
    checkout: main
    apply_diff: evals/fixtures/diffs/null-check.patch

constraints:
  timeout_seconds: 180
  max_turns: 8

expect:                           # Cheap gating checks
  must_contain:
    - "null"
    - "bug"
  must_not_contain:
    - "LGTM"
  exit_code: 0

judge:                            # Quality grading
  type: rule_based
  success:
    - output_contains:
        all: ["null", "bug"]
    - exit_code: 0
```

---

## Case context

`context` prepares the initial workspace for a case.

### Load a repository template

```yaml
context:
  repo_fixture: evals/fixtures/repos/my-project    # Copy contents into the workspace
```

### Git operations

```yaml
context:
  repo_fixture: evals/fixtures/repos/my-project
  git:
    init: true
    checkout: feature-branch
    apply_diff: evals/fixtures/diffs/my.patch
    remotes:
      - name: origin
        url: https://github.com/user/repo
```

### Inline files

```yaml
context:
  files:
    "src/main.py": |
      def hello():
          print("Hello World")
    "config.json": |
      {"debug": true}
```

---

## Multi-turn conversations

Use `input.turns` instead of `input.prompt` when your evaluation requires
multiple sequential interactions with the agent — for example, iterative
refinement, phase-gated workflows, or clarification loops.

### When to use `input.prompt` vs `input.turns`

| Scenario | Use |
|----------|-----|
| Single instruction, judge the final output | `input.prompt` |
| Multi-step workflow with inter-turn gates | `input.turns` |
| Iterative refinement (e.g. "now improve naming") | `input.turns` |
| Agent must reject invalid requests mid-conversation | `input.turns` |

### Basic multi-turn case

```yaml
input:
  turns:
    - role: user
      content: "Implement a binary search function in Go."
      post_condition:
        must_contain_all: ["func", "binary"]
        on_fail: fail
    - role: user
      content: "Add unit tests for the function you wrote."
      post_condition:
        must_contain_any: ["Test", "t.Run", "testing"]
        on_fail: fail
```

The final response the judge receives is the reply of the last turn that ran.
To check an earlier turn's reply, use a per-turn rule such as
`turn_response_contains`.

### Simulated user replies

Configure a separate model for the simulated user in `eval.yaml`:

The model ID below is a placeholder, not a runnable configuration. For a
live-tested local OpenCode/DashScope configuration, see
[the user simulator example](https://github.com/alibaba/skill-up/tree/main/examples/user-simulator).

```yaml
user_simulator:
  provider: simulation
  protocol: openai
  model: your-model-id
  timeout_seconds: 30
```

Set `protocol: openai` for OpenAI Chat Completions, or `protocol: anthropic`
for Anthropic Messages. Set `SIMULATION_API_KEY` and
`SIMULATION_BASE_URL`, or configure the same provider in
`~/.skill-up/credentials.yaml`. For `provider: openai`, the standard OpenAI
endpoint is used when no base URL is configured. The simulator runs outside the
agent workspace and uses its own model connection. For `provider: anthropic`
with `protocol: anthropic`, `ANTHROPIC_API_KEY` and optional
`ANTHROPIC_BASE_URL` configure the connection; the official endpoint is the fallback.
Custom providers require an explicit base URL for their selected protocol.
Anthropic replies are bounded to 1024 output tokens with thinking disabled;
truncated responses and tool calls are rejected.

In a case, `user_simulator.scenario` describes the user's goal and known
information. A `respond` turn generates one user message from the scenario,
the turn instruction, and the preceding conversation. Fixed `content` turns
can appear before or after it:

```yaml
user_simulator:
  scenario: |
    Generate a staging configuration with two replicas.
    Do not approve deployment. Do not invent missing information.
input:
  turns:
    - role: user
      content: "Create a deployment configuration."
    - role: user
      respond: "Answer the agent's current configuration question."
    - role: user
      content: "Change the replica count to three."
```

For a conversation whose later turns are fully determined by the simulator,
provide a fixed opening prompt and omit `turns`:

```yaml
user_simulator:
  scenario: |
    Generate a staging configuration with two replicas.
    Answer follow-up questions, reject deployment, and end when the
    configuration and verification steps have been explained.
input:
  prompt: "Create a deployment configuration."
constraints:
  max_turns: 8
```

The initial prompt counts as turn one. The evaluator enforces `max_turns` and
records a limit error when the simulator asks to continue beyond it. A
simulator stop ends the dialogue and is recorded in the turn results; the
configured judge still determines PASS or FAIL. Simulated cases require an
engine that supports session resumption.

### `post_condition` — inter-turn gate

`post_condition` checks the agent's response after each turn. It is a **gate**,
not a replacement for the judge. Use it to ensure the conversation stays on
track before sending the next turn.

Fields:

- `must_contain_all`: all strings must appear in the response.
- `must_contain_any`: at least one string must appear.
- `must_not_contain`: none of the strings may appear.
- `on_fail`: what happens when the condition fails:
  - `fail` (default): mark the case as FAIL immediately.
  - `skip_remaining`: skip all subsequent turns; the case result depends on
    what the judge sees. The final response the judge receives is the reply of
    the turn that failed the condition, not an earlier turn's.

### `capture` — template variables

Capture values from a turn response for use in later turns:

```yaml
input:
  turns:
    - role: user
      content: "Generate a session token."
      capture:
        - variable: token
          pattern: "token[=: ]+(?P<value>[A-Za-z0-9]+)"
    - role: user
      content: "Verify the token {{token}} is valid."
```

Capture semantics:

- Named group `(?P<value>...)` is preferred; if absent, exactly one unnamed
  capture group is allowed.
- Extractor type: `pattern` (regex) or `jsonpath` — specify exactly one.
- No match or empty value → the case enters ERROR state.
- Variables are scoped to the current case execution only (never shared across
  cases, retries, or baseline variants).
- Referencing an unknown variable fails the turn before the agent is invoked.

### Agent support matrix

| Engine | Multi-turn support | Mechanism |
|--------|-------------------|------------|
| `claude_code` | Yes | `--resume` flag with session ID |
| `qodercli` | Yes | `-r <session-id>` flag |
| `codex` | Yes | `codex exec resume <thread-id>` command |
| `antigravity` | Yes | `agy --conversation <conversation-id>` |
| `copilot` | Yes | `--resume <session-id>` flag |
| `kiro` | Yes | `kiro-cli chat --resume-id <session-id>` |
| `opencode` | Yes | `opencode run --session <session-id>` |
| `qwen_code` | Not yet | Falls back to batch mode |
| `custom` | Opt-in | `conversation_mode: stateful` with `SessionInput.session_id`; otherwise batch mode |

When an agent does not implement session resumption, all scripted turns are sent
in a single run. A warning is logged.

### Per-turn judge assertions

The rule-based judge supports per-turn assertions:

```yaml
judge:
  type: rule_based
  success:
    - turn_response_contains:
        turn: 1
        contains_all: ["binary_search"]
    - turn_response_not_contains:
        turn: 2
        not_contains: ["TODO", "FIXME"]
    - tool_called_in_turn:
        turn: 1
        name: write_file
        args:
          path: "search.go"
    - tool_not_called_in_turn:
        turn: 2
        name: delete_file
```

These rules read turn results, which only a case with `input.turns` or
`user_simulator.scenario` records. Validation rejects them on a case that has
only `input.prompt`, whether the rule sits in the case's own judge or in a judge
the case inherits from `eval.yaml`.

The engine must also support session resumption (see the Agent support matrix
above). An engine that falls back to batch mode, such as `qwen_code`, gets all
scripted turns in a single run and records no turn results. Validation accepts
the case, but every per-turn rule then counts as not met: a `success` rule
fails, and a `failure` rule never fires, so `tool_called_in_turn` under
`failure` can miss a tool call. For batch-mode runs, use the run-wide rules such
as `tool_called`.

Failure behavior:

- Missing turn (not executed) → assertion fails.
- Skipped/failed/errored turn → assertion fails (only "completed" turns are
  assertable).

---

## Grading strategies

Grading happens in two layers: **expect** (gating checks) and **judge** (quality assessment).

Both are optional. A case with no judge rule, no `expect` check and no turn `post_condition` has nothing to grade it: it can pass without anything checking the Agent's output. `validate` and `run` print a warning that names such a case. An empty list, or a `rule_based` judge without rules, counts as no check.

### expect — fast gating

`expect` is a zero-cost local check. If `expect` fails, `judge` is skipped.
The case is FAIL, and configured judge assertions still count in the assertion
pass-rate denominator with no credit. Reports mark them `skipped: true` to
separate unexecuted checks from evaluated failures. For a single judge, scoring
counts each configured expect rule type plus each judge criterion (each success
and failure rule for `rule_based`, or one outcome for `script`). Agent-judge
thresholds still apply only to judge criteria. Internal benchmark pass rates
count passed cases; Anthropic-compatible benchmark pass rates average each run's
assertion pass rate.

```yaml
expect:
  must_contain:                 # Output must contain ALL of these
    - "review"
    - "bug"
  must_not_contain:             # Output must NOT contain any of these
    - "LGTM"
    - "error"
  exit_code: 0                  # Expected exit code
  files_exist:                  # Files that must exist
    - "review.md"
    - "output.json"
  files_not_exist:              # Files that must not exist
    - "temp.log"
  file_contains:                # Files must contain specific text
    - path: "review.md"
      content: "security"
  golden_file: "expected.txt"   # Compare output to golden file
```

#### Default expect checks

Define common expect checks once in `cases.defaults.expect` instead of repeating them in every case:

```yaml
# In eval.yaml
cases:
  defaults:
    expect:
      exit_code: 0
      must_not_contain:
        - "TODO"
        - "I cannot"
      files_exist:
        - "result.json"
```

Each case can add to or override these defaults:

```yaml
# In case.yaml
expect:
  must_contain:
    - "SPECIAL_OK"              # Added to defaults
  exit_code: 1                  # Overrides default exit_code
```

**Merge semantics:**

- **Slice fields** (`must_contain`, `must_not_contain`, `files_exist`, `files_not_exist`, `file_contains`) are **appended** and de-duplicated (defaults first).
- **Scalar fields** (`exit_code`, `golden_file`) are **overridden** by the case when set.
- If no case-level `expect` is defined, defaults are used as-is.
- The merged expect runs before judge; a failing merged expect skips judge execution.

### judge: rule_based — deterministic rules

Decide pass/fail by declarative rules — fully deterministic and reproducible:

```yaml
judge:
  type: rule_based
  success:                                    # All conditions must be met
    - output_contains:
        all: ["bug", "null"]                  # Must contain ALL
        any: ["suggest fix", "recommend"]     # Must contain at least one
        not: ["LGTM"]                         # Must NOT contain
    - output_matches:                         # Go regexp patterns against final output
        all: ["(?m)^## Status$", "(?m)^## Evidence$"]
        any: ["(?i)pass", "(?i)success"]
        not: ["(?i)api[_-]?key\\s*="]
    - exit_code: 0
    - tool_called:                            # Agent must invoke this tool
        name: "mcp__github__create_pull_request"
        args:                                 # Partial-match against tool args
          title: "Fix null check"
  failure:                                    # If ANY rule matches → immediate fail
    - output_contains:
        any: ["no changes needed", "code is correct"]
    - output_matches:
        any: ["BEGIN PRIVATE KEY"]
```

> **Evaluation order:** `failure` outranks `success`. If any `failure` rule matches, the case fails immediately. Otherwise every `success` rule must pass.

Each rule item accepts one matcher. Older versions evaluated only the first recognized matcher in an item. An item with multiple matchers now fails validation.

To require several success conditions, put each matcher in its own `success` item. Split a `failure` item only if each condition should independently fail the case. If failure requires both conditions, express them together in a single check, such as a script judge.

> **MCP tool names:** `tool_called`, `tool_called_in_turn`, and `tool_not_called_in_turn` compare `name` exactly with the tool name the Agent Engine recorded. Claude Code, Codex, and Qoder CLI record MCP tools as `mcp__<server>__<tool>`, where `<server>` is the server `name` from `mcp.servers`. Copilot records them as `<server>-<tool>`.

`output_contains` performs literal substring checks. Use `output_matches` when you need regular expressions; patterns use Go `regexp` syntax and invalid patterns fail config validation. A matcher that is present but lists no values is rejected by config validation: an empty `output_contains`, `output_matches`, `turn_response_contains`, or `turn_response_not_contains` would otherwise be reported as passing with zero checks. The same applies to the empty entry: an empty literal is a substring of every response and an empty pattern matches every response, so `all: [""]` cannot keep the false-positive pass. Whitespace is not empty — `["\n"]` checks that the output is a single line and `["  "]` rejects a double space, and both are compared as written.

### judge: script — custom script

Run your own script (in any language) to grade results:

```yaml
judge:
  type: script
  script_path: evals/fixtures/scripts/check-quality.sh
  timeout_seconds: 30
```

Script contract:

- Exit code **0** = pass, anything non-zero = fail
- Working directory is the case workspace root
- Available env vars: `$EVAL_FINAL_MESSAGE`, `$EVAL_EXIT_CODE`
- `$EVAL_TRANSCRIPT_PATH` is set only when a transcript was produced; otherwise it is empty
- Stdout from the script is captured as the grading rationale in the report

### Multiple independent judges

For execution contracts, isolation limits, and planned extensions, see the
[Multi-judge design](../design/multi-judge.md).

Use `judges` when one agent run needs both a deterministic check and semantic review:

```yaml
judges:
  - id: functional
    type: script
    script_path: evals/fixtures/scripts/check-quality.sh
    timeout_seconds: 30
  - id: semantic
    type: agent_judge
    model: dashscope/qwen3.8-max
    criteria:
      - "The result meets the user's intent"
    pass_threshold: 0.7
```

The model example uses the OpenCode/DashScope engine configuration above. An Agent judge inherits the configured engine and endpoint; changing only its model does not select another engine. See the [live code-stats example](../../examples/code-stats/README.md) for a verified configuration.

Each member has its own status, assertions, diagnostics, and artifacts. All members inspect the same agent execution; the evaluated agent does not run again. `expect` remains a gate: if it fails, all judges are skipped. Otherwise every member runs, even if an earlier member fails or errors. The case passes only when every member passes. List order controls execution order but does not pass data between judges.

`judges` can be defined at eval or case level. A case-level list replaces the full eval-level list. A case-level singular `judge` also replaces an eval-level list. A document cannot contain both `judge` and `judges`, and member IDs must be unique lowercase identifiers containing letters, digits, `_`, or `-`.

Judges run sequentially in the same case runtime (`none`, Docker, or OpenSandbox), after one evaluated-Agent execution. Each Agent judge starts a fresh session rather than resuming the Agent or a previous judge. Installed dependencies, background services, mounted volumes, environment variables and network policy stay available because the runtime is reused. No filesystem snapshot or restore capability is required.

The runtime filesystem is shared: a judge's changes are visible to later judges. Use read-only checks when every judge must observe unchanged output. Verdicts, timeouts, context materials and session artifacts are recorded separately under each judge's ID; this does not provide filesystem or external-service isolation. The case runtime is cleaned up after all judges finish, using the configured lifecycle policy.

#### OpenSandbox shared-runtime verification

OpenSandbox judges use the running case sandbox directly; they do not call native
snapshot, restore, pause or resume APIs. Each Agent judge uses a fresh review
session, while installed tools, filesystem changes and the case's network policy
remain in the same sandbox. Cleanup follows the normal case lifecycle.

To run the gated live-service test, configure `OPENSANDBOX_API_KEY`,
`OPENSANDBOX_BASE_URL` and `OPENSANDBOX_IMAGE` in your environment:

```bash
SKILL_UP_OPENSANDBOX_JUDGE_E2E=1 go test -tags e2e -run TestOpenSandboxSharedJudgeEnvironment -v ./e2e
```

The test creates temporary sandboxes with a five-minute TTL and test metadata.
It runs one Agent fixture, a script judge and two fresh Agent-judge fixture
sessions sequentially. It checks shared file changes, setup and Agent-installed
dependencies outside the workspace, environment configuration and per-judge
material readback. It covers PASS/PASS/PASS and script FAIL / both Agent judges
PASS / aggregate FAIL. The fixture exercises the actual judging pipeline without
calling a model provider. Actual service egress enforcement requires a separate
network test; this test does not claim external-service isolation.

To verify the real OpenCode provider path, also inject `JUDGE_LIVE_API_KEY`,
set `SKILL_UP_OPENCODE_JUDGE_BASE_URL` and `SKILL_UP_OPENCODE_JUDGE_MODEL` for an
OpenAI-compatible provider, then run:

```bash
SKILL_UP_OPENCODE_JUDGE_E2E=1 go test -count=1 -tags e2e -run '^TestOpenSandboxOpenCodeJudgeProvider$' -v ./e2e
```

This separate test starts the real OpenCode CLI and makes live model requests.
The runner fixture seeds a conflicting provider endpoint and key; two independent
judges must override them, pass their rubric and return different session IDs.
It uses a fifteen-minute sandbox TTL and normal case deletion. Optionally pin
OpenCode with `SKILL_UP_OPENCODE_JUDGE_VERSION` (validated with `1.14.24`).

To exercise an omitted `judge.engine.model.base_url`, set
`SKILL_UP_OPENCODE_JUDGE_PROVIDER=openai` (or `anthropic`), leave
`SKILL_UP_OPENCODE_JUDGE_BASE_URL` unset, and supply the native provider's model
and key through the same variables. The test still seeds a conflicting runner
provider; the independent judge must use its native default endpoint. Provider
initialization removes the selected provider's inherited inline settings while
preserving case MCP configuration, unrelated providers and other OpenCode settings.

For a local HTTP-routing regression with OpenCode installed, run:

```bash
SKILL_UP_OPENCODE_ORDER_E2E=1 go test -count=1 -tags e2e -run '^TestOpenCodeJudgeConnectionOrder$' -v ./e2e
```

This test uses two loopback recording endpoints with fixture keys and fixed HTTP
400 responses. It checks independent/legacy judge ordering against actual CLI
requests without a model service; it does not test successful model grading.

A separate configuration-only smoke test installs and preflights the real
OpenCode CLI in an OpenSandbox, resets a conflicting OpenAI provider, and reads
back the preserved MCP and unrelated provider settings. It needs the sandbox
variables above but no model-provider key or native-provider connectivity:

```bash
SKILL_UP_OPENCODE_CONFIG_E2E=1 go test -count=1 -tags e2e -run '^TestOpenSandboxOpenCodeDefaultRouting$' -v ./e2e
```



Reports show gates, member results, and the overall decision separately. `evaluation.json` stores the complete grouped result; `grading.json` contains one top-level expectation per judge for compatibility. Adding Agent criteria does not change a script judge's weight. Multiple cases can reference the same `script_path` today; packaging helper files with a script is a separate feature.

### judge: agent_judge — LLM rubric

Let an LLM grade against rubric criteria — useful when semantic understanding is required:

```yaml
judge:
  type: agent_judge
  model: dashscope/qwen3.8-max        # Model used by the judge
  skills:                                   # Optional: judge-only Skills
    - source: local_path
      path: evals/fixtures/judge-rubric
  criteria:                                  # Natural-language rubric
    - "Identifies a real bug with an accurate location"
    - "Does not flag correct code as a bug"
    - "Recommendations are actionable, not generic"
  pass_threshold: 0.7                        # Default 0.7
  timeout_seconds: 60                        # Optional: bound a single judge call (0 = no judge-level deadline, parent case timeout still applies)
```

To select a judge independently from the evaluated agent, replace `judge.model`
with a complete `judge.engine` block:

```yaml
judge:
  type: agent_judge
  engine:
    name: claude_code
    model:
      provider: anthropic
      name: claude-sonnet-4-6
  criteria:
    - "The result satisfies the task requirements"
```

`judge.engine` and `judge.model` are mutually exclusive. An independent engine
requires its own `name`, `model.provider`, and `model.name`; it supports the same
`version`, `kwargs`, `model.base_url`, and `custom` fields and environment expansion
as the run engine. It does not inherit the runner's model, CLI overrides, kwargs,
custom configuration, or resolved connection. Credentials and endpoints resolve
from the judge's own provider and adapter protocol using the existing credential
configuration. No provider-to-engine inference is performed.

Legacy `judge.model` keeps the runner engine and compatible provider-scoped
fallbacks. Known native OpenAI/Anthropic protocol mismatches and model overrides
that the adapter would discard fail before the evaluated agent runs. A gateway
using a native provider name with another protocol must explicitly configure that
protocol's endpoint in `credentials.yaml`.

Each `agent_judge` result names the agent that graded the case in its
`judge_context`: the `engine`, plus the `provider` and `model` that skill-up
forwarded to it. A value skill-up did not forward is omitted rather than filled
in from the request: a Codex judge given a model override without a provider
override is written with `model` and no `provider`, because Codex's local
configuration picks the route. `observed_model` appears only when the adapter
captures a model reported by the engine itself, and not every adapter does. When
it is absent, the model that actually ran is unknown; that does not mean it
differs from the evaluated agent's. Check `judge_context` before trusting a
score: a judge that runs the evaluated agent's own model grades its own output
and tends to favor it.

For a singular case-level `judge`, an explicit `engine` replaces the entire eval
judge engine; an explicit legacy `model` selects the legacy mode. If neither is
set, the eval's engine/model selection is inherited. `judges` lists retain their
existing full-list replacement semantics; members do not inherit a singular
judge's defaults.

When the eval uses a singular `judge`, an omitted, empty or null case-level
`judge` inherits it. A non-empty case-level block without `type` also inherits
the eval judge, ignoring every field in the case block; `validate` and `run`
warn about this. Set `type` explicitly to apply a case override. When the eval
uses a `judges` list, a case-level `judge` without `type` remains an error.

The judge continues to use the case runtime; there is no `judge.environment`.
An independent judge's CLI is installed and checked in Docker/OpenSandbox during
the judge phase, after the evaluated agent completes. In `none`, install all
required CLIs beforehand; skill-up only checks them. Version selection follows
the existing adapter rules. Single judges retain the existing shared-runtime
behavior. Multiple judges also reuse the same case runtime sequentially, each
starting a fresh session; their filesystem state is shared.

`judge.skills` is supported only for `agent_judge`. These Skills are installed
into the judge agent, not the run agent, and top-level `skills` are not
automatically installed into the judge. In benchmark mode, judge Skills are
installed for both `with_skill` and `without_skill` runs because they are
grading tooling, not the Skill under test. Installation uses each Agent
adapter's native Skill mechanism; skill-up does not concatenate Skill files
into the judge prompt.

`agent_judge` materializes review context into files and injects a small
materials table into the judge prompt. When `judge.context` is omitted, the
default profile is `standard`: `final_message` is included inline, while
`transcript` and `workspace_diff` are provided as file references to avoid
large prompt/argv failures.

Use `minimal` for long repository-change benchmarks where the judge should rely
on explicit attachments or script outputs instead of the full conversation:

```yaml
judge:
  type: agent_judge
  model: dashscope/qwen3.8-max
  context:
    profile: minimal                         # transcript/diff omitted, final_message truncated
    attachments:
      - path: evals/fixtures/diff-result.json
        label: diff_result
  criteria:
    - "Determine whether the reported changes satisfy the expected rules."
```

Per-field modes are available when you need to tune the profile:

```yaml
judge:
  type: agent_judge
  context:
    profile: standard
    final_message: include                   # include | truncate | file_ref | omit
    transcript: file_ref                     # include auto-downgrades to file_ref above limits.max_bytes
    workspace_diff: file_ref
    generated_files: index                   # index | include | omit
    limits:
      max_bytes: 65536
      workspace_diff_max_lines: 500          # keep the first 500 diff lines
```

`workspace_diff_max_lines` cuts both the inline diff and the `workspace.diff`
file, so the judge cannot read the lines after the limit. When lines are
dropped, the materials table tells the judge, and `manifest.json` records
`truncated: true` with the full diff size in `original_bytes`.

> **Cost note:** `agent_judge` consumes additional tokens. Prefer `expect` or `rule_based` for deterministic checks and reserve `agent_judge` for assertions that genuinely require semantic understanding.

---

## Benchmark mode

Setting `benchmark.enabled: true` runs every case **twice**:

1. **with_skill** — Skill installed (treatment)
2. **without_skill** — Skill removed (baseline)

The diff highlights the value the Skill adds (pass-rate uplift, time/token deltas).
For one-off comparisons, `skill-up run ./evals/eval.yaml --baseline` enables the
same mode without changing `eval.yaml`.

```yaml
benchmark:
  enabled: true
```

> **Note:** benchmark mode doubles wall time and token spend. It is disabled by default.

---

## Credentials

Evaluations call Agent Engines and may call model APIs. You can inject
credentials through skill-up, or omit them when the selected engine can use an
existing local login. Credential resolution order, highest priority first:

### 1. CLI flag (transient override)

```bash
skill-up run ./evals/eval.yaml --api-key sk-xxx
```

### 2. Environment variables (recommended)

```bash
export ANTHROPIC_API_KEY=sk-ant-xxx
export OPENAI_API_KEY=sk-xxx
skill-up run ./evals/eval.yaml
```

Variables follow the `<PROVIDER>_<FIELD>` pattern. Supported fields: `API_KEY`, `BASE_URL`, `MODEL`.

| Provider  | API Key             | Base URL             | Model              |
| :-------: | :-----------------: | :------------------: | :----------------: |
| anthropic | `ANTHROPIC_API_KEY` | `ANTHROPIC_BASE_URL` | `ANTHROPIC_MODEL`  |
| openai    | `OPENAI_API_KEY`    | `OPENAI_BASE_URL`    | `OPENAI_MODEL`     |
| other     | `<PROVIDER>_API_KEY`| `<PROVIDER>_BASE_URL`| `<PROVIDER>_MODEL` |

A `.env` file at the project root is also auto-loaded on startup.

### 3. Config file (persistent)

Create `~/.skill-up/credentials.yaml`:

```yaml
providers:
  anthropic:
    api_key: sk-ant-xxx
  openai:
    api_key: sk-xxx
    base_url: https://api.openai.com/v1    # Optional, useful for proxies
```

### Common connection recipes

#### Use an existing local login

Keep the provider, model, and API key empty and use the host runtime. skill-up
checks that the CLI is installed, but does not make a token-consuming request
to validate its login. The first real case run performs that validation.

```yaml
environment:
  type: none
engine:
  name: codex                 # also applies to claude_code, qodercli, and qwen_code
  model: {}
```

Agent-native configuration and login databases remain owned by the CLI. A host
login is not automatically copied into Docker or OpenSandbox runtimes.

#### Inject a named provider connection

Use an explicit provider when the model identifier should not select the
credential namespace. Provider-scoped environment variables supply the
connection without putting secrets in the eval file:

```bash
export DASHSCOPE_API_KEY=your-key
export DASHSCOPE_BASE_URL=https://dashscope.example.com/compatible-mode/v1

skill-up run ./evals/eval.yaml \
  --engine codex \
  --provider dashscope \
  --model qwen3-coder-plus
```

The engine selects the protocol; the provider selects the credential and
endpoint namespace. In this example Codex uses DashScope's OpenAI-compatible
endpoint.

#### Configure one gateway for multiple protocols

A provider entry may define protocol-specific endpoints. The selected engine
chooses one endpoint; skill-up does not infer an engine from the provider:

```yaml
# ~/.skill-up/credentials.yaml
providers:
  company_gateway:
    api_key: <gateway-api-key>
    openai:
      base_url: https://gateway.example.com/openai/v1
    anthropic:
      base_url: https://gateway.example.com/anthropic
      auth_mode: bearer  # Only for an endpoint requiring Authorization: Bearer
```

```yaml
# eval.yaml
engine:
  name: codex
  model:
    provider: company_gateway
    name: team/model-v2
```

Changing the engine to `claude_code` selects the Anthropic-compatible endpoint
under the same provider namespace. With a provider-resolved credential,
Claude Code now uses only `ANTHROPIC_API_KEY` (`x-api-key`) by default. Existing
gateways that require `Authorization: Bearer` must set `auth_mode: bearer` as
shown above after upgrading. You can also set it at the provider level or
override it with `engine.kwargs.auth_mode: bearer`. Omit the setting for gateways
that accept `x-api-key`. If skill-up does not inject a credential, existing
runtime authentication variables are left untouched.

#### Opaque and legacy slashed model IDs

With `--provider`, the entire `--model` value is opaque, including `/`:

```bash
skill-up run ./evals/eval.yaml \
  --engine codex \
  --provider company_gateway \
  --model team/model-v2
```

Without `--provider`, the historical `provider/model` form remains supported
for existing engines when the prefix is a known or configured provider:

```bash
skill-up run ./evals/eval.yaml --engine codex --model openai/gpt-5.4
```

An unknown prefix is preserved as part of the model ID rather than being
guessed as a provider.

### qodercli credentials

qodercli authentication is **completely separate** from model-layer credentials such as `ANTHROPIC_API_KEY`. The two layers cannot be mixed.

| Layer              | Environment variable             | Purpose                                                  |
| :----------------: | :------------------------------: | :------------------------------------------------------: |
| qodercli service   | `QODER_PERSONAL_ACCESS_TOKEN`    | Authenticates against the qodercli service               |
| qodercli CN service | `QODERCN_PERSONAL_ACCESS_TOKEN` | Authenticates against Qoder CLI CN                        |
| Model layer        | `ANTHROPIC_API_KEY`, etc.        | Managed internally by qodercli; users do not configure it |

Setup:

```bash
# Option 1: export the env var directly
export QODER_PERSONAL_ACCESS_TOKEN=your_token_here

# Option 2: write it into the project root .env file
echo 'QODER_PERSONAL_ACCESS_TOKEN=your_token_here' >> .env
```

Select Qoder CLI CN with `engine.kwargs.edition: cn`. Its official credential
is `QODERCN_PERSONAL_ACCESS_TOKEN`; `skill-up` also accepts the local input alias
`QODER_CN_ACCESS_TOKEN` and forwards its value under the official name. This is
useful when a secret manager or macOS Keychain injects the shorter alias without
exposing the value in an eval file:

```yaml
engine:
  name: qodercli
  kwargs:
    edition: cn
```

> **Tip:** The selected edition's PAT is optional. When unset, Global falls back to `~/.qoder/` and CN to `~/.qoder-cn/`. Project-level settings and Skills remain under the shared project `.qoder/` directory.
>
> **Note:** the `--api-key` flag and any provider API key declared in `eval.yaml` are **not** used as the qodercli auth token. Authentication comes from the selected edition's PAT or local login state.

If a run returns an empty result with `stop_reason: tool_use`, the CLI has not
finished its tool loop even if it exits zero. skill-up reports this as an engine
error and retains the raw output. Check `qodercli --version` and update the CLI
with `qodercli update` or the official installer. A native-CLI reproduction
separates this issue from judge JSON formatting. Qoder CLI 0.2.0 reproduced it
with the retired `performance` argument while `auto` completed normally. The
current client (1.1.83) completed the same tasks with available tiers.
A completed `end_turn` with empty chat is still allowed for file-based judges.

Qoder has [replaced Performance with Fast](https://docs.qoder.com/product-overview/fast-mode-announcement).
Use `qodercli --list-models` to check account availability and select `fast` on
current clients. If Qoder explicitly warns that an unavailable requested model
was replaced with a fallback, skill-up returns an engine error. Agent judges do
not recover a verdict from that unintended model, even from a valid result file.


qodercli model selection:

- A non-empty `engine.model.name` is passed to Qoder's `--model` after trimming
  surrounding whitespace, preserving case and the complete identifier. This
  applies to initial runs, stdin prompts, and resumed sessions.
- Historical tiers (`lite`, `efficient`, `auto`, `performance`, `ultimate`),
  concrete model names, and custom model IDs are forwarded without a local
  allowlist. Availability depends on the installed Qoder CLI and account.
  Use Qoder's model selector or `--list-models` where supported to check it.
- Omit the model to use Qoder's default. An invalid or unavailable explicit
  model produces an execution error with model context and Qoder's diagnostic;
  skill-up does not silently retry with the default model.
- `base_url` has no effect for qodercli. Provider API keys are not Qoder PATs.
- Requested/applied model report fields describe the requested value and the
  forwarded argument, not independently verified server-side model selection.

For example, select an available concrete model by its exact name:

```yaml
engine:
  name: qodercli
  model:
    name: Qwen3.7-Plus
```

For an opaque ID containing `/`, use `engine.model.name` in YAML or an explicit
CLI provider to avoid the legacy `provider/model` interpretation:

```bash
skill-up run ./evals/eval.yaml --engine qodercli --provider qoder --model 'team/custom-model-id'
```

The provider above only disambiguates CLI parsing; Qoder still owns routing and
authentication. Configure any custom model in Qoder first.

### Kiro CLI

Install `kiro-cli` in the runtime and sign in there or set `KIRO_API_KEY` in
its environment. Use a version that supports [headless JSON output](https://kiro.dev/docs/cli/headless/)
and `--resume-id`. Set `engine.name` to `kiro` (alias `kiro-cli`) or run:

```bash
skill-up run ./evals/eval.yaml --engine kiro
```

If your custom wrapper uses either reserved name, rename it (for example,
`engine.name: local-kiro`) or remove `engine.custom` to use the built-in adapter.
An explicit `--model auto` or `engine.model.name: auto` selects Kiro's automatic
mode. Omit the model to keep the runtime default. Provider variables such as
`ZCODE_MODEL` do not override Kiro's model selection.

For `tool_called`, use the tool ID reported by Kiro. When a call has no
explicit tool ID, the adapter uses the prefix before `_tooluse_` in the call
ID (for example, `run_command` in `run_command_tooluse_abc`). If neither is
available, it uses the display title.

The adapter installs [workspace skills](https://kiro.dev/docs/cli/skills/) in
`.kiro/skills/` and forwards `--model` unchanged. Kiro controls tool permissions.
For [headless tool approval](https://kiro.dev/docs/cli/headless/), pass
`--engine-kwarg trust_tools=fs_read` with tool IDs supported by
your Kiro version. Kiro denies calls that require interactive approval.
A legacy `judge.model` inherits the runner’s tool list. Configure `judge.engine`
separately for different permissions. Trusted tools can act outside the workspace. On the
`none` runtime they run with your host privileges.

Use an authenticated runtime with a Bash shell. Generic provider, API key
and endpoint overrides are ignored. The bundled GitHub Action image does
not include Kiro.
The adapter reads the final answer from `runFinished` and rejects truncated
answers. It does not install MCP servers or select a CLI version.

### GitHub Copilot CLI

Set `engine.name` to `copilot` (alias `copilot-cli`), backed by the
`@github/copilot` CLI. With `environment.type: none`, skill-up uses the
installed `copilot` command and a runtime-local GitHub login unless BYOK
credentials are configured. In an isolated runtime, skill-up bootstraps Node.js
and installs the pinned `@github/copilot@1.0.126` package with
`--include=optional`; on Linux the CLI requires system OpenSSL. Every run passes
`--no-auto-update`. Copilot prints its version with a trailing period
(`GitHub Copilot CLI 1.0.126.`), which the adapter handles when enforcing
`engine.version`. Existing custom wrappers named `copilot` or `copilot-cli`
must be renamed (for example, `engine.name: local-copilot`).

To use a custom OpenAI-compatible endpoint or a local mock, configure the model
and credentials the same way as for other OpenAI-compatible engines: set
`engine.model.base_url` (or configure the selected provider's endpoint in
credentials or `<PROVIDER>_BASE_URL` with `engine.model.provider` set) and
supply the key through `--api-key`, credentials, or a provider-scoped
`<PROVIDER>_API_KEY`. skill-up maps that resolved connection to Copilot's BYOK
variables in the child environment only:

| Variable | Purpose |
| --- | --- |
| `COPILOT_PROVIDER_BASE_URL` | OpenAI-compatible endpoint base URL |
| `COPILOT_PROVIDER_API_KEY` | API key for that endpoint |
| `COPILOT_PROVIDER_TYPE` | `openai` (set when BYOK is configured) |
| `COPILOT_MODEL` | Model ID from `engine.model.name` / `--model` |

The adapter adds `--secret-env-vars COPILOT_PROVIDER_API_KEY` so tool and MCP
child processes do not inherit the key, and masks the key in captured output.
It never writes a `providers.json` file: the CLI labels `COPILOT_PROVIDER_*`
variables *legacy*, and the durable `providers.json` schema is not fully
verified. On the `none` runtime, `COPILOT_PROVIDER_*` variables exported
directly in the process environment are also read by the CLI. For sandboxed
runtimes, pass credentials through skill-up so they are injected into the
runtime.

Minimal local mock run:

```yaml
# eval.yaml
engine:
  name: copilot
  model:
    name: mock-model-1
    base_url: http://127.0.0.1:8791/v1
```

```bash
skill-up run ./evals/eval.yaml --api-key mock-copilot-key
```

Copilot looks for project Skills under `.github/skills/`. Real and mocked MCP
servers are written to a private `0600` file inside a per-run `0700` temporary
directory and loaded with `--additional-mcp-config @file`; the directory is
removed after the run and the user's Copilot MCP config is untouched. The
adapter requests JSONL with `--output-format json` and reads aggregate token
totals from `--usage-output-file`. Tool outcomes come from each
`tool.execution_complete` event's `success` and `error` fields, not the process
exit code, because a denied tool call still exits 0. Resumed turns emit
`session.resume` instead of `session.start`, and `session.mcp_servers_loaded`
may report `pending` for a connected server. Multi-turn cases resume with
`--resume <session-id>`.

> **Tool policy and sandboxing:** Copilot runs headless with
> `--allow-all-tools`, consistent with the other built-in engines behind an
> isolated runtime. This is **not** a sandbox boundary: Copilot executes shell
> commands it classifies as read-only without any allow rule, and denied tool
> calls still exit 0. Run untrusted skills with `environment.type: docker` or
> `opensandbox`; on `none`, approved tools execute with host privileges.

**Limitations.** With BYOK, features that depend on GitHub's servers are
unavailable: auto model selection, Copilot cloud agent, Copilot code review,
remote sessions, cloud sandboxes, and the built-in `github-mcp-server` (which
needs a GitHub sign-in). The adapter does not use `--acp`. Whether a BYOK run
with `COPILOT_PROVIDER_API_KEY` unset entirely succeeds has not been verified;
only a mock literal key was tested. The GitHub Action Dockerfile installs the
pinned Copilot CLI.

### Antigravity CLI

Set `engine.name` to `antigravity` (aliases `antigravity-cli` and `agy`), backed
by the `agy` CLI. With `environment.type: none`, skill-up uses the installed
`agy` command; existing custom wrappers named `antigravity`, `antigravity-cli`,
or `agy` must be renamed (for example, `engine.name: local-antigravity`). In an
isolated runtime, skill-up installs the pinned 1.6.0 build
(`1.6.0-6289397793030144`) from the versioned GCS tarball and verifies its
published SHA512 checksum on Darwin/Linux only (`linux_amd64`, `linux_arm64`,
`linux_amd64_musl`, `linux_arm64_musl`, `darwin_amd64`, `darwin_arm64`; Windows
is not supported). It never runs `install.sh`, and passes
`AGY_CLI_DISABLE_AUTO_UPDATE=true` during installation and every run. Only
1.6.0 has a pinned artifact; other `engine.version` values fail.

For an OpenAI-compatible endpoint or local mock, skill-up passes the resolved
connection to the child environment. The `AGY_LLM_GATEWAY_*` variables were
observed in the 1.6.0 binary and are not in public documentation; they are
pinned to 1.6.0.

| Variable | Purpose |
| --- | --- |
| `AGY_LLM_GATEWAY_URL` | OpenAI-compatible endpoint base URL |
| `AGY_LLM_GATEWAY_API_KEY` | API key for that endpoint |
| `AGY_LLM_GATEWAY_MODELS` | Model ID from `engine.model.name` / `--model` |
| `AGY_LLM_GATEWAY_WIRE_PROTOCOL` | `openai` (the default wire for the gateway) |

Without credentials, the adapter relies on the runtime's Antigravity login
state. When `modelProvider` is `gemini`, it instead uses `GOOGLE_GEMINI_BASE_URL`
and `GEMINI_API_KEY` with `--settings '{"modelProvider":"gemini"}'`. `--model`
is passed through unchanged; the CLI accepts only known model slugs or
`customModelsConfig` entries and exits non-zero on an unknown slug.

Minimal local mock run:

```yaml
# eval.yaml
engine:
  name: antigravity
  model:
    name: mock-model-1
    base_url: http://127.0.0.1:8791/v1
```

```bash
skill-up run ./evals/eval.yaml --api-key mock-antigravity-key
```

Antigravity discovers project Skills under `.agents/skills/<name>/SKILL.md`.
MCP configuration is per-runtime: skill-up writes
`<workspace>/.agents/mcp_config.json` (`0600`, directory `0700`) before the run,
backing up any existing file and restoring or deleting it afterward. The
global `~/.gemini/config/mcp_config.json` is never touched. If an MCP config
contains a resolved model credential, the run is rejected. If restore fails,
skill-up best-effort deletes the secret-bearing file and adds a warning to the
session result. Multi-turn cases resume with `--conversation <conversation_id>`;
usage is cumulative and normalized to per-turn deltas.

> **Tool policy and sandboxing:** Every headless run passes
> `--dangerously-skip-permissions`, which auto-approves all tools. This is
> **not** a sandbox boundary. Run untrusted skills under `environment.type:
> docker` or `opensandbox`; on `none`, tools run with host privileges.
> skill-up does not write `permissions.allow` or overwrite the user's settings.

**Limitations.** `environment.agent_home: temporary` is not supported for
Antigravity (`isolated_home.go` supports only `claude_code`, `codex`, and
`copilot`). The GitHub Action's `action/main.py` `ENGINE_PROTOCOL` map does not
include Antigravity, so selecting it raises `ValueError`. Windows is not
supported.

### OpenCode engine

Set `engine.name: opencode`. With `environment.type: none`, skill-up uses the
installed local `opencode` command and its existing login. With `docker` or
`opensandbox`, skill-up installs the `opencode-ai` CLI in the isolated runtime.
The tested DashScope configuration below works in both modes.

OpenCode receives the model as `provider/model`. An explicit API key is passed
through the runtime environment; without one, OpenCode uses its own login.
For OpenCode, `--model org/model` with no provider or base URL is passed through unchanged;
skill-up does not infer `org` as the provider. To select a provider explicitly,
use `--provider gateway --model org/model`, which sends `gateway/org/model` to
OpenCode. `engine.model.provider` works the same way. When only `base_url` is
configured, the adapter uses `openai/org/model` so the full model ID reaches
that endpoint.
`engine.model.base_url` adds a provider endpoint through OpenCode's inline
configuration. For a custom OpenAI-compatible provider, set its provider ID,
model name, and base URL. Real and mocked MCP servers are also passed through
inline configuration without editing the project's `opencode.json`.
OpenCode returns JSON events, including the session ID, tool calls, response,
and token usage; multi-turn cases resume with that exact session ID.

OpenCode automatically approves tool permissions for non-interactive runs.
On `none`, its tools execute with local user permissions. Use `docker` or
`opensandbox` when the evaluation needs isolation. Sandboxed runs require the
model endpoint and MCP servers to be reachable from inside the runtime.

#### DashScope OpenAI-compatible endpoint

Configure a provider ID, the upstream model ID, and the endpoint in
`evals/eval.yaml`:

```yaml
environment:
  type: none # Use opensandbox or docker for an isolated run
engine:
  name: opencode
  model:
    provider: dashscope
    name: qwen3.8-max
    base_url: https://dashscope.aliyuncs.com/compatible-mode/v1
```

Supply the API key through `DASHSCOPE_API_KEY` or `--api-key`; keep it out of
the eval file. With `DASHSCOPE_API_KEY` set in the process environment, run:

```bash
skill-up run ./evals/eval.yaml
```

skill-up passes `dashscope/qwen3.8-max` as OpenCode's `--model` value. It injects
an inline `dashscope` provider with `@ai-sdk/openai-compatible`, the configured
`baseURL`, and the model ID. The key is referenced through a runtime environment
variable. Replace the endpoint with the URL for your DashScope region or
workspace, and use a model that the key can access. The example uses the
[documented `qwen3.8-max` model ID](https://help.aliyun.com/zh/model-studio/qwen3-8-max).
For a model ID containing
slashes, keep the entire ID in `name` (or `--model`); skill-up does not split it.

### qwen_code credentials

[Qwen Code](https://github.com/QwenLM/qwen-code) is an open-source terminal coding agent optimized for Qwen models. The engine name is `qwen_code` (aliases: `qwen-code`, `qwen`), backed by the `@qwen-code/qwen-code` CLI. skill-up installs it on demand via `npm install -g @qwen-code/qwen-code` (Node.js 20+ is bootstrapped automatically), so a manual install is optional.

Qwen Code talks to any **OpenAI-compatible** endpoint, so it reuses the standard OpenAI environment variables — the same plumbing as `codex`:

| Variable          | Purpose                                                    |
| :---------------: | :-------------------------------------------------------: |
| `OPENAI_API_KEY`  | API key for the OpenAI-compatible endpoint                 |
| `OPENAI_BASE_URL` | Endpoint base URL (e.g. DashScope OpenAI-compatible mode)  |
| `OPENAI_MODEL`    | Model id; set automatically from `engine.model.name`       |

`provider: openai` (or an empty provider) plus a `base_url` points Qwen Code at a custom gateway; `engine.model.name` / `--model` is forwarded both as the `-m` flag and as `OPENAI_MODEL`. A missing `OPENAI_API_KEY` is informational only — Qwen Code can fall back to local login state under `~/.qwen/` (e.g. Qwen OAuth). Each case runs non-interactively by piping the instruction to `qwen --yolo`, which auto-approves tool actions.

> **Sandboxing:** `--yolo` auto-approves tool calls but does **not** isolate them — so on the `none` runtime `qwen_code` executes shell/write tools with your host privileges, the same as `claude_code` and `qodercli`. `qwen_code` deliberately does not force qwen's own `-s` sandbox (it requires docker/podman on Linux and is unreliable elsewhere); instead, run untrusted skills under a sandboxed runtime (`environment.type: docker` or `opensandbox`), which isolates every engine uniformly. On the `none` runtime qwen's "running without a sandbox" notice is left visible as a reminder; under a sandboxed runtime it is silenced (the container is the sandbox).

> **Protocol:** Qwen Code only speaks the **OpenAI-compatible** API (plus Qwen OAuth); it has **no** native Anthropic Messages API mode. To evaluate against an Anthropic-protocol endpoint, use the `claude_code` engine instead (it reads `ANTHROPIC_API_KEY` / `ANTHROPIC_BASE_URL`), or front the endpoint with an Anthropic→OpenAI-compatible proxy and pass that proxy's URL as `base_url`.

Minimal local run:

```bash
export OPENAI_API_KEY=sk-xxx
export OPENAI_BASE_URL=https://dashscope.aliyuncs.com/compatible-mode/v1

skill-up run ./evals/eval.yaml --engine qwen_code --model qwen3-coder-plus
```

---

## Worked examples

### Example A — plain-text routing Skill

Lightweight scenario without filesystem state, verifying that the Skill routes the right command:

```yaml
# eval.yaml
schema_version: v1
environment:
  type: none
engine:
  name: opencode
  model:
    provider: dashscope
    name: qwen3.8-max
    base_url: https://dashscope.aliyuncs.com/compatible-mode/v1
cases:
  files:
    - evals/cases/route-to-summary.yaml
  parallelism: 4                  # Stateless, fully parallelizable
judge:
  type: rule_based
```

```yaml
# cases/route-to-summary.yaml
id: route-to-summary
title: Resource overview should route to `app summary`

input:
  prompt: |
    Show the resource overview of my-app, including machine count.

expect:
  must_contain:
    - "app summary"
  must_not_contain:
    - "app get"

judge:
  type: rule_based
  success:
    - output_contains:
        all: ["app summary", "--name"]
```

### Example B — MCP tool-call Skill

Validate that the Skill invokes a specific MCP tool:

```yaml
# cases/create-plan.yaml
id: create-plan
title: Should call the create-publish-plan tool correctly

input:
  prompt: |
    Create a release plan called "Q1 release" scheduled for 2026-04-03.

judge:
  type: rule_based
  success:
    - tool_called:
        name: "mcp__project-mgmt__create_publish_plan_simple"
        args:
          name: "Q1 release"
          planReleaseDate: "2026-04-03"
```

---

## FAQ

### How are paths in `eval.yaml` resolved?

All paths (including `cases.files` and fixture paths) are resolved relative to the **Skill root** — the directory that contains `SKILL.md`. For example, `evals/fixtures/repos/my-project` means `<skill-root>/evals/fixtures/repos/my-project`.

### When should I use `expect` vs `judge`?

Use `expect` for fast, zero-cost gating (file existence, keyword presence). Use `judge` for richer quality grading. They compose well — when `expect` fails, `judge` is skipped, saving time and tokens.

### Agent judge result files

Set `judge.output.mode: file` to have the Judge edit a framework-created JSON
file instead of returning JSON in its final chat message. The default remains
`final_message`. This requires an agent with file tools and a shared runtime
workspace; built-in none, Docker, and OpenSandbox runtimes provide file transfer.

```yaml
judge:
  type: agent_judge
  engine:
    name: qodercli
    model:
      provider: qoder
      name: fast
  output:
    mode: file
  criteria:
    - The implementation satisfies the required behavior with concrete evidence.
```

Each attempt receives a fresh runtime path and a template with stable criterion
IDs, `passed: null`, and empty evidence/failure arrays. The Judge must replace all
placeholders. The framework reads only that file, validates the existing strict
result contract, and retries correction once if needed. Final chat prose is
preserved for diagnosis but never used as a fallback verdict. A valid failing
verdict does not trigger correction. Retries share the original timeout budget.

Unchanged, incomplete, missing, fenced, or malformed files remain errors after
correction. File output improves delivery reliability; it does not guarantee
better evaluation accuracy. The framework saves `result-attempt-1.json` and,
when downloaded, `result-attempt-2.json` beside the original
`raw-response-attempt-*.txt` chat artifacts. No sample result is used as a backup
score. Case-level agent judges inherit the global output setting; explicitly set
`mode: final_message` to override it. Explicit `judges` members are independent.
See `examples/code-stats/evals/eval-agent-judge-file.yaml` for a runnable example.

A validated file can be recovered after a non-cancellation engine error even if
chat is empty; reports disclose the recovered call. Explicit cancellation is
never recovered. After an expired deadline, recovery permits up to five seconds
only to download the existing result file, without restarting the agent.
