package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/internal/platform"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/internal/tokenusage"
	"github.com/alibaba/skill-up/pkg/transcript"
)

// CodexAgent implements Agent for codex CLI.
type CodexAgent struct {
	CLIAgent
}

// codexRuntimeMCP is what InstallMCP recorded for one runtime: the server names
// to approve, and the mocked servers to define on each codex exec command.
type codexRuntimeMCP struct {
	owner   *CodexAgent
	approve []string
	defined []runtime.MCPServerConfig
}

// codexMCPByRuntime is shared by every CodexAgent. Cases share one agent and
// run concurrently, and the evaluator creates a separate adapter for an agent
// judge, which runs in the case's runtime and must see the case's servers.
var codexMCPByRuntime = struct {
	sync.Mutex

	entries map[string]codexRuntimeMCP
}{entries: make(map[string]codexRuntimeMCP)}

// codexRuntimeKey identifies a runtime. Docker and OpenSandbox runtimes of
// concurrent cases report the same workspace path, so the path alone would mix
// their servers. The address is safe to use because the evaluator releases the
// entry before the runtime is closed and can be collected.
func codexRuntimeKey(rt Runtime) string {
	if v := reflect.ValueOf(rt); v.Kind() == reflect.Pointer {
		return fmt.Sprintf("%T@%x:%s", rt, v.Pointer(), rt.Workspace())
	}
	return rt.Workspace()
}

func codexMCPForRuntime(rt Runtime) codexRuntimeMCP {
	codexMCPByRuntime.Lock()
	defer codexMCPByRuntime.Unlock()
	return codexMCPByRuntime.entries[codexRuntimeKey(rt)]
}

// codexConfigKeyPattern matches the server names a dotted `-c mcp_servers.<name>...`
// path can address. Codex fails to load its config for any other name.
var codexConfigKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

const (
	codexEngineName     = "codex"
	codexDefaultVersion = "0.80.0"
	codexProcessSandbox = "--sandbox workspace-write"
	codexBypassSandbox  = "--dangerously-bypass-approvals-and-sandbox"
	codexCustomWireAPI  = "responses" // use /v1/responses instead of /v1/chat/completions for custom endpoints	
	// codexOpenAIOverrideProvider is the provider key emitted when callers
	// configure provider=openai with a custom BaseURL. The literal "openai"
	// name can't be reused because codex ships a built-in provider config
	// under that key and won't reliably merge our overrides onto it. The
	// "skill-up-" prefix makes the synthesised entry obvious when it shows
	// up in codex command lines or logs (e.g. `-c model_provider="skill-up-openai"`).
	codexOpenAIOverrideProvider = "skill-up-openai"
	codexUserRole               = "user"
	codexOutputText             = "output_text"
	codexInputText              = "input_text"
	codexAgentMsg               = "agent_message"
	codexFnCall                 = "function_call"
	codexFnCallOut              = "function_call_output"
	codexTokenCount             = "token_count"
	codexItemCompleted          = "item_completed"
	codexSessionMCPToolCall     = "McpToolCall"
	codexSessionCommandExec     = "CommandExecution"
	codexCommandToolName        = "command_execution"
	codexStdoutArtifactPath     = "stdout.json"
	codexRunArtifactPrefix      = "skill-up-codex."
	defaultJSONLRecordBytes     = 16 << 20
	codexDefaultOutputBytes     = 256 << 20
)

type codexJSONLLimits struct {
	recordBytes int
	outputBytes int64
}

func (a *CodexAgent) jsonlLimits(ctx context.Context) codexJSONLLimits {
	return codexJSONLLimits{
		recordBytes: positiveCodexByteKwarg(ctx, a.Cfg.Kwargs, KwargMaxJSONLRecordBytes, defaultJSONLRecordBytes),
		outputBytes: int64(positiveCodexByteKwarg(ctx, a.Cfg.Kwargs, KwargMaxJSONLOutputBytes, codexDefaultOutputBytes)),
	}
}

func positiveCodexByteKwarg(ctx context.Context, kwargs map[string]string, key string, fallback int) int {
	raw, ok := kwargs[key]
	if !ok {
		return fallback
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		logging.WarnContextf(ctx, "CodexAgent: engine kwarg %s=%q must be a positive integer; using %d", key, raw, fallback)
		return fallback
	}
	return value
}

// codexExecPathProbeCmd resolves $HOME/.local/bin (the codex binary, installed
// via `npm install -g` under the bootstrap's npm_config_prefix) and
// $HOME/.nvm/current/bin (node, needed by codex's #!/usr/bin/env node shebang).
const codexExecPathProbeCmd = `printf '%s' "$HOME/.local/bin:$HOME/.nvm/current/bin:$PATH"`

// NewCodexAgent creates a new CodexAgent.
func NewCodexAgent(cfg Config) *CodexAgent {
	if cfg.Name == "" {
		cfg.Name = codexEngineName
	}
	if cfg.CheckCmd == "" {
		cfg.CheckCmd = "command -v codex"
	}
	if cfg.VersionCmd == "" {
		cfg.VersionCmd = "codex --version"
	}
	if cfg.SkillPath == "" {
		cfg.SkillPath = ".codex/skills"
	}

	return &CodexAgent{
		CLIAgent: CLIAgent{BaseAgent: NewBaseAgent(cfg)},
	}
}

// Install installs Codex CLI when it is not already available in the runtime.
//
//nolint:dupl // each agent Install shares the same probe→merge→exec lifecycle; the deltas (probe const, default install cmd) are pulled out, leaving the orchestration intentionally similar.
func (a *CodexAgent) Install(ctx context.Context, rt Runtime) error {
	a.probeAndMergePATH(ctx, rt, codexExecPathProbeCmd)

	opts := ExecOptions{Cwd: "/"}
	opts = a.mergeExecOptionsEnv(ctx, opts, nil, nil)

	installCmd := a.Cfg.InstallCmd
	if installCmd == "" {
		installCmd = defaultCodexInstallCmdForVersion(a.Cfg.Version)
	}

	execResult, err := rt.Exec(ctx, installCmd, opts)
	if err != nil {
		return fmt.Errorf("install failed: %w", err)
	}
	if execResult.ExitCode != 0 {
		return fmt.Errorf("install failed: %w: %s", ErrAgentInstallFailed, execResult.Stderr)
	}
	return nil
}

// InstallMCP installs MCP servers with the Codex CLI.
func (a *CodexAgent) InstallMCP(ctx context.Context, rt Runtime, mcpCfg runtime.MCPConfig) error {
	a.rememberMCPServers(ctx, rt, nil, nil)
	if len(mcpCfg.Servers) == 0 {
		return nil
	}
	if err := ensureNodeRuntime(ctx, rt, codexEngineName, ExecOptions{}); err != nil {
		return err
	}
	var defined, installed []runtime.MCPServerConfig
	for _, server := range mcpCfg.Servers {
		if server.Mode != mcpModeMocked {
			installed = append(installed, server)
			continue
		}
		if err := checkCodexCommandLineServer(server); err != nil {
			return err
		}
		defined = append(defined, server)
	}
	if err := checkCodexMCPNamesFree(ctx, rt, defined); err != nil {
		return err
	}
	if err := installMCPServers(ctx, rt, runtime.MCPConfig{Servers: installed}, buildCodexMCPInstallCmd); err != nil {
		return err
	}
	a.rememberMCPServers(ctx, rt, mcpCfg.Servers, defined)
	return nil
}

// checkCodexCommandLineServer rejects a mocked server that cannot be defined
// with -c flags on the codex exec command. Mocked servers are never installed
// with codex mcp add, which writes into the user's global Codex config and
// leaves the entry there after the run.
func checkCodexCommandLineServer(server runtime.MCPServerConfig) error {
	if !codexConfigKeyPattern.MatchString(server.Name) {
		return fmt.Errorf("mocked MCP server %q cannot be used with codex: the name must match %s", server.Name, codexConfigKeyPattern)
	}
	if server.Transport != mcpTransportStdio || server.Command == "" || len(server.Env) > 0 || len(server.Headers) > 0 {
		return fmt.Errorf("mocked MCP server %q cannot be used with codex: only a generated stdio command without env or headers is supported", server.Name)
	}
	return nil
}

// codexConfiguredMCPServer is the part of a `codex mcp list --json` entry
// skill-up reads.
type codexConfiguredMCPServer struct {
	Name string `json:"name"`
}

// checkCodexMCPNamesFree fails when the user's Codex config already has a
// server with one of these names. A server defined with -c flags is merged
// into a same-named entry rather than replacing it, so the mock would inherit
// the user's settings, or Codex would fail to load its config.
func checkCodexMCPNamesFree(ctx context.Context, rt Runtime, servers []runtime.MCPServerConfig) error {
	if len(servers) == 0 {
		return nil
	}
	result, err := rt.Exec(ctx, "codex mcp list --json", ExecOptions{})
	if err != nil {
		return fmt.Errorf("list the MCP servers in the Codex config: %w", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("list the MCP servers in the Codex config: exit %d: %s", result.ExitCode, strings.TrimSpace(result.Stderr))
	}
	var configured []codexConfiguredMCPServer
	if err := json.Unmarshal([]byte(strings.TrimSpace(result.Stdout)), &configured); err != nil {
		return fmt.Errorf("read the MCP servers in the Codex config: %w", err)
	}
	for _, server := range servers {
		if slices.ContainsFunc(configured, func(c codexConfiguredMCPServer) bool { return c.Name == server.Name }) {
			return fmt.Errorf("codex already has an MCP server named %q in its config, so skill-up cannot add its mocked server under that name; rename the mocked server, or remove the entry with `codex mcp remove %s` if an earlier skill-up run left it there", server.Name, server.Name)
		}
	}
	return nil
}

// rememberMCPServers replaces what is recorded for a runtime. An empty install
// by another adapter, such as an agent judge preparing its own config, keeps
// the case's servers; the adapter that recorded them can clear them.
func (a *CodexAgent) rememberMCPServers(ctx context.Context, rt Runtime, servers, defined []runtime.MCPServerConfig) {
	var names []string
	for _, server := range servers {
		if !codexConfigKeyPattern.MatchString(server.Name) {
			logging.WarnContextf(ctx, "CodexAgent: cannot auto-approve MCP server %q (name must match %s); Codex may reject its tool calls under --sandbox workspace-write", server.Name, codexConfigKeyPattern)
			continue
		}
		names = append(names, server.Name)
	}
	slices.Sort(names)
	names = slices.Compact(names)

	key := codexRuntimeKey(rt)
	codexMCPByRuntime.Lock()
	defer codexMCPByRuntime.Unlock()
	if len(servers) == 0 {
		if current, ok := codexMCPByRuntime.entries[key]; ok && current.owner != a {
			return
		}
		delete(codexMCPByRuntime.entries, key)
		return
	}
	codexMCPByRuntime.entries[key] = codexRuntimeMCP{owner: a, approve: names, defined: slices.Clone(defined)}
}

// ReleaseRuntime drops the MCP servers recorded for rt once its case is done.
func (a *CodexAgent) ReleaseRuntime(rt Runtime) {
	codexMCPByRuntime.Lock()
	defer codexMCPByRuntime.Unlock()
	delete(codexMCPByRuntime.entries, codexRuntimeKey(rt))
}

// mcpDefinitionFlags defines the workspace's mocked MCP servers with -c
// overrides. Codex reads them for this invocation only, so nothing is written
// to its config; a resumed turn needs the same flags again. A generated
// `node -e <script>` server has its script written into the run's artifact
// directory first, so several mocks do not lengthen the command line.
func (a *CodexAgent) mcpDefinitionFlags(ctx context.Context, rt Runtime, runArtifactDir string) (string, error) {
	servers := codexMCPForRuntime(rt).defined

	var flags strings.Builder
	for i, server := range servers {
		args := server.Args
		if len(args) == 2 && args[0] == "-e" {
			// Numbered rather than named: names that differ only in case would
			// share a file on case-insensitive disks. .cjs keeps the script
			// CommonJS even under a package.json that sets "type": "module".
			scriptPath := targetPathJoin(rt.Shell().GOOS, runArtifactDir, fmt.Sprintf("mcp-server-%d.cjs", i))
			if err := persistRuntimeArtifact(ctx, rt, scriptPath, args[1]); err != nil {
				return "", fmt.Errorf("write mocked MCP server %q script: %w", server.Name, err)
			}
			args = []string{scriptPath}
		}
		command, err := json.Marshal(server.Command)
		if err != nil {
			return "", fmt.Errorf("mcp server %q command is invalid: %w", server.Name, err)
		}
		// A JSON array of strings is also a valid TOML array of basic strings.
		argList, err := json.Marshal(append([]string{}, args...))
		if err != nil {
			return "", fmt.Errorf("mcp server %q args are invalid: %w", server.Name, err)
		}
		prefix := "mcp_servers." + server.Name
		flags.WriteString(" -c ")
		flags.WriteString(shellQuote(prefix + ".command=" + string(command)))
		flags.WriteString(" -c ")
		flags.WriteString(shellQuote(prefix + ".args=" + string(argList)))
	}
	return flags.String(), nil
}

// usesProcessSandbox reports whether codex runs under its own sandbox: on a
// runtime that does not isolate the process, unless the bypass_sandbox kwarg
// overrides it (for hosts without Landlock support, such as some CI
// containers). Every turn of a session uses the same choice.
func (a *CodexAgent) usesProcessSandbox(rt Runtime) bool {
	return rt.RequiresProcessSandbox() && !EngineKwargBool(a.Cfg.Kwargs, KwargBypassSandbox)
}

// mcpApprovalFlags approves tool calls to the MCP servers skill-up installed.
// codex exec runs with approval policy "never", so under --sandbox
// workspace-write Codex rejects every MCP call that needs approval. Only these
// servers are approved, not other servers in the user's Codex config.
func (a *CodexAgent) mcpApprovalFlags(rt Runtime) string {
	names := codexMCPForRuntime(rt).approve

	var flags strings.Builder
	for _, name := range names {
		flags.WriteString(" -c ")
		flags.WriteString(shellQuote("mcp_servers." + name + `.default_tools_approval_mode="approve"`))
	}
	return flags.String()
}

func buildCodexMCPInstallCmd(server runtime.MCPServerConfig) (string, error) {
	var cmd strings.Builder
	cmd.WriteString("codex mcp remove ")
	cmd.WriteString(shellQuote(server.Name))
	cmd.WriteString(" >/dev/null 2>&1 || true\n")
	cmd.WriteString("codex mcp add ")
	cmd.WriteString(shellQuote(server.Name))
	switch server.Transport {
	case mcpTransportStdio:
		if server.Command == "" {
			return "", fmt.Errorf("mcp server %q stdio transport requires command", server.Name)
		}
		for _, key := range sortedMapKeys(server.Env) {
			envArg, err := shellEnvAssignment(key)
			if err != nil {
				return "", fmt.Errorf("mcp server %q env %q is invalid: %w", server.Name, key, err)
			}
			cmd.WriteString(" --env ")
			cmd.WriteString(envArg)
		}
		cmd.WriteString(" -- ")
		cmd.WriteString(shellQuote(server.Command))
		for _, arg := range server.Args {
			cmd.WriteByte(' ')
			cmd.WriteString(shellQuote(arg))
		}
	case "", mcpTransportHTTP:
		if server.Endpoint == "" {
			return "", fmt.Errorf("mcp server %q http transport requires endpoint", server.Name)
		}
		if len(server.Headers) > 0 {
			return buildCodexMCPRemoteInstallCmd(server)
		}
		endpoint, err := shellExpandedValue(server.Endpoint)
		if err != nil {
			return "", fmt.Errorf("mcp server %q endpoint is invalid: %w", server.Name, err)
		}
		cmd.WriteString(" --url ")
		cmd.WriteString(endpoint)
	default:
		return "", fmt.Errorf("mcp server %q transport %q is not supported by codex", server.Name, server.Transport)
	}
	return cmd.String(), nil
}

func buildCodexMCPRemoteInstallCmd(server runtime.MCPServerConfig) (string, error) {
	bridgeScript, err := buildCodexMCPRemoteBridgeScript(server)
	if err != nil {
		return "", err
	}
	var cmd strings.Builder
	cmd.WriteString("codex mcp remove ")
	cmd.WriteString(shellQuote(server.Name))
	cmd.WriteString(" >/dev/null 2>&1 || true\n")
	cmd.WriteString("codex mcp add ")
	cmd.WriteString(shellQuote(server.Name))
	for _, envName := range sortedUniqueMapValues(server.HeaderEnv) {
		if !shellEnvNamePattern.MatchString(envName) {
			return "", fmt.Errorf("mcp server %q header environment variable %q is invalid", server.Name, envName)
		}
		if _, ok := server.Env[envName]; ok {
			envArg, err := shellEnvAssignment(envName)
			if err != nil {
				return "", fmt.Errorf("mcp server %q header environment variable %q is invalid: %w", server.Name, envName, err)
			}
			cmd.WriteString(" --env ")
			cmd.WriteString(envArg)
		}
	}
	cmd.WriteString(" -- 'sh' '-c' ")
	cmd.WriteString(shellQuote(bridgeScript))
	cmd.WriteString(" 'mcp-remote' ")
	endpoint, err := shellExpandedValue(server.Endpoint)
	if err != nil {
		return "", fmt.Errorf("mcp server %q endpoint is invalid: %w", server.Name, err)
	}
	cmd.WriteString(endpoint)
	return cmd.String(), nil
}

func buildCodexMCPRemoteBridgeScript(server runtime.MCPServerConfig) (string, error) {
	var script strings.Builder
	script.WriteString("exec npx mcp-remote \"$1\"")
	for _, key := range sortedMapKeys(server.Headers) {
		if envName := server.HeaderEnv[key]; envName != "" {
			if !shellEnvNamePattern.MatchString(envName) {
				return "", fmt.Errorf("mcp server %q header %q environment variable %q is invalid", server.Name, key, envName)
			}
			script.WriteString(" --header ")
			header, err := shellExpandedValue(key + ":" + server.Headers[key])
			if err != nil {
				return "", fmt.Errorf("mcp server %q header %q is invalid: %w", server.Name, key, err)
			}
			script.WriteString(header)
			continue
		}
		header, err := shellExpandedValue(key + ":" + server.Headers[key])
		if err != nil {
			return "", fmt.Errorf("mcp server %q header %q is invalid: %w", server.Name, key, err)
		}
		script.WriteString(" --header ")
		script.WriteString(header)
	}
	script.WriteString(" 2>/dev/null")
	return script.String(), nil
}

func defaultCodexInstallCmdForVersion(configuredVersion string) string {
	version := strings.TrimSpace(configuredVersion)
	if version == "" {
		version = codexDefaultVersion
	}
	lines := []string{
		"set -e",
		installedVersionGuard("codex", version),
	}
	lines = append(lines, nodeBootstrapLines(agentNodeDefaultVersion)...)
	lines = append(lines, "npm install -g --include=optional "+shellQuote(versionedPackage("@openai/codex", version)))
	return strings.Join(lines, "\n")
}

// CheckCredentials checks if OPENAI_API_KEY is set.
// Codex can also rely on local login state, so missing env var is informational only.
func (a *CodexAgent) CheckCredentials(ctx context.Context) error {
	if err := a.checkWireAPI(); err != nil {
		return err
	}
	a.logCredentialStatus(
		ctx,
		credential.EnvOpenAIAPIKey,
		credential.EnvOpenAIBaseURL,
		"OPENAI_API_KEY not set, codex will rely on existing login state if available",
	)
	return nil
}

// RunTurn implements SessionResumer for multi-turn conversation support.
// First turn (sessionID=="") delegates to Run; subsequent turns use
// `codex exec resume <sessionID>` to continue the existing session.
func (a *CodexAgent) RunTurn(ctx context.Context, rt Runtime, opts ExecOptions, message transcript.Message, sessionID string) (finalResult *SessionResult, finalErr error) {
	defer a.finishSession(&finalResult, &finalErr)
	if sessionID == "" {
		// First turn — delegate to Run which creates a new session.
		return a.Run(ctx, rt, opts, []transcript.Message{message})
	}
	if err := errors.Join(a.checkWireAPI(), requireBashTargetShell(rt)); err != nil {
		return nil, fmt.Errorf("%s: %w", a.Name(), err)
	}
	start := time.Now()

	instruction := message.Content
	envVars := a.credentialEnvVars(credential.EnvOpenAIAPIKey, credential.EnvOpenAIBaseURL)
	opts = a.mergeExecOptionsEnv(ctx, opts, envVars, a.buildAgentObservabilityAttrs(map[string]string{
		"codex.session_id": sessionID,
	}))
	ctx = observability.ContextWithConfiguredAgentSpanAttributes(ctx, opts.Env)

	if err := prepareCodexRuntime(ctx, rt, opts); err != nil {
		return &SessionResult{
			Engine:     a.Name(),
			SessionID:  sessionID,
			ExitCode:   1,
			DurationMs: time.Since(start).Milliseconds(),
			Artifacts:  &SessionArtifacts{},
		}, err
	}
	runArtifactDir, lastMessagePath, stdoutPath, err := prepareCodexRunArtifacts(ctx, rt)
	if err != nil {
		return nil, err
	}
	mcpFlags, err := a.mcpDefinitionFlags(ctx, rt, runArtifactDir)
	if err != nil {
		cleanupCodexRunArtifacts(ctx, rt, runArtifactDir)
		return nil, err
	}
	sandboxFlag, approvalFlags := codexBypassSandbox, ""
	if a.usesProcessSandbox(rt) {
		sandboxFlag, approvalFlags = codexProcessSandbox, a.mcpApprovalFlags(rt)
	}
	resumeCmd, promptDelivery, err := deliverPrompt(ctx, rt, opts, instruction, codexResumePromptBuilder(func(prompt string) string {
		return buildCodexResumeCmdWithLastMessage(sessionID, prompt, a.appliedModelName(ctx), a.runProviderConfig(ctx), lastMessagePath, sandboxFlag, approvalFlags+mcpFlags)
	}))
	if err != nil {
		cleanupCodexRunArtifacts(ctx, rt, runArtifactDir)
		return &SessionResult{
			Engine: a.Name(), SessionID: sessionID, ExitCode: 1,
			DurationMs: time.Since(start).Milliseconds(), Artifacts: &SessionArtifacts{},
		}, err
	}
	cmd := resumeCmd + " >" + shellQuote(stdoutPath)

	result, err := rt.Exec(ctx, cmd, opts)
	sessionResult, parseErr := a.buildSessionResult(ctx, rt, opts, instruction, start, result, runArtifactDir, lastMessagePath, stdoutPath)
	if sessionResult != nil {
		sessionResult.recordPromptDelivery(promptDelivery)
		sessionResult.SessionID = sessionID
	}
	if err != nil {
		if sessionResult == nil {
			sessionResult = &SessionResult{
				Engine:     a.Name(),
				SessionID:  sessionID,
				ExitCode:   1,
				DurationMs: time.Since(start).Milliseconds(),
				Stderr:     result.Stderr,
				Artifacts:  &SessionArtifacts{},
			}
		}
		return sessionResult, errors.Join(fmt.Errorf("codex resume failed: %w", err), parseErr)
	}

	if result.ExitCode != 0 {
		return sessionResult, errors.Join(fmt.Errorf("codex resume failed (exit %d): %s", result.ExitCode, result.Stderr), parseErr)
	}
	if parseErr != nil {
		return sessionResult, fmt.Errorf("codex output parsing failed: %w", parseErr)
	}

	return sessionResult, nil
}

// Run executes codex in non-interactive JSON mode and converts events into a transcript.
//
//nolint:dupl
func (a *CodexAgent) Run(ctx context.Context, rt Runtime, opts ExecOptions, messages []transcript.Message) (finalResult *SessionResult, finalErr error) {
	defer a.finishSession(&finalResult, &finalErr)
	if err := errors.Join(a.checkWireAPI(), requireBashTargetShell(rt)); err != nil {
		return nil, fmt.Errorf("%s: %w", a.Name(), err)
	}
	start := time.Now()

	instruction := BuildInstructionFromMessages(messages)
	sandboxFlag := codexBypassSandbox
	if a.usesProcessSandbox(rt) {
		sandboxFlag = codexProcessSandbox + a.mcpApprovalFlags(rt)
	}
	envVars := a.credentialEnvVars(credential.EnvOpenAIAPIKey, credential.EnvOpenAIBaseURL)
	opts = a.mergeExecOptionsEnv(ctx, opts, envVars, a.buildAgentObservabilityAttrs(nil))
	ctx = observability.ContextWithConfiguredAgentSpanAttributes(ctx, opts.Env)

	if err := prepareCodexRuntime(ctx, rt, opts); err != nil {
		return &SessionResult{
			Engine:     a.Name(),
			ExitCode:   1,
			DurationMs: time.Since(start).Milliseconds(),
			Artifacts:  &SessionArtifacts{},
		}, err
	}
	runArtifactDir, lastMessagePath, stdoutPath, err := prepareCodexRunArtifacts(ctx, rt)
	if err != nil {
		return nil, err
	}
	mcpFlags, err := a.mcpDefinitionFlags(ctx, rt, runArtifactDir)
	if err != nil {
		cleanupCodexRunArtifacts(ctx, rt, runArtifactDir)
		return nil, err
	}
	sandboxFlag += mcpFlags
	runCmd, promptDelivery, err := deliverPrompt(ctx, rt, opts, instruction, promptCommandBuilder{
		Inline: func(prompt string) string {
			return buildCodexRunCmdWithLastMessage(prompt, a.appliedModelName(ctx), a.runProviderConfig(ctx), sandboxFlag, lastMessagePath)
		},
		StdinFile: func(path string) string {
			return buildCodexRunStdinCmdWithLastMessage(path, a.appliedModelName(ctx), a.runProviderConfig(ctx), sandboxFlag, lastMessagePath)
		},
	})
	if err != nil {
		cleanupCodexRunArtifacts(ctx, rt, runArtifactDir)
		return &SessionResult{
			Engine:     a.Name(),
			ExitCode:   1,
			DurationMs: time.Since(start).Milliseconds(),
			Artifacts:  &SessionArtifacts{},
		}, err
	}
	cmd := runCmd + " >" + shellQuote(stdoutPath)

	result, err := rt.Exec(ctx, cmd, opts)
	sessionResult, parseErr := a.buildSessionResult(ctx, rt, opts, instruction, start, result, runArtifactDir, lastMessagePath, stdoutPath)
	if sessionResult != nil {
		sessionResult.recordPromptDelivery(promptDelivery)
	}
	if err != nil {
		if sessionResult == nil {
			sessionResult = &SessionResult{
				Engine:     a.Name(),
				ExitCode:   1,
				DurationMs: time.Since(start).Milliseconds(),
				Stderr:     result.Stderr,
				Artifacts:  &SessionArtifacts{},
			}
		}
		return sessionResult, errors.Join(fmt.Errorf("codex run failed: %w", err), parseErr)
	}

	if result.ExitCode != 0 {
		return sessionResult, errors.Join(fmt.Errorf("codex run failed (exit %d): %s", result.ExitCode, result.Stderr), parseErr)
	}
	if parseErr != nil {
		return sessionResult, fmt.Errorf("codex output parsing failed: %w", parseErr)
	}

	return sessionResult, nil
}

func (a *CodexAgent) appliedModelName(_ context.Context) string {
	model := strings.TrimSpace(a.Cfg.ModelName)
	if codexCustomProviderUnavailableReason(a.Cfg.ModelProvider, a.Cfg.BaseURL) != "" {
		return ""
	}
	return model
}

type codexProviderConfig struct {
	Name    string
	Label   string
	BaseURL string
	EnvKey  string
	WireAPI string
}

func (a *CodexAgent) wireAPI() string {
	if value := a.Cfg.Kwargs[KwargWireAPI]; value != "" {
		return value
	}
	return codexCustomWireAPI
}

func (a *CodexAgent) checkWireAPI() error {
	if value := a.wireAPI(); value != "chat" && value != "responses" {
		return fmt.Errorf("codex engine kwarg wire_api must be chat or responses, got %q", value)
	}
	return nil
}

func (a *CodexAgent) runProviderConfig(ctx context.Context) codexProviderConfig {
	// Empty provider + non-empty BaseURL is the same situation as
	// provider="openai" + non-empty BaseURL: the caller pointed codex at a
	// non-default endpoint without naming a distinct provider. Both cases
	// must synthesise the "skill-up-openai" override so codex emits a full
	// `model_providers.skill-up-openai.{base_url,env_key,wire_api}` config —
	// the legacy single `-c openai_base_url=...` fallback below is silently
	// ignored by codex (it keeps using its bundled api.openai.com endpoint
	// with wire_api="responses"), which makes any /chat/completions-only
	// upstream (idealab, dashscope OpenAI-compat, …) return 400 from
	// `codex_api::endpoint::responses`. wire_api="chat" forces codex onto
	// /chat/completions instead. Keep that default for the pinned 0.80.0 CLI;
	// newer CLIs require wire_api=responses and a Responses-capable endpoint.
	//
	// We can't reuse the literal "openai" name because codex ships a
	// built-in provider config under that key and merging the override
	// onto it is unreliable across codex versions. A unique key forces
	// codex to construct a brand-new provider definition from the -c
	// flags alone.
	if a.Cfg.ModelProvider == "" || a.Cfg.ModelProvider == agentProviderOpenAI {
		if a.Cfg.BaseURL == "" {
			return codexProviderConfig{}
		}
		return codexProviderConfig{
			Name:    codexOpenAIOverrideProvider,
			Label:   codexOpenAIOverrideProvider,
			BaseURL: a.Cfg.BaseURL,
			EnvKey:  credential.EnvOpenAIAPIKey,
			WireAPI: a.wireAPI(),
		}
	}
	if reason := codexCustomProviderUnavailableReason(a.Cfg.ModelProvider, a.Cfg.BaseURL); reason != "" {
		logging.DebugContextf(ctx, "codex provider config omitted for provider %q: %s", a.Cfg.ModelProvider, reason)
		return codexProviderConfig{}
	}
	return codexProviderConfig{
		Name:    a.Cfg.ModelProvider,
		Label:   a.Cfg.ModelProvider,
		BaseURL: a.Cfg.BaseURL,
		EnvKey:  credential.EnvOpenAIAPIKey,
		WireAPI: a.wireAPI(),
	}
}

func (a *CodexAgent) buildSessionResult(
	ctx context.Context, rt Runtime, opts ExecOptions,
	instruction string, start time.Time, result ExecResult,
	runArtifactDir, lastMessagePath, stdoutPath string,
) (*SessionResult, error) {
	defer cleanupCodexRunArtifacts(ctx, rt, runArtifactDir)

	limits := a.jsonlLimits(ctx)
	generatedFiles := []string{}
	streamParsed := codexOutputParseResult{}
	artifactPath, stdoutCleanup, streamParseErr := downloadCodexJSONL(
		ctx, rt, opts.ArtifactDir, stdoutPath, "Codex stdout", limits.outputBytes,
	)
	if streamParseErr == nil {
		streamParsed = parseCodexOutputFile(ctx, artifactPath, limits.recordBytes)
		streamParseErr = streamParsed.err
		registeredPath, persistErr := persistCodexStdoutArtifact(ctx, rt, opts.ArtifactDir, artifactPath, limits.outputBytes)
		streamParseErr = errors.Join(streamParseErr, persistErr)
		if registeredPath != "" {
			generatedFiles = append(generatedFiles, registeredPath)
		}
	}
	defer stdoutCleanup()
	trans, finalMsg := streamParsed.transcript, streamParsed.finalMsg
	inputTokens, outputTokens := streamParsed.inputTokens, streamParsed.outputTokens
	usage := streamParsed.usage

	var cleanupSession func()
	var sessionParseErr error
	lookupCtx, lookupCancel := sessionCleanupContext(ctx)
	sessionPath := findCodexSessionPath(lookupCtx, rt, streamParsed.threadID)
	if sessionPath != "" {
		sessionParseErr = checkCodexRemoteJSONLSize(lookupCtx, rt, sessionPath, "Codex session", limits.outputBytes)
	}
	lookupCancel()
	if sessionParseErr == nil {
		transferCtx, transferCancel := codexArtifactTransferContext(ctx, limits.outputBytes)
		generatedFiles, cleanupSession = withDownloadedSession(
			transferCtx, rt, opts.ArtifactDir, sessionPath, generatedFiles,
			func(artifactPath string) {
				sessionParsed := parseCodexSessionFileWithLimit(artifactPath, limits.recordBytes)
				sessionParseErr = sessionParsed.err
				if len(sessionParsed.transcript) > len(streamParsed.transcript) &&
					(sessionParsed.finalMsg != "" || result.ExitCode != 0 || finalMsg == "") {
					trans, finalMsg = sessionParsed.transcript, sessionParsed.finalMsg
					inputTokens = sessionParsed.inputTokens
					outputTokens = sessionParsed.outputTokens
					usage = tokenusage.Max(usage, sessionParsed.usage)
				}
			},
		)
		transferCancel()
	}
	if cleanupSession == nil {
		cleanupSession = func() {}
	}
	defer cleanupSession()

	trans, finalMsg, generatedFiles, lastMsgCleanup := finalizeCodexTranscript(
		ctx, rt, opts.ArtifactDir, lastMessagePath, instruction, trans, finalMsg, generatedFiles,
	)
	defer lastMsgCleanup()

	return &SessionResult{
		Engine:       a.Name(),
		SessionID:    streamParsed.threadID,
		ExitCode:     result.ExitCode,
		DurationMs:   time.Since(start).Milliseconds(),
		Turns:        codexTurns(trans),
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
		Usage:        usage,
		FinalMessage: finalMsg,
		Stderr:       result.Stderr,
		Transcript:   trans,
		Artifacts: &SessionArtifacts{
			GeneratedFiles: generatedFiles,
		},
	}, errors.Join(streamParseErr, sessionParseErr)
}

func finalizeCodexTranscript(
	ctx context.Context,
	rt Runtime,
	artifactDir, lastMessagePath, instruction string,
	trans transcript.Transcript,
	finalMsg string,
	generatedFiles []string,
) (transcript.Transcript, string, []string, func()) {
	if trans == nil && instruction != "" {
		trans = transcript.Transcript{{Role: transcript.RoleUser, Content: instruction, Turn: 1}}
	}
	if finalMsg == "" {
		finalMsg = trans.FinalAssistantMessage()
	}
	lastMessageCtx, lastMessageCancel := sessionCleanupContext(ctx)
	defer lastMessageCancel()
	finalMsg, trans, generatedFiles, cleanup := resolveCodexLastMessage(
		lastMessageCtx, rt, artifactDir, lastMessagePath, finalMsg, trans, generatedFiles,
	)
	return trans, finalMsg, generatedFiles, cleanup
}

func persistCodexStdoutArtifact(ctx context.Context, rt Runtime, artifactDir, artifactPath string, maxOutputBytes int64) (string, error) {
	if artifactDir != "" {
		return artifactPath, nil
	}
	registeredPath := filepath.Join(rt.Workspace(), ".skill-up", codexStdoutArtifactPath)
	transferCtx, transferCancel := codexArtifactTransferContext(ctx, maxOutputBytes)
	defer transferCancel()
	if err := rt.UploadFile(transferCtx, artifactPath, registeredPath); err != nil {
		return "", fmt.Errorf("persist Codex stdout artifact: %w", err)
	}
	return registeredPath, nil
}

func downloadCodexJSONL(
	ctx context.Context,
	rt Runtime,
	artifactDir, remotePath, source string,
	maxOutputBytes int64,
) (artifactPath string, cleanup func(), err error) {
	cleanup = func() {}
	measureCtx, measureCancel := sessionCleanupContext(ctx)
	err = checkCodexRemoteJSONLSize(measureCtx, rt, remotePath, source, maxOutputBytes)
	measureCancel()
	if err != nil {
		return "", cleanup, err
	}
	transferCtx, transferCancel := codexArtifactTransferContext(ctx, maxOutputBytes)
	defer transferCancel()
	artifactPath, _, cleanup, ok := downloadSessionArtifact(transferCtx, rt, artifactDir, remotePath)
	if !ok {
		return "", cleanup, fmt.Errorf("download %s JSONL artifact %s", source, remotePath)
	}
	return artifactPath, cleanup, nil
}

func prepareCodexRuntime(ctx context.Context, rt Runtime, opts ExecOptions) error {
	if err := ensureNodeRuntime(ctx, rt, codexEngineName, opts); err != nil {
		return err
	}
	return initializeIsolatedCodexAuth(ctx, rt, opts)
}

func prepareCodexRunArtifacts(ctx context.Context, rt Runtime) (dir, lastMessagePath, stdoutPath string, err error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", "", "", fmt.Errorf("create Codex run artifact directory name: %w", err)
	}
	dirName := codexRunArtifactPrefix + hex.EncodeToString(suffix[:])
	if rt.Shell().GOOS == platform.GOOSWindows {
		dir = filepath.Join(filepath.Dir(rt.Workspace()), dirName)
	} else {
		dir = path.Join("/tmp", dirName)
	}
	result, execErr := rt.Exec(ctx, "mkdir -p "+shellQuote(dir), ExecOptions{})
	if execErr != nil {
		return "", "", "", fmt.Errorf("create Codex run artifact directory: %w", execErr)
	}
	if result.ExitCode != 0 {
		return "", "", "", fmt.Errorf("create Codex run artifact directory: exit %d: %s", result.ExitCode, strings.TrimSpace(result.Stderr))
	}
	return dir, targetPathJoin(rt.Shell().GOOS, dir, "last-message.txt"), targetPathJoin(rt.Shell().GOOS, dir, codexStdoutArtifactPath), nil
}

func cleanupCodexRunArtifacts(ctx context.Context, rt Runtime, dir string) {
	if !validCodexRunArtifactDir(rt.Shell().GOOS, dir) {
		return
	}
	cleanupCtx, cleanupCancel := sessionCleanupContext(ctx)
	defer cleanupCancel()
	if result, err := rt.Exec(cleanupCtx, "rm -rf -- "+shellQuote(dir), ExecOptions{}); err != nil || result.ExitCode != 0 {
		logging.WarnContextf(cleanupCtx, "CodexAgent: failed to remove run artifact directory %s: err=%v exit_code=%d", dir, err, result.ExitCode)
	}
}

func targetPathJoin(goos, dir, name string) string {
	if goos == platform.GOOSWindows {
		return filepath.Join(dir, name)
	}
	return path.Join(dir, name)
}

func validCodexRunArtifactDir(goos, dir string) bool {
	if goos == platform.GOOSWindows {
		dir = filepath.Clean(dir)
		return filepath.IsAbs(dir) && strings.HasPrefix(filepath.Base(dir), codexRunArtifactPrefix)
	}
	dir = path.Clean(dir)
	return path.IsAbs(dir) && strings.HasPrefix(path.Base(dir), codexRunArtifactPrefix)
}

func codexArtifactTransferContext(ctx context.Context, maxOutputBytes int64) (context.Context, context.CancelFunc) {
	const (
		minimumTimeout = 2 * time.Minute
		maximumTimeout = 30 * time.Minute
	)
	megabytes := maxOutputBytes/(1<<20) + 1
	maximumSeconds := int64((maximumTimeout - sessionCleanupTimeout) / time.Second)
	if megabytes > maximumSeconds {
		megabytes = maximumSeconds
	}
	timeout := sessionCleanupTimeout + time.Duration(megabytes)*time.Second
	timeout = max(timeout, minimumTimeout)
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

func checkCodexRemoteJSONLSize(ctx context.Context, rt Runtime, remotePath, source string, maxOutputBytes int64) error {
	if maxOutputBytes <= 0 {
		return fmt.Errorf("%s JSONL output limit must be positive", source)
	}
	script := "wc -c <" + shellQuote(remotePath)
	result, err := rt.Exec(ctx, script, ExecOptions{})
	if err != nil {
		return fmt.Errorf("measure %s JSONL artifact %s: %w", source, remotePath, err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("measure %s JSONL artifact %s: exit %d: %s", source, remotePath, result.ExitCode, strings.TrimSpace(result.Stderr))
	}
	size, err := strconv.ParseInt(strings.TrimSpace(result.Stdout), 10, 64)
	if err != nil || size < 0 {
		return fmt.Errorf("measure %s JSONL artifact %s: invalid byte count %q", source, remotePath, strings.TrimSpace(result.Stdout))
	}
	if size > maxOutputBytes {
		return fmt.Errorf("%s JSONL output is %d bytes, exceeding maximum size of %d bytes", source, size, maxOutputBytes)
	}
	return nil
}

func resolveCodexLastMessage(ctx context.Context, rt Runtime, artifactDir, lastMessagePath, finalMsg string, trans transcript.Transcript, generatedFiles []string) (string, transcript.Transcript, []string, func()) {
	if lastMessagePath == "" {
		return finalMsg, trans, generatedFiles, func() {}
	}
	artifactPath, _, cleanup, ok := downloadSessionArtifact(ctx, rt, artifactDir, lastMessagePath)
	if !ok {
		return finalMsg, trans, generatedFiles, func() {}
	}
	registeredPath := artifactPath
	if artifactDir == "" {
		registeredPath = filepath.Join(rt.Workspace(), ".skill-up", "codex-last-message.txt")
		if err := rt.UploadFile(ctx, artifactPath, registeredPath); err != nil {
			logging.WarnContextf(ctx, "CodexAgent: failed to persist last-message artifact: %v", err)
			registeredPath = ""
		}
	}
	if registeredPath != "" {
		generatedFiles = append(generatedFiles, registeredPath)
	}
	if data, err := os.ReadFile(artifactPath); err == nil {
		lastMsg := strings.TrimSpace(string(data))
		if lastMsg != "" && lastMsg != finalMsg {
			finalMsg = lastMsg
			trans = append(trans, transcript.Message{
				Role:    transcript.RoleAssistant,
				Content: lastMsg,
				Turn:    max(codexTurns(trans), 1),
			})
		}
	}
	return finalMsg, trans, generatedFiles, cleanup
}

func buildCodexRunCmd(instruction, model string, provider codexProviderConfig, sandboxFlag string) string {
	return buildCodexRunCmdWithLastMessage(instruction, model, provider, sandboxFlag, "")
}

func buildCodexRunCmdWithLastMessage(instruction, model string, provider codexProviderConfig, sandboxFlag, lastMessagePath string) string {
	cmd := "codex exec --json --skip-git-repo-check"
	if sandboxFlag != "" {
		cmd += " " + sandboxFlag
	}
	cmd += codexProviderFlags(provider)
	if model != "" {
		cmd += " -m " + shellQuote(model)
	}
	if lastMessagePath != "" {
		cmd += " --output-last-message " + shellQuote(lastMessagePath)
	}
	cmd += " " + shellQuote(instruction)

	return cmd
}

func buildCodexRunStdinCmdWithLastMessage(promptPath, model string, provider codexProviderConfig, sandboxFlag, lastMessagePath string) string {
	cmd := "cat " + shellQuote(promptPath) + " | codex exec --json --skip-git-repo-check"
	if sandboxFlag != "" {
		cmd += " " + sandboxFlag
	}
	cmd += codexProviderFlags(provider)
	if model != "" {
		cmd += " -m " + shellQuote(model)
	}
	if lastMessagePath != "" {
		cmd += " --output-last-message " + shellQuote(lastMessagePath)
	}
	return cmd
}

// buildCodexResumeCmdWithLastMessage constructs a codex CLI command that resumes
// an existing session identified by sessionID and sends a new user message.
// sandboxFlag is the turn's sandbox choice, the same one the first turn uses.
// resumeFlags carries -c overrides, which resume accepts after the subcommand.
func buildCodexResumeCmdWithLastMessage(sessionID, instruction, model string, provider codexProviderConfig, lastMessagePath, sandboxFlag, resumeFlags string) string {
	// In 0.80.0 --output-last-message and --sandbox are exec-only options,
	// not global ones, so they must come before the resume subcommand.
	cmd := "codex exec"
	if lastMessagePath != "" {
		cmd += " --output-last-message " + shellQuote(lastMessagePath)
	}
	cmd += " " + sandboxFlag
	cmd += " resume --json --skip-git-repo-check" + resumeFlags
	cmd += codexProviderFlags(provider)
	if model != "" {
		cmd += " -m " + shellQuote(model)
	}
	cmd += " " + shellQuote(sessionID)
	cmd += " " + shellQuote(instruction)

	return cmd
}

// codexResumePromptBuilder pipes a prompt file into the resume command.
// The "-" prompt argument makes codex exec resume read the prompt from stdin.
func codexResumePromptBuilder(build func(prompt string) string) promptCommandBuilder {
	return promptCommandBuilder{
		Inline: build,
		StdinFile: func(path string) string {
			return "cat " + shellQuote(path) + " | " + build("-")
		},
	}
}

func codexProviderFlags(provider codexProviderConfig) string {
	if provider.Name == "" {
		return ""
	}
	flags := " -c " + shellQuote("model_provider="+strconv.Quote(provider.Name))
	if provider.Label != "" {
		flags += " -c " + shellQuote("model_providers."+provider.Name+".name="+strconv.Quote(provider.Label))
	}
	if provider.BaseURL != "" {
		flags += " -c " + shellQuote("model_providers."+provider.Name+".base_url="+strconv.Quote(provider.BaseURL))
	}
	if provider.EnvKey != "" {
		flags += " -c " + shellQuote("model_providers."+provider.Name+".env_key="+strconv.Quote(provider.EnvKey))
	}
	if provider.WireAPI != "" {
		flags += " -c " + shellQuote("model_providers."+provider.Name+".wire_api="+strconv.Quote(provider.WireAPI))
	}
	return flags
}

func codexCustomProviderUnavailableReason(provider, baseURL string) string {
	if provider == "" || provider == agentProviderOpenAI {
		return ""
	}
	if baseURL == "" {
		return "requires base_url"
	}
	if !isCodexProviderName(provider) {
		return "must contain only letters, digits, underscores, or hyphens"
	}
	return ""
}

func isCodexProviderName(provider string) bool {
	for _, r := range provider {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return provider != ""
}

type codexEvent struct {
	Type     string      `json:"type"`
	ThreadID string      `json:"thread_id,omitempty"`
	Item     *codexItem  `json:"item,omitempty"`
	Usage    *codexUsage `json:"usage,omitempty"`
}

type codexItem struct {
	ID               string         `json:"id"`
	Type             string         `json:"type"`
	Text             string         `json:"text,omitempty"`
	Command          string         `json:"command,omitempty"`
	Server           string         `json:"server,omitempty"`
	Tool             string         `json:"tool,omitempty"`
	Arguments        map[string]any `json:"arguments,omitempty"`
	Result           any            `json:"result,omitempty"`
	AggregatedOutput string         `json:"aggregated_output,omitempty"`
	ExitCode         *int           `json:"exit_code,omitempty"`
	Status           string         `json:"status,omitempty"`
	Error            *codexItemErr  `json:"error,omitempty"`
}

type codexItemErr struct {
	Message string `json:"message,omitempty"`
}

type codexUsage struct {
	InputTokens       *int `json:"input_tokens"`
	OutputTokens      *int `json:"output_tokens"`
	CachedInputTokens *int `json:"cached_input_tokens"`
}

type codexCommandState struct {
	command string
	turn    int
}

type codexParseState struct {
	currentTurn       int
	threadID          string
	finalMsg          string
	messages          transcript.Transcript
	inputTokens       int
	outputTokens      int
	usage             *tokenusage.Counts
	commandExecutions map[string]codexCommandState
	mcpToolCalls      map[string]int
}

type codexOutputParseResult struct {
	transcript   transcript.Transcript
	threadID     string
	finalMsg     string
	inputTokens  int
	outputTokens int
	usage        *tokenusage.Counts
	err          error
}

func parseCodexOutput(ctx context.Context, output string) codexOutputParseResult {
	return parseCodexOutputWithLimit(ctx, strings.NewReader(output), defaultJSONLRecordBytes)
}

func parseCodexOutputFile(ctx context.Context, outputPath string, maxRecordBytes int) codexOutputParseResult {
	file, err := os.Open(outputPath)
	if err != nil {
		return codexOutputParseResult{err: fmt.Errorf("open Codex stdout JSONL: %w", err)}
	}
	defer file.Close() //nolint:errcheck
	return parseCodexOutputWithLimit(ctx, file, maxRecordBytes)
}

func parseCodexOutputWithLimit(ctx context.Context, reader io.Reader, maxRecordBytes int) codexOutputParseResult {
	state := codexParseState{
		commandExecutions: make(map[string]codexCommandState),
		mcpToolCalls:      make(map[string]int),
	}

	err := readJSONLRecords(reader, "Codex stdout", maxRecordBytes, func(rawLine []byte) {
		line := strings.TrimSpace(string(rawLine))
		if line == "" || !strings.HasPrefix(line, "{") {
			return
		}

		applyCodexEventsFromLine(ctx, &state, line)
	})

	return codexOutputParseResult{
		transcript:   state.messages,
		threadID:     state.threadID,
		finalMsg:     state.finalMsg,
		inputTokens:  state.inputTokens,
		outputTokens: state.outputTokens,
		usage:        state.usage,
		err:          err,
	}
}

func readJSONLRecords(reader io.Reader, source string, maxRecordBytes int, apply func([]byte)) error {
	if maxRecordBytes <= 0 {
		return fmt.Errorf("%s JSONL record limit must be positive", source)
	}

	buffered := bufio.NewReader(reader)
	record := make([]byte, 0, min(maxRecordBytes, bufio.MaxScanTokenSize))
	recordNumber := 1
	for {
		fragment, err := buffered.ReadSlice('\n')
		hasNewline := len(fragment) > 0 && fragment[len(fragment)-1] == '\n'
		payload := fragment
		if hasNewline {
			payload = fragment[:len(fragment)-1]
		}
		if len(record) > maxRecordBytes-len(payload) {
			return fmt.Errorf("%s JSONL record %d exceeds maximum size of %d bytes", source, recordNumber, maxRecordBytes)
		}
		record = append(record, payload...)

		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == nil:
			apply(record)
			record = record[:0]
			recordNumber++
		case errors.Is(err, io.EOF):
			if len(record) > 0 {
				apply(record)
			}
			return nil
		default:
			return fmt.Errorf("read %s JSONL record %d: %w", source, recordNumber, err)
		}
	}
}

func applyCodexEventsFromLine(ctx context.Context, state *codexParseState, line string) {
	decoder := json.NewDecoder(strings.NewReader(line))
	for {
		var event codexEvent
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			logging.WarnContextf(ctx, "CodexAgent: failed to decode JSON event stream line; remaining events on the line are skipped: %v", err)
			return
		}
		applyCodexEvent(state, event)
	}
}

func applyCodexEvent(state *codexParseState, event codexEvent) {
	switch event.Type {
	case "thread.started":
		state.threadID = event.ThreadID
	case "turn.started":
		state.currentTurn++
	case "turn.completed":
		if event.Usage == nil {
			return
		}
		state.inputTokens = max(state.inputTokens, codexUsageInputTotal(*event.Usage))
		state.outputTokens = max(state.outputTokens, codexUsageOutputTotal(*event.Usage))
		if counts := event.Usage.counts(); counts != nil {
			state.usage = tokenusage.Max(state.usage, counts)
		}
	case "item.started":
		applyCodexItemStarted(state, event)
	case "item.completed":
		applyCodexItemCompleted(state, event)
	}
}

func applyCodexItemStarted(state *codexParseState, event codexEvent) {
	if event.Item == nil {
		return
	}
	turn := max(state.currentTurn, 1)
	switch event.Item.Type {
	case "command_execution":
		state.commandExecutions[event.Item.ID] = codexCommandState{
			command: event.Item.Command,
			turn:    turn,
		}
		state.messages = append(state.messages, transcript.Message{
			Role: transcript.RoleToolCall,
			ToolCall: &transcript.ToolCallInfo{
				ID:   event.Item.ID,
				Name: "command_execution",
				Arguments: map[string]any{
					"command": event.Item.Command,
				},
			},
			Turn: turn,
		})
	case "mcp_tool_call":
		appendCodexMCPToolCall(state, event.Item, turn)
	}
}

func applyCodexItemCompleted(state *codexParseState, event codexEvent) {
	if event.Item == nil {
		return
	}
	turn := max(state.currentTurn, 1)
	switch event.Item.Type {
	case "agent_message":
		state.finalMsg = event.Item.Text
		state.messages = append(state.messages, transcript.Message{
			Role:    transcript.RoleAssistant,
			Content: event.Item.Text,
			Turn:    turn,
		})
	case "command_execution":
		cmdState, ok := state.commandExecutions[event.Item.ID]
		if ok {
			turn = cmdState.turn
		} else {
			state.messages = append(state.messages, transcript.Message{
				Role: transcript.RoleToolCall,
				ToolCall: &transcript.ToolCallInfo{
					ID:   event.Item.ID,
					Name: "command_execution",
					Arguments: map[string]any{
						"command": event.Item.Command,
					},
				},
				Turn: turn,
			})
		}

		status := codexCommandResultStatus(event.Item.ExitCode, event.Item.Status)

		state.messages = append(state.messages, transcript.Message{
			Role: transcript.RoleToolResult,
			ToolResult: &transcript.ToolResultInfo{
				CallID:  event.Item.ID,
				Status:  status,
				Content: event.Item.AggregatedOutput,
			},
			Turn: turn,
		})
	case "mcp_tool_call":
		if callTurn, ok := state.mcpToolCalls[event.Item.ID]; ok {
			turn = callTurn
		} else {
			appendCodexMCPToolCall(state, event.Item, turn)
		}
		state.messages = append(state.messages, transcript.Message{
			Role: transcript.RoleToolResult,
			ToolResult: &transcript.ToolResultInfo{
				CallID:  event.Item.ID,
				Status:  codexMCPToolResultStatus(event.Item.Status),
				Content: codexMCPToolOutput(event.Item.Result, event.Item.Error),
			},
			Turn: turn,
		})
	}
}

func appendCodexMCPToolCall(state *codexParseState, item *codexItem, turn int) {
	if item.ID != "" {
		state.mcpToolCalls[item.ID] = turn
	}
	state.messages = append(state.messages, transcript.Message{
		Role: transcript.RoleToolCall,
		ToolCall: &transcript.ToolCallInfo{
			ID:        item.ID,
			Name:      codexMCPToolName(item.Server, item.Tool),
			Arguments: item.Arguments,
		},
		Turn: turn,
	})
}

func codexMCPToolName(server, tool string) string {
	if server == "" {
		return tool
	}
	return "mcp__" + server + "__" + tool
}

// codexMCPToolOutput falls back to the error message because a failed call
// (for example one refused by the approval policy) carries no result.
func codexMCPToolOutput(result any, itemErr *codexItemErr) string {
	if result == nil && itemErr != nil {
		return itemErr.Message
	}
	return codexMCPToolResultContent(result)
}

func codexMCPToolResultContent(result any) string {
	if result == nil {
		return ""
	}
	data, err := json.Marshal(result)
	if err != nil {
		return fmt.Sprint(result)
	}
	return string(data)
}

// codexSessionLookupScript finds the session file of a thread. Codex writes
// sessions under $CODEX_HOME, which defaults to $HOME/.codex.
const codexSessionLookupScript = `codex_home=$(printenv CODEX_HOME)
if [ -z "$codex_home" ]; then home=$(printenv HOME); [ -n "$home" ] || exit 0; codex_home="$home/.codex"; fi
root="$codex_home/sessions"; [ -d "$root" ] || exit 0
find "$root" -type f -name "*$SKILL_UP_CODEX_THREAD_ID*.jsonl" 2>/dev/null | head -1`

func findCodexSessionPath(ctx context.Context, rt Runtime, threadID string) string {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return ""
	}

	result, err := rt.Exec(ctx, codexSessionLookupScript, ExecOptions{
		Env: map[string]string{"SKILL_UP_CODEX_THREAD_ID": threadID},
	})
	if err != nil || result.ExitCode != 0 {
		return ""
	}

	sessionPath := strings.TrimSpace(result.Stdout)
	if sessionPath == "" || !strings.HasSuffix(sessionPath, ".jsonl") {
		return ""
	}

	return sessionPath
}

type codexSessionEvent struct {
	Type      string               `json:"type"`
	Payload   *codexSessionPayload `json:"payload,omitempty"`
	Timestamp string               `json:"timestamp,omitempty"`
}

type codexSessionPayload struct {
	Type      string                 `json:"type,omitempty"`
	Role      string                 `json:"role,omitempty"`
	Content   []codexSessionContent  `json:"content,omitempty"`
	Message   string                 `json:"message,omitempty"`
	Phase     string                 `json:"phase,omitempty"`
	Name      string                 `json:"name,omitempty"`
	Arguments string                 `json:"arguments,omitempty"`
	CallID    string                 `json:"call_id,omitempty"`
	Output    string                 `json:"output,omitempty"`
	Info      *codexSessionTokenInfo `json:"info,omitempty"`
	Item      json.RawMessage        `json:"item,omitempty"`
}

type codexSessionContent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type codexSessionTokenInfo struct {
	TotalTokenUsage *codexUsage `json:"total_token_usage,omitempty"`
}

type codexSessionParseResult struct {
	transcript   transcript.Transcript
	finalMsg     string
	inputTokens  int
	outputTokens int
	usage        *tokenusage.Counts
	err          error
	// functionCallIDs maps the call ID of each function_call item to its
	// transcript index. Codex also writes an item_completed event for a direct
	// exec_command call, under the same ID, after the function_call.
	functionCallIDs map[string]int
	// functionResultIDs maps a function_call_output call ID to its transcript
	// index, and failedItemIDs holds direct calls whose item reported failure
	// before their output arrived. The item and the output come in either order.
	functionResultIDs map[string]int
	failedItemIDs     map[string]struct{}
}

// codexSessionItem is an item_completed payload. In the session file a
// CommandExecution command is an argv array, not the string the stream uses.
type codexSessionItem struct {
	Type             string         `json:"type"`
	ID               string         `json:"id"`
	Server           string         `json:"server,omitempty"`
	Tool             string         `json:"tool,omitempty"`
	Arguments        map[string]any `json:"arguments,omitempty"`
	Result           any            `json:"result,omitempty"`
	Error            *codexItemErr  `json:"error,omitempty"`
	Status           string         `json:"status,omitempty"`
	Command          []string       `json:"command,omitempty"`
	AggregatedOutput string         `json:"aggregated_output,omitempty"`
	ExitCode         *int           `json:"exit_code,omitempty"`
}

func parseCodexSessionFile(sessionFile string) codexSessionParseResult {
	return parseCodexSessionFileWithLimit(sessionFile, defaultJSONLRecordBytes)
}

func parseCodexSessionFileWithLimit(sessionFile string, maxRecordBytes int) codexSessionParseResult {
	file, err := os.Open(sessionFile)
	if err != nil {
		return codexSessionParseResult{err: fmt.Errorf("open Codex session file: %w", err)}
	}
	defer file.Close() //nolint:errcheck

	parsed := codexSessionParseResult{}
	currentTurn := 0

	readErr := readJSONLRecords(file, "Codex session", maxRecordBytes, func(rawLine []byte) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || bytes.Equal(line, []byte("[]")) || bytes.Equal(line, []byte("{}")) {
			return
		}

		var event codexSessionEvent
		if err := json.Unmarshal(line, &event); err == nil && event.Payload != nil {
			applyCodexSessionFileEvent(&parsed, &currentTurn, event)
		}
	})

	if parsed.finalMsg == "" {
		parsed.finalMsg = parsed.transcript.FinalAssistantMessage()
	}
	parsed.err = readErr
	return parsed
}

func applyCodexSessionFileEvent(parsed *codexSessionParseResult, currentTurn *int, event codexSessionEvent) {
	switch event.Type {
	case "response_item":
		messages, finalMsg, turn := parseCodexSessionResponseItem(*event.Payload, *currentTurn)
		parsed.transcript = append(parsed.transcript, messages...)
		if finalMsg != "" {
			parsed.finalMsg = finalMsg
		}
		*currentTurn = turn
		recordCodexSessionFunctionMessage(parsed, *event.Payload, len(messages))
	case "event_msg":
		if event.Payload.Type == codexItemCompleted {
			applyCodexSessionItem(parsed, event.Payload.Item, *currentTurn)
			return
		}
		messages, finalMsg, inputTokens, outputTokens := applyCodexSessionEventMsg(*event.Payload, *currentTurn)
		parsed.transcript = append(parsed.transcript, messages...)
		if finalMsg != "" {
			parsed.finalMsg = finalMsg
		}
		parsed.inputTokens = max(parsed.inputTokens, inputTokens)
		parsed.outputTokens = max(parsed.outputTokens, outputTokens)
		if event.Payload.Info != nil && event.Payload.Info.TotalTokenUsage != nil {
			if counts := event.Payload.Info.TotalTokenUsage.counts(); counts != nil {
				parsed.usage = tokenusage.Max(parsed.usage, counts)
			}
		}
	}
}

func parseCodexSessionResponseItem(
	payload codexSessionPayload,
	currentTurn int,
) ([]transcript.Message, string, int) {
	switch payload.Type {
	case "message":
		content := codexSessionContentText(payload.Content)
		if content == "" {
			return nil, "", currentTurn
		}

		role := transcript.RoleAssistant
		if payload.Role == codexUserRole {
			role = transcript.RoleUser
			currentTurn++
		}
		if currentTurn == 0 {
			currentTurn = 1
		}

		msg := transcript.Message{
			Role:    role,
			Content: content,
			Turn:    currentTurn,
		}
		if role == transcript.RoleAssistant {
			return []transcript.Message{msg}, content, currentTurn
		}
		return []transcript.Message{msg}, "", currentTurn
	case codexFnCall:
		return []transcript.Message{{
			Role: transcript.RoleToolCall,
			ToolCall: &transcript.ToolCallInfo{
				ID:   payload.CallID,
				Name: payload.Name,
				Arguments: map[string]any{
					"arguments": payload.Arguments,
				},
			},
			Turn: currentTurn,
		}}, "", currentTurn
	case codexFnCallOut:
		status := codexToolResultStatus(payload.Output)
		return []transcript.Message{{
			Role: transcript.RoleToolResult,
			ToolResult: &transcript.ToolResultInfo{
				CallID:  payload.CallID,
				Status:  status,
				Content: payload.Output,
			},
			Turn: currentTurn,
		}}, "", currentTurn
	default:
		return nil, "", currentTurn
	}
}

// applyCodexSessionEventMsg projects a session-file "event_msg" payload into
// transcript messages and token deltas. Extracted from parseCodexSessionFile to
// keep the per-line dispatch loop within gocyclo budget.
func applyCodexSessionEventMsg(payload codexSessionPayload, currentTurn int) (msgs []transcript.Message, finalMsg string, inputTokens, outputTokens int) { //nolint:revive,nonamedreturns // named returns required by revive confusing-results
	switch payload.Type {
	case codexAgentMsg:
		msgs = []transcript.Message{{
			Role:    transcript.RoleAssistant,
			Content: payload.Message,
			Turn:    currentTurn,
		}}
		finalMsg = payload.Message
	case codexTokenCount:
		if payload.Info != nil && payload.Info.TotalTokenUsage != nil {
			inputTokens = codexUsageInputTotal(*payload.Info.TotalTokenUsage)
			outputTokens = codexUsageOutputTotal(*payload.Info.TotalTokenUsage)
		}
	}
	return msgs, finalMsg, inputTokens, outputTokens
}

// applyCodexSessionItem records an MCP call or a shell command from an
// item_completed event. Newer Codex CLIs run both from inside their code tool,
// so the session file has no function_call for them and this event is the only
// record. For a direct call Codex writes both a function_call and an item under
// the same ID; that call takes the item's name and arguments, which match the
// stream transcript, and keeps the result from its function_call_output.
func applyCodexSessionItem(parsed *codexSessionParseResult, raw json.RawMessage, currentTurn int) {
	call, result, ok := codexSessionItemCall(raw)
	if !ok {
		return
	}
	if idx, recorded := parsed.functionCallIDs[call.ID]; recorded {
		parsed.transcript[idx].ToolCall = &call
		if result.Status == toolStatusError {
			markCodexSessionCallFailed(parsed, call.ID)
		}
		return
	}
	turn := max(currentTurn, 1)
	parsed.transcript = append(parsed.transcript,
		transcript.Message{Role: transcript.RoleToolCall, ToolCall: &call, Turn: turn},
		transcript.Message{Role: transcript.RoleToolResult, ToolResult: &result, Turn: turn},
	)
}

// recordCodexSessionFunctionMessage indexes a function_call or its output so a
// later item for the same direct call can be merged into it.
func recordCodexSessionFunctionMessage(parsed *codexSessionParseResult, payload codexSessionPayload, appended int) {
	if payload.CallID == "" || appended != 1 {
		return
	}
	idx := len(parsed.transcript) - 1
	switch payload.Type {
	case codexFnCall:
		if parsed.functionCallIDs == nil {
			parsed.functionCallIDs = make(map[string]int)
		}
		parsed.functionCallIDs[payload.CallID] = idx
	case codexFnCallOut:
		if parsed.functionResultIDs == nil {
			parsed.functionResultIDs = make(map[string]int)
		}
		parsed.functionResultIDs[payload.CallID] = idx
		if _, failed := parsed.failedItemIDs[payload.CallID]; failed {
			parsed.transcript[idx].ToolResult.Status = toolStatusError
		}
	}
}

// markCodexSessionCallFailed marks a direct call's result as an error, now if
// its function_call_output is already recorded, or when it arrives.
func markCodexSessionCallFailed(parsed *codexSessionParseResult, callID string) {
	if idx, ok := parsed.functionResultIDs[callID]; ok {
		parsed.transcript[idx].ToolResult.Status = toolStatusError
		return
	}
	if parsed.failedItemIDs == nil {
		parsed.failedItemIDs = make(map[string]struct{})
	}
	parsed.failedItemIDs[callID] = struct{}{}
}

// codexSessionItemCall converts an McpToolCall or CommandExecution item into
// the tool call and result the stream path produces. Other item types and
// items that do not decode are skipped.
func codexSessionItemCall(raw json.RawMessage) (transcript.ToolCallInfo, transcript.ToolResultInfo, bool) {
	var item codexSessionItem
	if len(raw) == 0 || json.Unmarshal(raw, &item) != nil {
		return transcript.ToolCallInfo{}, transcript.ToolResultInfo{}, false
	}
	switch item.Type {
	case codexSessionMCPToolCall:
		return transcript.ToolCallInfo{ID: item.ID, Name: codexMCPToolName(item.Server, item.Tool), Arguments: item.Arguments},
			transcript.ToolResultInfo{
				CallID:  item.ID,
				Status:  codexMCPToolResultStatus(item.Status),
				Content: codexMCPToolOutput(item.Result, item.Error),
			}, true
	case codexSessionCommandExec:
		return transcript.ToolCallInfo{
				ID:        item.ID,
				Name:      codexCommandToolName,
				Arguments: map[string]any{"command": codexJoinCommand(item.Command)},
			},
			transcript.ToolResultInfo{
				CallID:  item.ID,
				Status:  codexCommandResultStatus(item.ExitCode, item.Status),
				Content: item.AggregatedOutput,
			}, true
	default:
		return transcript.ToolCallInfo{}, transcript.ToolResultInfo{}, false
	}
}

// codexCommandResultStatus fails a command on a nonzero exit code or a failed
// status. A command that failed before its process started has no exit code.
func codexCommandResultStatus(exitCode *int, status string) string {
	if exitCode != nil && *exitCode != 0 {
		return toolStatusError
	}
	return codexMCPToolResultStatus(status)
}

var codexShellSafeArg = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// codexJoinCommand joins a session argv into the shell string the stream
// reports, quoting only the arguments that need it.
func codexJoinCommand(argv []string) string {
	parts := make([]string, len(argv))
	for i, arg := range argv {
		if codexShellSafeArg.MatchString(arg) {
			parts[i] = arg
		} else {
			parts[i] = shellQuote(arg)
		}
	}
	return strings.Join(parts, " ")
}

// codexUsageInputTotal returns the prompt tokens of a Codex usage record.
// Codex counts cached tokens inside input_tokens (its protocol derives the
// uncached part as input_tokens - cached_input_tokens), so adding them again
// would count every cache hit twice.
func codexUsageInputTotal(u codexUsage) int {
	if u.InputTokens == nil {
		return 0
	}
	return *u.InputTokens
}

func codexUsageOutputTotal(u codexUsage) int {
	if u.OutputTokens == nil {
		return 0
	}
	return *u.OutputTokens
}

// counts keeps Codex's reported input total as-is. cached_input_tokens is a
// component of input_tokens, not an additional input bucket.
func (u codexUsage) counts() *tokenusage.Counts {
	counts := &tokenusage.Counts{}
	if u.InputTokens != nil {
		counts.InputTokens = tokenusage.Ptr(*u.InputTokens)
	}
	if u.OutputTokens != nil {
		counts.OutputTokens = tokenusage.Ptr(*u.OutputTokens)
	}
	if u.CachedInputTokens != nil {
		counts.CacheReadTokens = tokenusage.Ptr(*u.CachedInputTokens)
	}
	if !counts.Known() {
		return nil
	}
	return counts
}

func codexToolResultStatus(output string) string {
	const marker = "Process exited with code "

	idx := strings.LastIndex(output, marker)
	if idx < 0 {
		return toolStatusSuccess
	}

	codeText := strings.TrimSpace(output[idx+len(marker):])
	if codeText == "" {
		return toolStatusSuccess
	}

	for i, ch := range codeText {
		if ch < '0' || ch > '9' {
			codeText = codeText[:i]
			break
		}
	}
	if codeText == "" || codeText == "0" {
		return toolStatusSuccess
	}

	return toolStatusError
}

func codexMCPToolResultStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "completed", "success", "succeeded":
		return toolStatusSuccess
	default:
		return toolStatusError
	}
}

func codexSessionContentText(content []codexSessionContent) string {
	if len(content) == 0 {
		return ""
	}

	parts := make([]string, 0, len(content))
	for _, item := range content {
		if (item.Type == codexInputText || item.Type == codexOutputText) && item.Text != "" {
			parts = append(parts, item.Text)
		}
	}

	return strings.Join(parts, "\n\n")
}

func codexTurns(trans transcript.Transcript) int {
	maxTurn := 0
	for _, msg := range trans {
		if msg.Turn > maxTurn {
			maxTurn = msg.Turn
		}
	}

	return maxTurn
}
