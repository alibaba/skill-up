# Custom Engine Design

> **Implementation status**: Both the `local` and `http` transports are implemented.
> `http` covers the JSON request/response core, multipart `http.files` upload, and
> `artifacts.files[].url` download into the report directory.

This document defines the Custom Engine configuration interface and result contract
for `skill-up`. A Custom Engine is used to integrate agent executors that are not
built in — for example a local CLI, a script, an internal scheduled job, or a remote
HTTP agent service.

## Goals

- Support two invocation styles: `local` (local task execution) and `http` (remote
  service calls).
- Support referencing environment variables in the config — for command paths, URLs,
  headers, tokens, model parameters, etc.
- Expose a unified `SessionResult` to the runner / evaluator / judge, so downstream
  code does not need to know how the engine was invoked.
- Keep the runtime boundary clear: a local task must run inside the current runtime
  workspace via `runtime.Exec`.

## Non-goals

- No compatibility with the old single-field `engine.entry` config.
- When `engine.name` matches a built-in agent, `engine.custom` is not read.
- `skill-up` provides no implicit file-sync behavior for any agent. Whether it is a
  built-in agent, a Custom Agent, or a Custom Engine's `local` / `http` transport,
  only artifacts explicitly declared in the result are downloaded or written into the
  local report directory.

## Configuration entry point

`engine.name` is the user-defined agent name; `engine.model` is optional and only
needs to be filled in when the custom agent references model information through
template variables.

When `engine.name` matches a built-in agent (for example `claude_code`, `codex`,
`qodercli`), `skill-up` uses the built-in implementation. When `engine.name` does
not match a built-in agent, `engine.custom` must be provided, and `skill-up`
creates the agent from the Custom Engine config.

```yaml
engine:
  name: my-agent
  custom:
    transport: local
    kwargs:
      profile: strict
      max_files: "20"
```

If `engine.name` does not match a built-in agent and `engine.custom` is not provided,
a config error is reported, e.g. `unsupported agent "my-agent": missing engine.custom`.

## Minimum integration contract

When integrating a Custom Engine, you need to do three things:

1. Choose `transport: local` or `transport: http` in `eval.yaml`.
2. Make your agent accept the standard `SessionInput`.
3. Make your agent return the standard `SessionResult`.

The difference between `local` and `http` is only "how it is transported":

- A local agent reads `SessionInput` from the input file and writes `SessionResult`
  to the output file or to stdout.
- An HTTP agent reads `SessionInput` from the JSON body or the multipart `payload`
  field, and returns `SessionResult` as the HTTP response body.

### Minimal local config

```yaml
engine:
  name: review-cli
  custom:
    transport: local
    response_format: session_result
    env:
      OPENAI_API_KEY: ${api_key}
    local:
      command: ${REVIEW_AGENT_BIN}
      args:
        - run
        - --input
        - ${input_file}
        - --output
        - ${output_file}
      input_file: ${input_file}
      output_file: ${output_file}
```

The local agent reads `SessionInput` from `${input_file}` and writes the
`SessionResult` JSON to `${output_file}`.

### Minimal HTTP config

```yaml
engine:
  name: review-service
  custom:
    transport: http
    response_format: session_result
    http:
      url: ${CUSTOM_AGENT_ENDPOINT}/v1/run
      method: POST
      headers:
        Authorization: Bearer ${api_key}
      request_body: ${session_input}
```

The HTTP agent receives the `SessionInput` JSON and returns the `SessionResult` JSON.
If `custom.http.files` is configured, the request becomes a multipart request and
`SessionInput` is placed in the `payload` field.

### Integration checklist

Before completing an integration, confirm each item:

- It can read `SessionInput.messages` and treat it as the complete conversation
  history.
- It receives every `custom.kwargs` value it needs through a template it declares
  (`${kwargs.<key>}` in `custom.local.args` / `custom.env` / `custom.http.headers`,
  or `${kwargs}` in `custom.http.request_body`), treating each value as a string.
  `SessionInput` itself carries no kwargs map.
- When it needs workspace files, it relies only on `custom.http.files` or on explicit
  paths inside the local runtime workspace.
- It returns a parseable `SessionResult` for both success and failure, and the
  config reads it from where the adapter writes it: a local adapter that writes a
  file needs `local.output_file` set to that path, since stdout is read otherwise.
- It returns at least `exit_code` and `final_message`.
- Every file that needs to be archived is written into `SessionResult.artifacts`,
  not relying on `skill-up` to auto-scan.
- It does not require secrets to be written into `eval.yaml`; the API key is
  referenced through `${api_key}` after credential resolution.
- It does not depend on implicit session state across cases, variants, or iterations.
- If the local adapter spawns the agent CLI, close or redirect that child's stdin
  unless the protocol carries frames over stdin. Several CLIs treat an open stdin
  pipe as "waiting for input" and block until the case deadline without producing
  output, which reads as a slow agent rather than a deadlock.
- Make the agent non-interactive. Run it in the most autonomous permission mode it
  offers, and disable interactive question/approval tools when the CLI has a flag
  for that. A headless run has nobody to answer a prompt, so only the cases that
  cross an approval point hang while simple cases pass — easily misdiagnosed as
  the task being too slow. That mode is only safe under a runtime that isolates:
  the default `environment.type: none` runs the CLI on your host, so pair it with
  `environment.type: docker` / `opensandbox` or an explicit tool allowlist.
  Otherwise the mode removes the approval prompt without removing host privileges.
- When the invocation fails or times out, return the tail of the child's stdout in
  the failure message or `final_message`; an empty timeout is the hardest failure
  to diagnose from a report.

Minimal `SessionResult`:

```json
{
  "exit_code": 0,
  "final_message": "done"
}
```

## Full configuration schema

```yaml
engine:
  name: string
  model:
    provider: string
    name: string
    base_url: string
  custom:
    transport: local | http
    conversation_mode: batch | stateful
    timeout_seconds: int
    response_format: session_result | text
    env:
      string: string
    kwargs:
      string: string
    local:
      command: string
      args: [string]
      cwd: string
      input_file: string
      output_file: string
    http:
      url: string
      method: POST
      headers:
        string: string
      files:
        - path: string
          required: bool
      request_body:
        string: any
```

### Field reference

| Field | Required | Description |
| --- | --- | --- |
| `engine.name` | yes | Agent name; a built-in match uses the built-in implementation, otherwise `engine.custom` is read |
| `custom.transport` | yes | Invocation style, `local` or `http` |
| `custom.conversation_mode` | no | `batch` (default) sends all messages once; `stateful` invokes once per turn and propagates `session_id` |
| `custom.timeout_seconds` | no | Engine call timeout; falls back to the case timeout when unset |
| `custom.response_format` | no | How the result is parsed, default `session_result`; keeping the default is recommended |
| `custom.env` | no | Custom environment variables; `local` injects them into the process env, `http` does not send them automatically |
| `custom.kwargs` | no | Custom parameters passed to the custom engine, typed as `dict[str]string` |
| `custom.local.command` | required for `local` | Executable command inside the runtime |
| `custom.local.args` | no | Command argument array |
| `custom.local.cwd` | no | Command working directory; defaults to `${workspace}` |
| `custom.local.input_file` | no | Input file path inside the runtime; defaults to `${input_file}` |
| `custom.local.output_file` | no | Result JSON file path inside the runtime |
| `custom.http.url` | required for `http` | HTTP call URL |
| `custom.http.method` | no | First version only supports `POST` |
| `custom.http.headers` | no | HTTP headers |
| `custom.http.files` | no | Declares the set of workspace files uploaded with the HTTP request |
| `custom.http.request_body` | no | HTTP JSON body template |

The v1alpha1 loader still accepts `engine.entry` and `engine.model.params` so
older files continue to parse, but both fields are ignored with migration
warnings. Use `custom.local.command` and `custom.local.args` instead of
`engine.entry`; use `engine.kwargs` or `custom.kwargs` instead of
`engine.model.params`.

## Transport consistency principle

`local` and `http` are two carriers of the same Custom Engine contract. They should
share the same input, output, and security semantics as much as possible, diverging
only where the transport genuinely requires it:

| Dimension | Unified semantics | local carrier | http carrier |
| --- | --- | --- | --- |
| Input | `SessionInput` | Written to `custom.local.input_file` | JSON body; multipart `payload` when files are present |
| Multi-turn | Batch sends complete history; stateful sends the current user message plus prior `session_id` | Read from the input file | Read from the request body / payload |
| Custom params | `custom.kwargs` | Referenced as `${kwargs.<key>}` from `args` / `cwd` / `env`; never embedded in the workspace input file | Referenced as `${kwargs.<key>}` from `headers` / `request_body`, or injected wholesale with `${kwargs}` |
| Credentials | `${api_key}` referenced explicitly, never auto-injected | Injected via `custom.env` | Injected via `custom.http.headers` |
| Workspace input | Passed only when explicitly declared | Agent runs directly inside the runtime workspace | Uploaded explicitly via `custom.http.files` |
| Result | `SessionResult` | stdout or `output_file` | HTTP response body |
| Result parsing | `custom.response_format` | same | same |
| Artifact archiving | Explicitly declared in `SessionResult.artifacts` | same | same |

Do not introduce a separate message, kwargs, credential, or result model for one
transport. New capabilities should land on the unified contract first; only put
something under `custom.local` or `custom.http` when the carrier truly differs.

`session_result` is the main path. `text` is only suitable for throwaway scripts or
minimal integrations: `skill-up` treats the returned text as `final_message` and
builds a minimal result, but cannot obtain a full transcript, token counts,
structured artifacts, etc.

## API key

A Custom Engine does not configure secret values in `eval.yaml`. The `api_key` comes
from `skill-up`'s existing credential resolution chain — for example the CLI
`--api-key`, a provider environment variable, or `~/.skill-up/credentials.yaml`. A
Custom Engine only references the resolved API key through the template variable
`${api_key}`.

How `${api_key}` is used is decided by the Custom Engine config:

- The local transport can inject it explicitly via `custom.env`, e.g.
  `OPENAI_API_KEY: ${api_key}`.
- The HTTP transport can reference it explicitly via a header, e.g.
  `Authorization: Bearer ${api_key}`.
- If the custom agent does not need an API key, it does not have to reference
  `${api_key}`.

`api_key` must not be auto-injected into every custom agent's environment variables
or HTTP headers. Auto-injection makes the auth semantics of different providers and
agents opaque, and easily leaks credentials that should not be passed downstream.

Local `input_file`, `output_file`, and `cwd` paths must not contain the resolved
API key, including values expanded through kwargs or symlinks. Such paths are
rejected before use; pass credentials through `custom.env` instead.

The real value of `api_key` must be masked in logs, debug output, error messages, and
reports.

`custom.env` means different things for different transports: the local transport
injects it into the process environment; the HTTP transport does not send `custom.env`
to the server automatically. When the HTTP transport needs credentials or custom
headers, it should explicitly reference `${api_key}` or `${VAR}` in
`custom.http.headers` or `custom.http.request_body`.

## Environment variable references

String fields in the Custom Engine config support environment variable references:

```yaml
custom:
  env:
    OPENAI_API_KEY: ${OPENAI_API_KEY}
    AGENT_ENDPOINT: ${AGENT_ENDPOINT:-https://agent.example.com}
  http:
    headers:
      Authorization: Bearer ${CUSTOM_AGENT_TOKEN?CUSTOM_AGENT_TOKEN is required}
```

Supported forms:

| Form | Semantics |
| --- | --- |
| `${VAR}` | `VAR` must exist and be non-empty, otherwise config parsing fails |
| `${VAR:-default}` | Uses `default` when `VAR` is missing or empty |
| `${VAR?message}` | Reports an error with `message` when `VAR` is missing or empty |

Variable substitution applies only to string fields inside `engine.custom`, and
to `engine.model.provider`, `engine.model.name`, and `engine.model.base_url`. It
must not apply globally to the case prompt, judge criteria, or the whole YAML,
to avoid accidentally substituting user input. The legacy no-op
`engine.model.params` map is not expanded.

Log output must hide sensitive values. Field names matching `KEY`, `TOKEN`, `SECRET`,
`PASSWORD`, `AUTHORIZATION`, or values in a URL query that look like tokens, should all
be masked.

## Custom parameters: kwargs

`custom.kwargs` passes agent-specific custom parameters and is fixed to the type
`dict[str]string`:

```yaml
engine:
  name: review-cli
  custom:
    transport: local
    kwargs:
      profile: strict
      max_files: "20"
      report_format: markdown
```

`kwargs` and `env` have different responsibilities:

| Field | Purpose | Suitable for sensitive values |
| --- | --- | --- |
| `custom.env` | Credentials, tokens, runtime environment variables | Yes, but logs must mask them |
| `custom.kwargs` | Agent behavior parameters, switches, business config | No |

Values in `kwargs` support environment variable references:

```yaml
custom:
  kwargs:
    profile: ${CUSTOM_AGENT_PROFILE:-default}
```

`kwargs` values may also reference built-in template variables (for example
`${case_id}` or `${prompt}`); they are rendered per case and exposed as
`${kwargs.<key>}`.

After resolution, `kwargs` reach the engine only through the templates the engine
declares — `custom.local.args` / `custom.local.cwd` / `custom.env` for a local engine,
or `custom.http.headers` / `custom.http.request_body` for an HTTP one. They are
**never** embedded in `SessionInput`: the local transport writes that payload into the
runtime workspace, where the agent under test and every other process in that
directory can read it, so an implicit copy of the kwargs map would bypass the
command-line rejection described under *Credential handling*. All kwargs values are
treated as strings; if the agent needs a number or boolean, it must parse it itself.

## Agent artifact archiving boundary

`skill-up`'s agent artifact archiving is driven by the `SessionResult` return value,
not by a workspace scan, the agent type, or the transport type. `skill-up` does not
auto-sync files just because an agent modified the workspace, a remote directory, or a
local temp directory.

Every file that needs to enter the report directory must be explicitly declared in
`SessionResult.artifacts`:

- Built-in agents and Custom Agents follow the same rule.
- An agent running inside the runtime may declare a `path` inside the runtime
  workspace.
- An HTTP or other remote agent may declare a downloadable `url`. `skill-up`
  GETs the exact declared URL (http/https only) and writes the body into the
  report's artifact directory under `name`. The download is best-effort and
  bounded (256 MB cap, request timeout): a non-2xx status, transport error, or
  over-cap body is logged and skipped without failing the run. A URL embedding
  the configured API key is refused up front, and logged error strings are
  scrubbed of the configured `api_key` and `engine.custom.env` secrets. Only the
  declared URL is fetched and **redirects are not followed** (a 3xx is skipped),
  so the artifact host cannot redirect the fetch to a different endpoint — SSRF
  is otherwise the engine/operator's responsibility, the same trust posture as
  the HTTP transport.
- Any agent may declare `content` or `content_base64` for small files.

Undeclared files are not detected, downloaded, or written into the report directory by
`skill-up`.

If an HTTP agent needs to read local workspace files, it must explicitly declare the
request input files via `custom.http.files`. This is request input, not workspace
sync; `skill-up` only uploads the declared file set and does not scan the whole
workspace.

## Built-in template variables

The Custom Engine config also supports the following template variables provided by
`skill-up`:

| Variable | Description |
| --- | --- |
| `${workspace}` | Absolute path of the current runtime workspace |
| `${prompt}` | The current case's single-turn prompt; empty for multi-turn cases |
| `${messages_json}` | The current case's message array as a JSON string |
| `${messages}` | The current case's message array; used as a structured value only inside a JSON body, payload, or input-file template |
| `${session_input}` | The standard SessionInput structure; used as a structured value only inside a JSON body, payload, or input-file template |
| `${session_input_json}` | The standard SessionInput as a JSON string |
| `${session_id}` | The previous turn's continuation ID, available only in `custom.http.request_body`; empty on the first stateful invocation |
| `${input_file}` | Suggested runtime input file path, default `inputs/messages.json` |
| `${output_file}` | Suggested runtime output file path, default `outputs/session-result.json` |
| `${model}` | Model reference in `provider/name` form; empty string when `engine.model` is unset |
| `${model_provider}` | `engine.model.provider`; empty string when unset |
| `${model_name}` | `engine.model.name`; empty string when unset |
| `${api_key}` | API key resolved by the existing credential chain; sensitive value, must be masked in logs |
| `${case_id}` | The current case ID |
| `${variant}` | `with_skill` or `without_skill` |
| `${max_turns}` | The current case's maximum number of interaction turns |
| `${timeout_seconds}` | The current Engine call timeout |
| `${kwargs}` | The structured object of `custom.kwargs`; used as a structured value only inside a JSON body or input-file template |
| `${kwargs_json}` | `custom.kwargs` as a JSON string |
| `${kwargs.<key>}` | References a single kwarg value, e.g. `${kwargs.profile}` |

Template variables and environment variables share the same syntax space. When a name
collides, the built-in template variable takes precedence.

## Multi-turn conversation input contract

A Custom Engine must support a unified message array as the standard input form.
`skill-up` normalizes the case input into `messages`:

```json
[
  { "role": "user", "content": "First read the current directory." },
  { "role": "assistant", "content": "Done." },
  { "role": "user", "content": "Now generate a report based on what you just learned." }
]
```

A single-turn case is equivalent to an array containing only one `user` message.
`prompt` is just a convenience variable exposed for simple CLIs; the primary contract
of a Custom Engine should be based on `messages`.

### SessionInput format

`skill-up` constructs a unified `SessionInput` for each agent invocation. The local
transport is recommended to write it into `${input_file}`; the HTTP transport uses it
as the JSON request body by default, or as the multipart `payload` field when file
uploads are present.

```json
{
  "case_id": "multi-turn-report",
  "variant": "with_skill",
  "workspace": "/tmp/skill-up/workspace",
  "model": "openai/gpt-4.1",
  "session_id": "session-from-the-previous-turn",
  "messages": [
    { "role": "user", "content": "First read the current directory." },
    { "role": "assistant", "content": "Done." },
    { "role": "user", "content": "Now generate a report based on what you just learned." }
  ],
  "max_turns": 12,
  "timeout_seconds": 300
}
```

`SessionInput` deliberately carries no `custom.kwargs` map. The local transport
materializes this payload inside the runtime workspace, so every field is readable by
the engine's child processes — including the agent under test — and by any other
process working in that directory. The same strict resolver that keeps `${kwargs}` /
`${kwargs_json}` / `${session_input}` out of command lines therefore keeps the kwargs
map out of the payload. Wire each kwarg explicitly through `${kwargs.<key>}` in
`custom.local.args` / `custom.env` / `custom.http.headers`, or pass the whole map with
`${kwargs}` in `custom.http.request_body`.

`messages[*].role` supports `system`, `user`, `assistant`, and `tool`.

`content` is defined as a string in the first version. If multimodal or structured
content is needed later, it should be extended as `content_blocks` rather than
changing the meaning of `content`.

### Session state boundary

Each case variant and retry attempt is an independent session. A Custom Engine must
not depend on implicit remote session state or a "latest session" lookup across
cases, variants, workers, iterations, or retries.

### Multi-turn execution semantics

In the default `batch` mode, a Custom Engine receives all configured `messages` in
one invocation and should treat them as the same conversation history.

With `conversation_mode: stateful`, skill-up invokes the engine once per user turn.
The first `SessionInput` contains one message and omits `session_id`. A successful
result must return `session_id` whenever another turn remains; skill-up places that
exact ID in the next `SessionInput`. The ID may rotate on
every response. Missing an ID before a required continuation is an execution error;
the last turn and a turn that triggers `skip_remaining` do not require one.

Stateful results are per-turn increments: their transcript and usage describe the
current invocation. skill-up stamps the logical turn number, accumulates usage and
artifacts, and uses turn-scoped report directories so same-named artifacts cannot
replace earlier evidence. The evaluator remains responsible for post-conditions,
capture and substitution, early stopping, and per-turn judge assertions.

The returned `transcript` should contain at least the input messages and the final
assistant reply. If the Engine produces tool calls or intermediate assistant messages
during execution, they should be appended to the transcript in order of occurrence.

## Local transport

The `local` transport runs a command via `runtime.Exec`. The command runs inside the
current runtime, so it can access the runtime workspace, installed skills, fixtures,
MCP config, and environment variables.

Top-level `skills` are installed before the main run agent executes. If
`judge.type: agent_judge` declares `judge.skills`, those Skills are installed
separately before the judge agent runs. Both paths use the Agent adapter's
`InstallSkill` implementation; skill-up does not concatenate Skill files into
the prompt as a fallback. Custom and remote engines that need judge Skills must
make their agent process discover the installed Skill directory according to
their own conventions.

Example:

```yaml
engine:
  name: review-cli
  model:
    provider: openai
    name: gpt-4.1
  custom:
    transport: local
    conversation_mode: stateful
    timeout_seconds: 300
    response_format: session_result
    env:
      OPENAI_API_KEY: ${api_key}
    kwargs:
      profile: strict
      max_files: "20"
    local:
      command: ${REVIEW_AGENT_BIN}
      args:
        - run
        - --input
        - ${input_file}
        - --workspace
        - ${workspace}
        - --model
        - ${model}
        - --profile
        - ${kwargs.profile}
        - --output
        - ${output_file}
      cwd: ${workspace}
      input_file: ${input_file}
      output_file: ${output_file}
```

Invocation rules:

1. `skill-up` writes the path specified by `custom.local.input_file` inside the
   runtime, with the contents being the input-file JSON defined above.
2. `skill-up` renders `command`, `args`, `cwd`, and `env`.
3. `skill-up` assembles the command with shell-safe quoting, or executes it directly
   through an argv interface supported by the runtime.
4. The command must exit within `timeout_seconds`.
5. If `output_file` is configured, the result is read from that file first.
6. If `output_file` is not configured, the result is read from stdout.
7. With `custom.response_format: text`, stdout is used as `final_message` to build a
   minimal `SessionResult`.

File modifications by a local task should happen under `${workspace}`. If those files
need to enter the report directory, the agent must explicitly declare them in the
`artifacts` of the result.

### Example: ZCode CLI

ZCode is a Claude Code-shaped CLI with a headless mode, and a
small adapter is enough to run it over the local transport. Its flags map onto the
SessionInput contract like this: `-p <prompt>`, `--json`, `--resume <sessionId>`
for stateful turns, `--cwd <dir>`, `--mode <build|edit|plan|yolo|guarded>`, and
`--disallowed-tools <names>`.

The adapter (a ~100-line Node script, attached to GitHub issue #377) reads the
`SessionInput`, spawns ZCode with those flags, parses the JSON reply, and writes the
`SessionResult`. The engine config stays declarative (the adapter path resolves
inside the runtime workspace, so ship it with the skill or copy it in first).

The Docker runtime below needs two things the stock `node:22` image does not
provide:

- **A ZCode build inside the image.** The adapter starts ZCode with `node`, so
  the image needs the ZCode bundle and whatever it loads next to it. Derive an
  image and point `image` at that:

  ```dockerfile
  FROM node:22
  COPY zcode/ /opt/zcode/
  ENV ZCODE_CLI=/opt/zcode/zcode.cjs
  ```

- **`ZCODE_CLI` set to the path inside the container.** `${ZCODE_CLI}` is
  expanded on the host when the config loads, and the value reaches the
  container through `docker --env` unchanged, so a host install path is not
  visible in the container. The default below is the in-container path; if you
  export the variable yourself, export that same path and not the path of a
  host install. Without `ZCODE_CLI` the reference adapter falls back to
  `D:\Program Files\ZCode\resources\glm\zcode.cjs`, a Windows desktop path a
  Linux container does not have.

Shipping the build with the case files works as well: a `context.repo_fixture`
directory is uploaded into the runtime workspace, so
`ZCODE_CLI: ${workspace}/zcode.cjs` points at the copy.

```yaml
environment:
  # `yolo` removes ZCode's approval prompts, so it needs an isolating runtime.
  # `none` runs ZCode on your host with your privileges.
  type: docker
  # The image has to carry a ZCode build; see the Dockerfile above.
  image: your-registry/zcode:22
engine:
  name: zcode
  custom:
    transport: local
    conversation_mode: stateful
    response_format: session_result
    timeout_seconds: 300
    env:
      ZCODE_CLI: ${ZCODE_CLI:-/opt/zcode/zcode.cjs}
      ZCODE_MODE: ${kwargs.mode}
    kwargs:
      mode: yolo  # needs the isolating runtime above; see the notes below
    local:
      command: node
      args:
        - adapters/zcode-runner.mjs
        - --input
        - ${input_file}
        - --output
        - ${output_file}
      cwd: ${workspace}
      output_file: ${output_file}
```

`output_file` repeats the `--output` argument above on purpose. The adapter writes
its `SessionResult` to that file and prints nothing to stdout, and a local transport
reads the result from stdout unless `local.output_file` names the file — so without
the last line the run completes and reports no usable result. Keep the two values
the same path.

Three behaviours are worth knowing before copying it:

- `--mode yolo` removes ZCode's approval prompts, so it belongs under an isolating
  runtime (`environment.type: docker` / `opensandbox`). With the default `none`
  runtime ZCode executes shell and file tools on your host with your privileges; on
  `none`, use `--mode build` (or `guarded`) and narrow `--disallowed-tools` instead.
- Tool calls that would wait for a human must not: run in the CLI's most autonomous
  permission mode (`--mode yolo` above) and, where the CLI supports it, disallow the
  interactive question tool (`--disallowed-tools AskUserQuestion`). Otherwise cases
  that reach an approval point hang until the deadline while simple cases pass.
- On the Windows desktop CLI 0.17.1 build tested in issue #377, headless ZCode
  resolved the model from the personal channel's `providerOrder` and offered no
  per-run `--model` flag, so `${model}` / `${model_name}` could not be forwarded
  there. This is a finding about that build, not a documented API limit: ZCode
  v3.18.2's standalone configuration docs describe selecting a custom provider
  and model through a separate configuration file
  (`ZCODE_PERSONAL_PROVIDER_CONFIG_FILE`), which says nothing about a `--model`
  flag or subscription-account models. Scope per-case model selection to the
  version you run. If your build documents a model flag, the wrapper has to
  parse the option and forward it itself: `local.args` only hands the value to
  the wrapper, and the reference adapter does not pass arbitrary options
  through to ZCode.

## HTTP transport

The `http` transport is used for a remote agent service or a local HTTP agent service.
It receives the standard `SessionInput`, and after execution returns text, transcript,
and artifact declarations through `SessionResult`. `skill-up` only downloads or
writes artifacts explicitly declared in the result.

Example:

```yaml
engine:
  name: remote-review-agent
  model:
    provider: openai
    name: gpt-4.1
  custom:
    transport: http
    conversation_mode: stateful
    timeout_seconds: 300
    response_format: session_result
    kwargs:
      profile: strict
      max_files: "20"
    http:
      url: ${CUSTOM_AGENT_ENDPOINT}/v1/run
      method: POST
      headers:
        Authorization: Bearer ${api_key}
        Content-Type: application/json
      files:
        - path: diff.patch
          required: true
        - path: "src/**/*.go"
          required: false
        - path: "**/*"
          required: false
      request_body: ${session_input}
```

Invocation rules:

1. `skill-up` renders the string values in the URL, headers, and request body.
2. When `custom.http.request_body` is not configured, the HTTP request body defaults
   to `${session_input}`.
3. If a field value in `request_body` is exactly `${session_input}`, `${messages}`, or
   `${kwargs}`, it is injected as a JSON structure, not as a string.
4. If `custom.http.files` is configured, `skill-up` expands the declared file set
   from the runtime workspace and uploads each file as multipart form-data.
5. With no file uploads, the request body is JSON-encoded.
6. With file uploads, multipart form-data is used; the JSON body becomes the `payload`
   field of the multipart request.
7. A non-2xx HTTP status is treated as an Engine execution error.
8. With `custom.response_format: session_result`, the response body must be
   `SessionResult` JSON.
9. With `custom.response_format: text`, the response body is used as `final_message`.

### HTTP multi-turn conversations

The multi-turn semantics of the HTTP transport are the same as the local transport:
batch mode sends the complete conversation in one request. Stateful mode sends one
user message per request and carries the opaque `session_id` returned by the server
into the next payload. The server owns the corresponding conversation state; skill-up
never discovers a "latest" session or shares an ID between case attempts.

With file uploads, the multipart structure is:

- `payload`: the `SessionInput` JSON
- `files`: one or more file parts, where `filename` is the workspace-relative path

Like other transports, HTTP artifact archiving is driven by the result: files not
declared in `artifacts.files` or a compatible field are not detected, synced, or
downloaded by `skill-up`.

### HTTP input files

`custom.http.files` passes a set of files from the runtime workspace to the agent as
HTTP request input:

```yaml
custom:
  http:
    files:
      - path: diff.patch
        required: true
      - path: fixtures/context.json
        required: false
      - path: "src/**/*.go"
        required: false
      - path: "**/*"
        required: false
```

Field reference:

| Field | Required | Description |
| --- | --- | --- |
| `path` | yes | A relative file path or glob pattern inside the runtime workspace |
| `required` | no | Defaults to `true`; when `false`, a missing file is skipped |

Constraints:

- `path` must be a relative path inside the runtime workspace; it cannot be absolute
  and cannot contain `..`.
- `path` may be an exact file path or a glob pattern.
- When it contains glob metacharacters (`*`, `?`, `[`, `]`, `**`) it is expanded as a
  glob; otherwise it is treated as an exact file path.
- Globs are expanded only inside the runtime workspace; results do not escape the
  workspace.
- Globs only upload files; directories themselves are not uploaded as separate
  entries.
- `**/*` selects every matching file under the workspace.
- Each matching file is uploaded as a separate multipart file part, keeping its
  workspace-relative path.
- With `required: true`, an exact file that does not exist or a glob that matches
  nothing is treated as a config/input error.
- With `required: false`, an exact file that does not exist or a glob that matches
  nothing causes that entry to be skipped.
- Files are uploaded with their original content.
- Workspace files not explicitly selected by `custom.http.files[].path` are not
  uploaded.
- Uploaded files are only HTTP request input and do not change the artifact archiving
  rules.

The multipart file part should use the fixed field name `files`, with each part's
`filename` carrying the workspace-relative path, e.g. `src/main.go`.

## Result contract

The standard result of a Custom Engine is `SessionResult` JSON:

```json
{
  "engine": "custom",
  "model": "openai/gpt-4.1",
  "session_id": "session-for-the-next-turn",
  "exit_code": 0,
  "duration_ms": 45200,
  "turns": 3,
  "input_tokens": 1200,
  "output_tokens": 450,
  "final_message": "Review completed. Found one issue.",
  "stderr": "",
  "transcript": [
    { "role": "user", "content": "Review the current diff." },
    { "role": "assistant", "content": "Found one issue in config parsing." }
  ],
  "artifacts": {
    "workspace_diff": "diff --git a/report.md b/report.md ...",
    "generated_files": ["outputs/report.md"],
    "logs": "agent log text"
  }
}
```

### Required fields

| Field | Type | Description |
| --- | --- | --- |
| `exit_code` | integer | Engine process or remote task exit code; `0` on success |
| `final_message` | string | The agent's final output text; may be empty, but not recommended |

### Optional fields

| Field | Type | Description |
| --- | --- | --- |
| `engine` | string | Identifier of the responder; filled by `skill-up` with `engine.name` when unset |
| `model` | string | Model reference explicitly observed by the engine. It remains empty when the engine does not report one; skill-up does not infer it from the applied input configuration. |
| `session_id` | string | Opaque continuation ID. Required in stateful mode when another turn remains; it may rotate on every result. |
| `duration_ms` | integer | Engine-side elapsed time; filled by `skill-up` with the call duration when unset |
| `turns` | integer | Number of agent interaction turns |
| `input_tokens` | integer | Number of input tokens |
| `output_tokens` | integer | Number of output tokens |
| `stderr` | string | Error output or diagnostic information |
| `transcript` | array | Unified transcript |
| `artifacts` | object | Artifacts, logs, and workspace diff |
| `measurements` | object | Runtime measurements with names and units. Informational only; see [Measurements contract](#measurements-contract) |

### Transcript contract

`transcript` uses a unified message structure, with `role` supporting `system`,
`user`, `assistant`, and `tool`. If the custom engine cannot provide a full
transcript, it should at least return `final_message`. `skill-up` builds a minimal
transcript from the input messages and `final_message`.

### Artifacts contract

```json
{
  "workspace_diff": "diff --git ...",
  "generated_files": ["outputs/report.md"],
  "files": [
    { "name": "report.md", "path": "outputs/report.md", "content_type": "text/markdown" },
    { "name": "remote-report.html", "url": "http://127.0.0.1:8080/artifacts/report.html", "content_type": "text/html" },
    { "name": "summary.json", "content": "{\"status\":\"pass\"}", "content_type": "application/json" }
  ],
  "logs": "agent logs"
}
```

`generated_files` is a lightweight field compatible with the existing report
structure, suitable for the local transport returning file paths that already exist
inside the runtime workspace. Relative paths are rooted at the runtime workspace; when
the local transport returns an absolute path, it must be inside the runtime workspace.

`artifacts.files` is the structured artifact field recommended for Custom Engines:

| Field | Required | Description |
| --- | --- | --- |
| `name` | yes | Artifact file name, used for archiving into the report directory |
| `path` | conditional | File path inside the runtime workspace, common for the local transport |
| `url` | conditional | Downloadable URL, common for the HTTP transport |
| `content` | conditional | Inline content for a small text artifact |
| `content_base64` | conditional | base64 content for a binary artifact |
| `content_type` | no | MIME type |

At least one of `path`, `url`, `content`, `content_base64` must be provided. A
non-local transport must not point `generated_files` or `files.path` at an arbitrary
host file path.

### Measurements contract

The fixed fields above carry four numbers about a run: `duration_ms`, `turns`,
`input_tokens` and `output_tokens`. An engine that measures anything else — decode
throughput at given context lengths, time to first token, effective context length —
reports it in the optional `measurements` object, where every value has a name and a
unit. Both transports accept it.

skill-up validates the object, masks it, and stores it in `result.json` and
`report.json`. It does nothing else with it:

- Measurements describe what happened during execution. They are not quality scores.
  They never change `PASS` / `FAIL` / `ERROR` / `SKIP`, pass rates, or the benchmark,
  and no threshold applies to them.
- They are separate from the named metrics a judge reports, which are quality scores
  in `[0, 1]` stored in the `metrics` field of a result. The two have their own id
  namespaces, so a measurement id never collides with a metric id, and neither
  changes the other.
- skill-up does not verify them. Every stored set is marked
  `"trust": "engine_reported"`.
- A defect in `measurements` never fails the case. It is recorded as a diagnostic
  next to the result, and the rest of the `SessionResult` is used as usual.

#### Worked example: a decode-speed sweep

An instrumented harness, wrapped as a Custom Engine, sends streaming requests at fixed
context lengths, measures the decode speed at each one, and fits a baseline speed and
the context length at which the speed falls to half of it.

```json
{
  "exit_code": 0,
  "final_message": "Decay sweep finished.",
  "measurements": {
    "schema_version": 1,
    "provenance": {
      "producer": "dsh-eval-harness",
      "producer_version": "e90c255",
      "measured_at": "2026-11-17T08:00:00Z",
      "subject": "provider=example model=example-model (the deployment as measured, not the architecture)",
      "method": "Streaming requests at nominal context steps; a per-request nonce defeats prefix caching; temperature 0, max_tokens 256; median of 3 repeats per step."
    },
    "scalars": [
      {
        "id": "baseline_decode_tps",
        "unit": "tok/s",
        "value": 200.0,
        "description": "1/a of the least-squares fit tps(n) = 1/(a + b*n)"
      },
      {
        "id": "half_speed_context",
        "unit": "token",
        "value": 67000,
        "description": "context length where the fitted speed is half of baseline"
      }
    ],
    "series": [
      {
        "id": "decode_tps",
        "unit": "tok/s",
        "description": "median decode speed at each requested context length",
        "axis": {"id": "requested_context_tokens", "unit": "token"},
        "points": [
          {"at": 8192, "value": 178.2},
          {"at": 16384, "value": 160.7},
          {"at": 32768, "value": 134.3},
          {"at": 65536, "value": 101.1},
          {"at": 131072, "value": 67.7},
          {"at": 262144, "availability": "MISSING", "reason": "request_timed_out"}
        ]
      },
      {
        "id": "observed_input_tokens",
        "unit": "token",
        "description": "input tokens the provider reported for each request",
        "axis": {"id": "requested_context_tokens", "unit": "token"},
        "points": [
          {"at": 8192, "value": 8201},
          {"at": 16384, "value": 16390},
          {"at": 32768, "value": 32779},
          {"at": 65536, "value": 65541},
          {"at": 131072, "value": 131080},
          {"at": 262144, "availability": "MISSING", "reason": "request_timed_out"}
        ]
      }
    ]
  }
}
```

`at` is a position on the series' declared axis. Here the axis is the context length
the harness **requested**, because that is known for every step, including the one
that timed out. The input-token count the provider **observed** is a second series
on the same axis. At 262144 tokens the request timed out, so both series report that
step as missing instead of guessing a value.

The `measurements` object of this example is also the test fixture
`internal/measurement/testdata/decode_sweep.json`; keep the two in step.

#### Fields

| Field | Required | Description |
| --- | --- | --- |
| `schema_version` | yes | Must be the integer `1`, written exactly so; `1.0` and `1e0` are rejected |
| `provenance` | yes | How the values were produced; see below |
| `scalars` | no | Entries with one value each, for the whole session or for the turn that reported them |
| `series` | no | Entries with an ordered list of points along a declared axis |

`provenance` is the engine's own account. Its text is masked the same way as
`stderr` and `final_message`.

| Field | Required | Limit | Description |
| --- | --- | --- | --- |
| `producer` | yes | 1–64 characters | The tool that took the measurements |
| `producer_version` | no | 512 bytes | Its version or commit |
| `measured_at` | no | RFC 3339 | When the measurements were taken |
| `subject` | no | 512 bytes | What was measured, for example provider, model and endpoint. It is for people to read and is never used as a matching key |
| `method` | no | 2 KiB | How it was measured |

A `scalars` entry:

| Field | Required | Description |
| --- | --- | --- |
| `id` | yes | Matches `^[a-z][a-z0-9_-]{0,63}$`. Unique within one `measurements` object, across `scalars` and `series` together |
| `unit` | yes | 1–32 characters from `[A-Za-z0-9/%._^*-]`; see [Units](#units) |
| `value` | conditional | A finite JSON number |
| `availability` | no | `AVAILABLE` or `MISSING`. Defaults to `AVAILABLE` when `value` is present |
| `reason` | with `MISSING` | A code matching `^[a-z][a-z0-9_]{0,63}$`, for example `request_timed_out` |
| `description` | no | Up to 256 bytes; how the value was derived |

A `series` entry has the same `id`, `unit` and `description`, plus:

| Field | Required | Description |
| --- | --- | --- |
| `axis` | yes | What the series is measured along: an object with its own `id` and `unit`. Axis ids are not entry ids and may repeat across series |
| `points` | yes | The ordered points. Each has `at`, a finite number that is strictly greater than the previous point's, and `value` / `availability` / `reason` exactly as in a scalar |

Typical axes are `{"id": "requested_context_tokens", "unit": "token"}` for a context
sweep, `{"id": "step", "unit": "1"}` for agent steps and
`{"id": "elapsed", "unit": "s"}` for a time series. A series has one point per step.
Raw repeats and per-chunk timings belong in `artifacts.files`.

Positions are compared as double-precision numbers, which is how most JSON readers
see them. Two positions that are equal once read as a float64, such as
`9007199254740992` and `9007199254740993`, are the same position, and the series is
rejected. Each stored `at` still keeps the spelling the engine sent.

The engine computes every value. skill-up never derives a scalar from a series, and
never sums or averages measurements across turns, repeats or runs.

#### Units

`unit` is an opaque, case-sensitive label. skill-up checks its shape and compares it
exactly; it never converts units, so the same `id` with a different unit is a
different measurement. Use these spellings where they apply, so that results from
different engines can be compared:

| Quantity | Spelling |
| --- | --- |
| Time | `s`, `ms` |
| Tokens | `token` |
| Throughput | `tok/s` |
| Size | `byte` |
| Ratio | `%` |
| Cost | `usd` |
| Count or dimensionless value | `1` |

#### Missing and non-finite values

An entry or a point carries exactly one of two things:

- a `value`, optionally with `"availability": "AVAILABLE"`;
- `"availability": "MISSING"` with a `reason`, and no `value`.

A missing value is stored as missing. It is never written as `0`, interpolated, or
dropped. A JSON `null` is read as an omitted field, for `measurements` itself and for
every optional field inside it.

JSON has no `NaN` or `Infinity`. A serializer that writes them as bare tokens —
Python's `json.dumps` does so by default — produces a document that is not JSON, so
skill-up cannot read **any** field of the `SessionResult` and the case is reported as
a result error. Serialize with `allow_nan=False` (or the equivalent), and report a
value that came out non-finite as `MISSING` with a reason such as `fit_diverged`. A
number that is valid JSON but too large for a float64, such as `1e999`, rejects only
its own entry.

#### Validation

The engine is not trusted, so the object is parsed strictly. Values are never
truncated or clamped: a cut series would silently change its meaning, so it is
rejected instead.

A **whole-object defect** rejects the entire `measurements` object:

- `schema_version` is missing or is not the integer literal `1`;
- the value is not a JSON object, or `scalars` / `series` is not an array;
- a JSON object repeats a key, at any level;
- a field outside this contract appears, at any level;
- `provenance` is missing or invalid;
- a whole-object limit is exceeded (see [Result bounds](#result-bounds)).

An **entry defect** rejects only that scalar or series; valid siblings are kept:

- an invalid `id` or `unit`;
- an `id` carried by more than one entry — every entry carrying it is rejected,
  because the value is ambiguous;
- a `value` that is not a finite number;
- a `value` together with `MISSING`, or neither a `value` nor `MISSING`;
- `MISSING` without a valid `reason`, or a `reason` on an available value;
- a bad point (`at` is not a finite number or does not increase when read as a
  float64, or the value is invalid) — it rejects its whole series;
- a series over the point limit, or a `description` over its limit.

Every rejection is recorded as a diagnostic:

| Field | Description |
| --- | --- |
| `scope` | `object` when the whole object was rejected, `entry` when one scalar or series was |
| `code` | A stable reason code, listed below |
| `path` | Where the defect is, for example `series[0].points[3]` or `provenance.method` |
| `id` | The rejected entry's id, when that id is itself valid |
| `detail` | A short hint written by skill-up |

A diagnostic never repeats engine text that failed validation.

Whole-object codes: `invalid_json`, `payload_too_large`, `not_an_object`,
`duplicate_key`, `unknown_field`, `invalid_structure`, `unsupported_schema_version`,
`invalid_provenance`, `too_many_entries`, `too_many_points`.

Entry codes: `invalid_entry`, `invalid_id`, `duplicate_id`, `invalid_unit`,
`description_too_long`, `invalid_value`, `invalid_availability`, `conflicting_value`,
`missing_value`, `invalid_reason`, `invalid_axis`, `invalid_point`, `too_many_points`.

#### Where measurements are stored

`result.json` and `report.json` carry two fields:

- `engine_measurements`: the validated measurements, with a `source` block that
  skill-up adds;
- `engine_measurement_diagnostics`: the rejections.

A single-turn case carries them on the case result. A multi-turn case carries them on
the turn result whose `SessionResult` reported them; nothing is carried over or
merged between turns. Both fields are omitted when the engine sent no `measurements`,
so results without measurements are unchanged.

```json
{
  "case_id": "decode-sweep",
  "status": "PASS",
  "engine_measurements": {
    "schema_version": 1,
    "source": {"engine": "tps-harness", "transport": "local", "trust": "engine_reported"},
    "provenance": {"producer": "dsh-eval-harness", "producer_version": "e90c255"},
    "scalars": [
      {"id": "baseline_decode_tps", "unit": "tok/s", "value": 200.0, "availability": "AVAILABLE"}
    ],
    "series": [
      {
        "id": "decode_tps",
        "unit": "tok/s",
        "axis": {"id": "requested_context_tokens", "unit": "token"},
        "points": [
          {"at": 8192, "value": 178.2, "availability": "AVAILABLE"},
          {"at": 262144, "availability": "MISSING", "reason": "request_timed_out"}
        ]
      }
    ]
  },
  "engine_measurement_diagnostics": [
    {"scope": "entry", "code": "invalid_unit", "path": "scalars[1]", "id": "broken_unit"}
  ]
}
```

`source` records the configured `engine.name` and the transport that delivered the
result. The case, the run and the turn are given by where the block sits in the file.
`availability` is always written out, and numbers keep the spelling the engine sent.

When anything is rejected, skill-up also logs one warning for that result, naming the
first diagnostic's code and path.

Only the engine under test is recorded. A custom engine that runs as an `agent_judge`
engine may send the field; it is validated the same way, but nothing is stored.

Measurements do not appear in `grading.json`, `benchmark.json`, the JUnit, HTML and
Markdown reports, OTel attributes, or the JSONL evaluation-event stream. Built-in
agents do not report them. A skill-up version that predates this contract ignores the
field, so an engine can send `measurements` to any version.

## Error handling

A Custom Engine call failure falls into three categories:

| Category | Condition | Handling |
| --- | --- | --- |
| Config error | Missing required field, unresolved environment variable, invalid transport | Fails before the run |
| Invocation error | Local command cannot start, non-2xx HTTP, timeout | Case result is `ERROR` |
| Result error | Returned JSON cannot be parsed, missing `exit_code`, wrong field type | Case result is `ERROR` |

If the Engine returns a valid `SessionResult` with `exit_code != 0`, the runner should
keep that `SessionResult` and mark the case as an execution error. `stderr` and
`final_message` should enter the report to aid debugging.

A defect inside `measurements` is none of these. The field is informational, so an
invalid object or entry is recorded as a diagnostic and the case keeps the verdict it
would have had without the field. The one exception is a document that is not JSON at
all, for example one containing a bare `NaN`: it is a result error like any other
unparseable result. See [Measurements contract](#measurements-contract).

## Security constraints

skill-up does not trust the custom engine command or its returned `SessionResult`.
The hardening below is enforced in code; treat each item as part of the contract.

### Trust model

| Source | Trusted? | Where enforced |
| --- | --- | --- |
| `eval.yaml` (the operator) | Trusted | Validation only catches mistakes |
| The custom engine process | **Not trusted** | Process group kill, timeout, output bounds |
| The `SessionResult` JSON the engine returns | **Not trusted** | Schema validation, path confinement, size caps |
| `engine.custom.env` values at run time | Treated as secrets | Masked in captured output |

### Credential handling

- `${api_key}`, `${kwargs.<key>}` whose name normalizes to a secret-like form
  (`api_key`, `token`, `secret`, `password`, `credentials`, `authorization`), and the
  aggregate forms `${kwargs}` / `${kwargs_json}` / `${session_input}` /
  `${session_input_json}` are **rejected** by the strict resolver when referenced in
  any command-line context (`local.command`, `local.args`, `local.cwd`,
  `local.input_file`, `local.output_file`, plus the HTTP equivalents). Secrets must
  reach the agent through `engine.custom.env`.
- Environment-variable references whose name itself is secret-like
  (`API_KEY`, `*_TOKEN`, `*_SECRET`, …) are rejected in command-line contexts too.
- `${VAR:-default}` defaults whose **literal** value matches a well-known credential
  shape (`sk-…`, `sk-ant-…`, `ghp_…`, `AIza…`, `AKIA…`, `xox*-…`, JWT) are rejected
  even when the variable name is benign. The pattern list is intentionally
  conservative — it catches the common cases, not every vendor.
- `SessionResult.Stderr` and `FinalMessage` written into the report are masked: the
  configured model-layer API key and every value passed via `engine.custom.env`
  (≥ 8 characters) are replaced with `***REDACTED***` before the result leaves the
  agent.
- Every string inside `measurements` is masked the same way before it is validated
  or stored. Free text (`provenance` fields, `description`) is stored redacted. An
  `id` or `reason` that embeds a secret no longer matches its pattern once masked,
  so that entry is rejected, and the diagnostic does not repeat the text. A `unit`
  that embeds one is stored redacted, or rejected when it no longer fits the
  pattern.
- kwargs keys that collide with a built-in template variable (`model`, `case_id`,
  `max_turns`, `workspace`, …) are rejected at validation; rename them.
- `SessionInput` carries no `custom.kwargs` map. The local transport writes that
  payload into the runtime workspace, so an implicit copy of the kwargs map would
  bypass the command-line rejection above — the file is readable by the agent under
  test. kwargs must be wired explicitly through the templates above.

### Workspace confinement

- `local.cwd`, `local.input_file`, and `local.output_file` are confined to the
  runtime workspace. Absolute paths must already point inside the workspace;
  relative paths are joined against the workspace root. `..` traversal is rejected.
- The check runs `filepath.EvalSymlinks` against the workspace root and against the
  deepest existing ancestor of the supplied path. Symlinks pointing outside the
  workspace are caught even when planted under workspace-relative names.
- The same confinement is re-run **at every use site** (`clearStaleOutputFile`,
  `readRawResult` before `DownloadFile`, `archiveRenamedPathArtifact` before
  `DownloadFile`, `collectArtifacts` before registering paths). This closes the
  TOCTOU window where the engine, after the pre-run validation, plants a
  not-yet-existing parent (e.g. `outputs/newdir`) as a symlink pointing outside
  the workspace.
- `artifacts.files[].path` and any legacy `generated_files` entries returned by the
  engine are filtered through the same workspace check; out-of-bound entries are
  dropped with a warning rather than silently followed through `DownloadFile`.

### Result bounds

- `artifacts.files[].name` is required. Empty names previously caused inline entries
  to be silently dropped by `writeInlineArtifact`.
- `artifacts.files[].content` and the base64-decoded payload of
  `artifacts.files[].content_base64` are capped at **50 MB per file** and **200 MB
  in aggregate** per `SessionResult`. The pre-decode estimate uses
  `len(content_base64) * 3 / 4`; an exact post-decode check enforces the cap if the
  estimate was off.
- `artifacts.files[].url` downloads are read through an `io.LimitReader` capped at
  **256 MB** and a per-download timeout; an over-cap body, a non-2xx status (3xx
  redirects are not followed), a non-http(s) scheme, or a transport error is
  logged and skipped without failing the run. The download writes to the report's
  artifact directory, not the workspace, so it bypasses the `f.Path` workspace
  confinement by construction.
- `measurements` is bounded by the limits below. Nothing is truncated to fit: going
  over a limit rejects the whole object or the entry concerned, and leaves a
  diagnostic. Bulkier raw data belongs in `artifacts.files`.

| Limit | Value | On overflow |
| --- | --- | --- |
| Serialized `measurements` object | 1 MiB | The whole object is rejected |
| Entries (`scalars` and `series` together) | 64 | The whole object is rejected |
| Points in one series | 1,000 | That series is rejected |
| Points in one result, counted as sent | 10,000 | The whole object is rejected |
| `provenance.producer` | 64 characters | The whole object is rejected |
| `provenance.subject`, `provenance.producer_version` | 512 bytes | The whole object is rejected |
| `provenance.method` | 2 KiB | The whole object is rejected |
| `description` of an entry | 256 bytes | That entry is rejected |

### Process and time bounds

- The custom command runs in a dedicated process group (`Setpgid`). When the run
  context cancels (timeout or upstream cancel), the whole group is killed so a
  backgrounded child does not outlive its parent.
- `cmd.WaitDelay` bounds how long `Wait` blocks on inherited pipes after the
  process exits; a clean exit with lingering stdio pipes is classified as exit 0
  (not a hard error) so an agent that backgrounds children is not reported as
  failed.
- `engine.custom.timeout_seconds` is clamped to the smaller of itself and the outer
  case deadline. `${timeout_seconds}` / `SessionInput.TimeoutSeconds` always reflect
  the real wall-clock budget the agent has.

### Logging discipline

- Environment-variable resolution failures are reported at config-load time, not
  half-way through a run.
- The pre-run cleanup of an explicitly-configured `output_file` only deletes the
  file when one already existed and prints a marker so the framework can distinguish
  "cleared a stale file" from "agent never wrote one". The default `output_file`
  path is never auto-deleted — it may be ordinary fixture input.

## Implementation notes (maintainers)

- `internal/config/schema.go` defines `CustomEngineConfig`, attached to
  `EngineConfig.Custom`.
- `internal/config/customengine.go` implements env reference resolution
  (`${VAR}` / `${VAR:-default}` / `${VAR?message}`), applied only to the
  `engine.custom` config tree and `engine.model` string values; built-in template
  variable names are left for run-time resolution.
- `internal/config/validator.go` first checks whether `engine.name` matches a built-in
  agent; when it does not, it requires `engine.custom` and validates the transport and
  required fields.
- `internal/agent/custom.go` implements `CustomAgent`.
- `internal/measurement` validates the optional `measurements` object and defines its
  stored form. `CustomAgent.parseSessionResult` hands it the raw field, so a defect
  there cannot fail the decode of the fields that grading depends on. The evaluator
  clears measurements from the aggregated multi-turn session, and the runner copies
  them onto `report.CaseResult` or `report.CaseTurnResult`.
- `internal/agent/factory.go` matches built-in agents first; when there is no match
  and `engine.custom` exists, it creates a `CustomAgent`; when there is no match and
  the custom config is missing, it reports
  `unsupported agent "<name>": missing engine.custom`.
- The local transport reuses `runtime.Exec`; the HTTP transport uses a host-side HTTP
  client.
- Unit tests cover env references, sensitive-value masking, local stdout JSON, local
  output-file JSON, HTTP JSON, and non-2xx HTTP.
