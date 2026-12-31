# Agent

The Agent module is responsible for installing and running Agent Engines (qoder-cli, claude-code, etc.).

## Core Concepts

### Output File Naming

| Agent | Runtime output file | Description |
|-------|---------------------|-------------|
| Claude Code | `outputs/stdout.json` | Standard output, JSONL format |
| QoderCLI | `outputs/stdout.json` | Terminal result in JSON format |

When the agent runs, `tee` writes stdout directly into the runtime's `outputs/` directory.

### Session Files and Parsing (Claude Code and QoderCLI)

The session-trace JSONL files written by **Claude Code** and **QoderCLI** share the **same line structure**: a top-level `type` (`user` / `assistant` / `tool_*` / `result`, etc.), a nested `message` (whose `content` may be an array of blocks; `usage` lives under `message`). Extra fields in Qoder lines such as `uuid`, `sessionId`, `cwd` are ignored during deserialization.

Both are parsed by **`parseSessionFile`** in `internal/agent/claude_code.go` (`claudeEvent`); after `qodercli.go` downloads the session file, it calls the same parser directly — there is **no** separate Qoder JSON parsing branch.

#### Claude Code

- **Session ID**: each `Run` generates a UUID and passes it to `claude --session-id <uuid> ...`; standard logs print `[INFO] Session ID: ...`.
- **On-disk trace file**: written by Claude Code under the user's home directory, typically at `~/.claude/projects/.../<session-id>.jsonl`.
- **Lookup** (`findClaudeSessionFile`): runs a script in the runtime that scans `~/.claude/projects/<workspaceKey>/*.jsonl`, picks the **most recently modified** path by mtime, and returns its **absolute path**; `workspaceKey` is passed via the `SKILL_UP_CLAUDE_WSKEY` environment variable. If nothing is found, an empty string is returned and the caller falls back to plain-text stdout parsing.
- **JSONL line semantics (session file)**: each JSON line maps to a `claudeEvent`: `user` / `assistant` (with nested `message`, optional `usage`), `tool_call`, `tool_result`, `result` (with `final_message`). `parseSessionFile` produces the `Transcript` and the final message text in a single scan.
- **Meaning of `message.usage` (tokens) on disk**: in real sessions, the `input_tokens` / `output_tokens` (and common `cache_read_input_tokens` etc.) on `assistant` lines are usually **cumulative meters** at the time of that line, not per-line increments. A common pattern in a single streamed turn is **the same `input_tokens` repeated across multiple lines** with **`output_tokens` growing line by line**; `input_tokens` jumps again as the context grows. Branches/side-chains can cause the meters to **reset midway**. Therefore, **do not** simply add up `usage` values from each `assistant` line as if they were disjoint increments.
- **Tokens returned by `parseSessionFile`**: for each `assistant` line's `usage`, it composes the "input side" reading as **`input_tokens` + `cache_read_input_tokens` + `cache_creation_input_tokens`**, then takes the **max** across the whole file; `output_tokens` is also taken as **max** (high-water mark). This avoids summing repeated cumulative meters; with prompt caching, the input often goes into the cache fields rather than `input_tokens`.
- **Artifacts**: Codex JSONL is captured outside the evaluated workspace while the agent runs, then persisted to the prepared output directory (or `.skill-up/stdout.json` after the run when no output directory is provided). Session paths are appended as runtime artifacts when found so the eval side can archive them.
- **Tokens at run time**: `buildSessionResult` first tries to extract the full transcript and token usage (high-water `max` aggregation) from the **session JSONL file** (`parseSessionFile`); if the session file is unavailable, it falls back to building a minimal transcript from plain-text stdout (no token data in this case).

#### QoderCLI

- **Editions and session-to-workspace mapping**: `engine.kwargs.edition` selects Global (default) or CN. Global uses `qodercli`, `QODER_PERSONAL_ACCESS_TOKEN`, and `$HOME/.qoder/projects`; CN uses `qodercn`, `QODERCN_PERSONAL_ACCESS_TOKEN`, and `$HOME/.qoder-cn/projects`. Both editions install project Skills under `.qoder/skills`. Session lookup compares the runtime workspace with candidates under the selected root instead of assuming a directory-key encoding.
- **Environment isolation**: the skill-up process is isolated from the runtime (see `internal/runtime/README.md`), so we **must not** use `os.Getenv("HOME")` or `os.Stat` in Go to scan Qoder directories. `findQoderSessionFile` runs a script **inside the runtime** via `rt.Exec`: it uses `printenv HOME` to obtain `$HOME` in that environment, and passes `workspaceKey` through **`ExecOptions.Env`** (`SKILL_UP_QODER_WSKEY`) instead of concatenating it into the shell string.
- **On-disk trace file**: `*.jsonl` files in the directory above, **excluding** any whose name matches `*-session.json`.
- **Lookup** (`findQoderSessionFile`): inside the runtime, `find` writes candidate paths into a temp file that is then read line by line (avoiding both the issue of `read` failing when no file matches under `set -e`, and the lack of process substitution in minimal environments); `stat` is used to get mtime (GNU `stat -c %Y` / BSD `stat -f %m`), and the **most recently modified** path is selected; an empty string is returned when nothing is found.
- **JSONL line semantics (session file)**: same as Claude Code; uses **`parseSessionFile`**.
- **Token usage**: QoderCLI hides token usage by default unless `QODER_EXPOSE_TOKEN_USAGE` is enabled. skill-up sets this environment variable to `true` and requests `--output-format json`, then reads the terminal result's `usage` directly from `stdout.json`. This keeps token reporting available even when the runtime cannot read Qoder's private session directory. If the session JSONL is available, it remains the richer transcript source and its token high-water marks are merged without replacing nonzero stdout usage.
- **Concurrent processes**: QoderCLI 1.1.21 has raced while extracting the fixed `/tmp/qodercli-natives-<version>-<platform>` directory; a root-owned remnant in an image can also cause `EPERM`. Three runs with QoderCLI 1.1.41 in the Aone component image completed two simultaneous cases on September 24, 2026. This is evidence for that image and version, not a general QoderCLI concurrency limit. Verify the case results and event log in each image before raising `cases.parallelism`; keep serial execution on an image that still shows native-extraction errors. `skill-up` does not add an agent-layer lock, so configured case parallelism remains effective.
- **Artifacts**: `GeneratedFiles` includes the workspace `stdout.json`; when a session is found, its **absolute path** is appended. If no session is parsed, a minimal transcript is constructed from the JSON result's final message.

#### GitHub Copilot CLI

- **Engine and install**: `copilot` (alias `copilot-cli`), backed by the npm package `@github/copilot`. The default pinned version is `1.0.126`; installs use `--include=optional` after bootstrapping Node.js, and every run passes `--no-auto-update`. `installedCopilotVersionGuard` matches Copilot's trailing-period version banner (`GitHub Copilot CLI 1.0.126.`), which the generic version guard does not.
- **Credentials**: BYOK uses `COPILOT_PROVIDER_BASE_URL`, `COPILOT_PROVIDER_TYPE=openai`, `COPILOT_PROVIDER_API_KEY`, and `COPILOT_MODEL`. The adapter deliberately writes no `providers.json`, so no API key is stored on disk; `--secret-env-vars COPILOT_PROVIDER_API_KEY` removes the key from tool and MCP child environments, and stdout/stderr are masked. Without BYOK variables, Copilot relies on the runtime-local GitHub login and receives `--model` when configured.
- **Output and parsing**: `--output-format json` streams JSONL, while `--usage-output-file` supplies aggregate token totals. Tool status comes from `tool.execution_complete` (`success` and `error`), not the process exit code, because denied tools still exit 0. A resumed run emits `session.resume` instead of `session.start`, and `session.mcp_servers_loaded` may report `pending` for a connected server.
- **Skills, MCP, and resume**: project skills install under `.github/skills/`. MCP servers are registered per-runtime and written only to a `0600` file inside a per-run `0700` `.skill-up-copilot-<uuid>/` directory passed with `--additional-mcp-config @file`; that directory is removed after the run. Multi-turn conversation uses `--resume <session-id>`.
- **Tool policy**: runs pass `--allow-all-tools`, consistent with the other headless adapters. This is not a sandbox boundary: Copilot executes shell commands it classifies as read-only without approval even without allow rules. Run untrusted skills inside Docker or OpenSandbox.
- **Artifacts**: `stdout.jsonl` in the output directory when configured, plus `usage.json` when `--usage-output-file` was produced.

#### Antigravity CLI

- **Engine and install**: `antigravity` (aliases `antigravity-cli` and `agy`), backed by the `agy` binary. The pinned version is `1.6.0` (build `1.6.0-6289397793030144`): installs download the versioned GCS tarball, verify its SHA512, and never run `install.sh`; every install and run sets `AGY_CLI_DISABLE_AUTO_UPDATE=true`. Darwin/Linux only (`linux_amd64`, `linux_arm64`, `linux_amd64_musl`, `linux_arm64_musl`, `darwin_amd64`, `darwin_arm64`); Windows is unsupported and other `engine.version` values have no pinned artifact.
- **Credentials**: uses `AGY_LLM_GATEWAY_URL`, `AGY_LLM_GATEWAY_API_KEY`, `AGY_LLM_GATEWAY_MODELS`, and `AGY_LLM_GATEWAY_WIRE_PROTOCOL=openai` for OpenAI-compatible endpoints (or `GOOGLE_GEMINI_BASE_URL` and `GEMINI_API_KEY` with `--settings '{"modelProvider":"gemini"}'` for Gemini). Without credentials it delegates to the runtime's Antigravity login. Runtime baseline credentials from `environment.env` are read inside the target shell and fail closed on probe errors; captured stdout/stderr are masked.
- **Output and parsing**: `--output-format stream-json` emits JSONL, and usage totals are cumulative and converted to per-turn deltas. Tool calls come from `step_update` events, and denied actions emit a warning.
- **Skills, MCP, and resume**: project skills install under `.agents/skills/<name>/SKILL.md`. MCP servers are per-runtime in `<workspace>/.agents/mcp_config.json` (`0600`, directory `0700`), backed up before writing and restored or deleted after the run; restore failures delete the secret-bearing file and add a warning. MCP config containing a resolved model credential is rejected. Multi-turn conversation uses `--conversation <conversation-id>`.
- **Tool policy**: every headless run passes `--dangerously-skip-permissions`, which approves every tool and is not a sandbox boundary. Run untrusted skills inside Docker or OpenSandbox.
- **Limitations**: `environment.agent_home: temporary` is not supported, and the GitHub Action's `ENGINE_PROTOCOL` map does not include Antigravity.

## Architecture

```
internal/agent/
├── agent.go           # Core interface definitions: Agent, SessionResult, BaseAgent
├── capabilities.go    # Adapter protocol/capability declarations and applied config resolution
├── factory.go         # DetectAgent / DetectAgentWithResolvedConfig factory functions
├── claude_code.go     # ClaudeCodeAgent implementation
├── qodercli.go        # QoderCLIAgent implementation
├── copilot.go         # GitHub Copilot CLI adapter and JSONL parser
├── antigravity.go     # Antigravity CLI adapter and stream parser
├── kiro.go            # Kiro CLI adapter and stream parser
├── codex.go           # CodexAgent implementation (OpenAI Codex CLI)
├── qwen_code.go       # QwenCodeAgent implementation (Qwen Code CLI, OpenAI-compatible)
├── cli.go             # CLIAgent base implementation (for generic CLI tools)
├── mcp.go             # MCP server installation helpers
├── node_install.go    # Node.js / npm install helpers
├── session_lookup.go  # Session file lookup utilities
├── skill.go           # Skill installation helpers
├── tool_status.go     # Tool call status parsing helpers
├── errors.go          # Agent error types
└── *_test.go          # Unit tests
```

### Node.js / npm mirrors

`node_install.go` bootstraps Node.js via `nvm` inside the runtime. It defaults to the **official** endpoints and honors standard environment variables, so users can override them without touching the code:

| Variable | Default | Purpose |
|----------|---------|---------|
| `NVM_NODEJS_ORG_MIRROR` | `https://nodejs.org/dist` | Node.js tarball mirror used by `nvm install` |
| `npm_config_registry` / `NPM_CONFIG_REGISTRY` | `https://registry.npmjs.org` | npm package registry |
| `NVM_SOURCE` | `https://github.com/nvm-sh/nvm.git` | Git source used by `nvm` itself |
| `NVM_DIR` | `$HOME/.nvm` | Installation directory; `$NVM_DIR/nvm.sh` is sourced when present |

For mainland China users with limited access to the official endpoints, export the mirrored values before running `skill-up`, e.g.:

```bash
export NVM_SOURCE=https://gitee.com/mirrors/nvm.git
export NVM_NODEJS_ORG_MIRROR=https://mirrors.aliyun.com/nodejs-release
export NPM_CONFIG_REGISTRY=https://registry.npmmirror.com
```

The bootstrap is invoked from `ensureNodeRuntime`, which runs as its **own** `rt.Exec` call before the agent invocation (or MCP install). The script's first line short-circuits with `exit 0` when the CLI binary (`claude`, `codex`, `qwen`) is already on `PATH`, so the happy-path cost is one `command -v` check. Splitting the bootstrap into a separate Exec keeps the agent run's stdout/stderr clean of nvm/curl noise and makes bootstrap failures distinguishable in errors (`node bootstrap failed: ...`) and traces.

## Agent Interface

```go
type Agent interface {
    Name() string
    Install(ctx context.Context, rt Runtime) error
    InstallMCP(ctx context.Context, rt Runtime, mcpCfg runtime.MCPConfig) error
    InstallSkill(ctx context.Context, rt Runtime, skillCfg runtime.SkillConfig) error
    Run(ctx context.Context, rt Runtime, opts ExecOptions, messages []transcript.Message) (*SessionResult, error)
    Check(ctx context.Context, rt Runtime) error
    CheckCredentials(ctx context.Context) error
}
```

## SessionResult Structure

```go
type SessionResult struct {
    Engine          string
    AppliedProtocol string
    RequestedProvider string
    AppliedProvider string
    RequestedModel  string
    AppliedModel    string
    Model           string // agent-reported observed model; empty means unknown
    Version         string // CLI version returned by static runtime inspection
    Warnings        []string
    ExitCode       int
    DurationMs     int64
    Turns          int
    InputTokens    int
    OutputTokens   int
    FinalMessage   string
    Stderr         string
    Transcript     transcript.Transcript
    Artifacts      *SessionArtifacts
    Measurements           *measurement.Set         // Custom Engine only: validated runtime measurements, never graded
    MeasurementDiagnostics []measurement.Diagnostic // every measurement object or entry that validation rejected
}
```

## Adapter capability resolution

`ResolveAdapterConfig` runs after YAML/CLI/credential resolution and before
agent construction. It selects credentials and endpoints for the adapter's
protocol, keeps the requested model intact, records the model that skill-up will
forward as `AppliedModel`, and emits warnings for explicit settings that the
selected adapter does not consume. Factory construction consumes the resulting
`AppliedConnection` rather than resolving provider configuration again.

Applied values describe the invocation, not the CLI's final runtime choice.
Local configuration may override them. `SessionResult.Model` remains empty
unless the agent explicitly reports a model.
Provider-scoped credentials are carried separately as applied values so a
rejected Codex provider cannot leak its key or endpoint into local fallback.

| Adapter | Protocol | Model behavior | Base URL | Supported kwargs |
|---------|----------|----------------|----------|------------------|
| Claude Code | `anthropic` | pass through | yes | `auth_mode` (`api_key` default -> `ANTHROPIC_API_KEY`; `bearer` -> `ANTHROPIC_AUTH_TOKEN`) |
| Codex | `openai` | requires a usable Codex provider configuration | yes | `bypass_sandbox`, `wire_api` (`chat` default; `responses` for newer CLIs and Responses-capable endpoints), JSONL size limits |
| Copilot | `openai` | pass through (`COPILOT_MODEL` for BYOK, `--model` for login) | yes | none |
| Antigravity | `openai` | pass through (`--model`; CLI validates slugs) | yes | none |
| QoderCLI | `qoder` | trimmed model name/ID passthrough, including historical tiers; availability validated by Qoder | no | `edition` |
| Qwen Code | `openai` | pass through | yes | none |
| Custom Engine | `custom` | pass through | no; use `engine.custom.http.url` | none; use `engine.custom.kwargs` |

Unsupported kwargs and invalid supported-kwarg values are removed from the
adapter input after producing an actionable warning.

Before a case runs, `Preflight` invokes the adapter's availability check and,
for built-in CLI agents, a static `--version` command. It never checks login
state or makes a model request. A `none` runtime only validates the existing
host binary and never installs or upgrades it. Isolated runtimes install a
configured version first for Claude Code, Codex, Copilot, and Qwen Code, then validate
and record the detected version. Non-exact selectors remain accepted for
compatibility, but the capability layer warns and omits them from applied
configuration. QoderCLI still reports its detected version,
but its installer cannot select a requested version, so the capability layer
warns and omits that constraint.

### SessionArtifacts

`SessionArtifacts` stores additional information such as workspace diffs, generated files, and logs (reserved fields):

```go
type SessionArtifacts struct {
    WorkspaceDiff  string   `json:"workspace_diff,omitempty"`
    GeneratedFiles []string `json:"generated_files,omitempty"`
    Logs           string   `json:"logs,omitempty"`
}
```

#### Codex

- **Session output**: `outputs/stdout.json` (JSONL stream from `codex --json`).
- **Supported transports**: MCP servers with `stdio` and `http` transports; HTTP MCP supports header-based authentication.
- **Token aggregation**: same high-water mark strategy as Claude Code — max of input (including cached) and max of output tokens across all events.
- **Model override**: passes `--model` flag; warns if a custom provider requires `base_url` configuration.
- **Event parsing**: handles `thread.started`, `turn.started/completed`, `item.started/completed` event types.

## MCP Installation

Agents support installing MCP servers via `InstallMCP(ctx, rt, mcpCfg)`; the server configuration is obtained from the `runtime.MCPConfig` passed in by the evaluator.
