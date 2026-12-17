package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/internal/tokenusage"
	"github.com/alibaba/skill-up/pkg/transcript"
)

// QoderCLIAgent implements Agent for qodercli.
type QoderCLIAgent struct {
	CLIAgent

	profile qoderCLIProfile
}

type qoderCLIProfile struct {
	edition        string
	binary         string
	credentialEnv  string
	exposeUsageEnv string
	configDir      string
	installURL     string
	execPathProbe  string
}

const (
	qoderEditionGlobal = "global"
	qoderEditionCN     = "cn"
)

// qoderExecPathProbeCmd resolves $HOME/.local/bin only — qodercli is a
// self-contained binary placed there by the official installer, not a node
// script, so the nvm path is unneeded.
const qoderExecPathProbeCmd = `printf '%s' "$HOME/.local/bin:$PATH"`

// Qoder CLI CN installs the qodercn dispatcher under .qoder-cn/entry and the
// underlying qoderclicn binary under .local/bin. Include both locations so a
// fresh runtime can invoke qodercn without sourcing a modified shell profile.
const qoderCNExecPathProbeCmd = `printf '%s' "$HOME/.qoder-cn/entry:$HOME/.local/bin:$PATH"`

const (
	qoderExposeTokenUsageEnv     = "QODER_EXPOSE_TOKEN_USAGE"   //nolint:gosec // environment variable name, not a credential
	qoderCNExposeTokenUsageEnv   = "QODERCN_EXPOSE_TOKEN_USAGE" //nolint:gosec // environment variable name, not a credential
	qoderExposeTokenUsageEnabled = "true"
	qoderAgentSDKEntrypointEnv   = "QODER_AGENT_SDK_ENTRYPOINT"
	qoderJSONOutputFlag          = " --output-format json"
	qoderStopReasonToolUse       = "tool_use"
)

func qoderProfileForKwargs(kwargs map[string]string) qoderCLIProfile {
	edition := strings.ToLower(strings.TrimSpace(kwargs[KwargEdition]))
	switch edition {
	case "", qoderEditionGlobal:
		return qoderCLIProfile{
			edition:        qoderEditionGlobal,
			binary:         "qodercli",
			credentialEnv:  credential.EnvQoderPersonalAccessToken,
			exposeUsageEnv: qoderExposeTokenUsageEnv,
			configDir:      ".qoder",
			installURL:     "https://qoder.com/install",
			execPathProbe:  qoderExecPathProbeCmd,
		}
	case qoderEditionCN:
		return qoderCLIProfile{
			edition:        qoderEditionCN,
			binary:         "qodercn",
			credentialEnv:  credential.EnvQoderCNPersonalAccessToken,
			exposeUsageEnv: qoderCNExposeTokenUsageEnv,
			configDir:      ".qoder-cn",
			installURL:     "https://static.qoder.com.cn/qoder-cli-cn/install.sh",
			execPathProbe:  qoderCNExecPathProbeCmd,
		}
	default:
		logging.Warnf("qodercli ignores unsupported edition %q and uses %q", edition, qoderEditionGlobal)
		return qoderProfileForKwargs(nil)
	}
}

// NewQoderCLIAgent creates a new QoderCLIAgent.
func NewQoderCLIAgent(cfg Config) *QoderCLIAgent {
	profile := qoderProfileForKwargs(cfg.Kwargs)
	// Qoder's installer does not accept a version selector. Keep engine.version
	// as a reported unsupported request instead of enforcing a constraint that
	// skill-up cannot materialize.
	cfg.Version = ""
	if cfg.Name == "" {
		cfg.Name = "qodercli"
	}
	if cfg.CheckCmd == "" {
		cfg.CheckCmd = "command -v " + profile.binary
	}
	if cfg.VersionCmd == "" {
		cfg.VersionCmd = qoderCLIInvocation(profile.binary) + " --version"
	}
	if cfg.RunCmd == "" {
		cfg.RunCmd = qoderCLIInvocation(profile.binary) + " -p \"%s\" 2>&1"
	}
	if cfg.SkillPath == "" {
		cfg.SkillPath = ".qoder/skills"
	}

	return &QoderCLIAgent{
		CLIAgent: CLIAgent{BaseAgent: NewBaseAgent(cfg)},
		profile:  profile,
	}
}

// CheckCredentials checks whether the selected qodercli edition can see its PAT
// either from the runtime env prepared by skill-up or from the current process env.
// Note: qodercli supports login-based authentication, so missing token is not a hard error.
// This method logs masked token presence or a warning when missing, but still returns nil to allow execution.
func (a *QoderCLIAgent) CheckCredentials(ctx context.Context) error {
	if token := a.Cfg.EnvVars[a.profile.credentialEnv]; token != "" {
		logging.DebugContextf(ctx, "%s detected for %s (source=runtime_env)", a.profile.credentialEnv, a.profile.binary)
		return nil
	}
	if token := os.Getenv(a.profile.credentialEnv); token != "" {
		_ = token
		logging.DebugContextf(ctx, "%s detected for %s (source=process_env)", a.profile.credentialEnv, a.profile.binary)
		return nil
	}

	logging.WarnContextf(ctx, "%s not set, %s will rely on existing login state if available", a.profile.credentialEnv, a.profile.binary)
	return nil
}

// Run executes the selected qodercli edition with the resolved model and environment overrides.
//
//nolint:dupl
func (a *QoderCLIAgent) Run(ctx context.Context, rt Runtime, opts ExecOptions, messages []transcript.Message) (finalResult *SessionResult, finalErr error) {
	defer func() { a.annotateSessionResult(finalResult) }()
	if err := requireBashTargetShell(rt); err != nil {
		return nil, fmt.Errorf("%s: %w", a.Name(), err)
	}
	start := time.Now()

	instruction := BuildInstructionFromMessages(messages)
	cmd, promptDelivery, err := deliverPrompt(ctx, rt, opts, instruction, promptCommandBuilder{
		Inline: func(prompt string) string {
			return buildQoderRunCmdForBinary(a.profile.binary, prompt, a.appliedModelName(ctx))
		},
		StdinFile: func(path string) string {
			return buildQoderRunStdinCmdForBinary(a.profile.binary, path, a.appliedModelName(ctx))
		},
	})
	if err != nil {
		return &SessionResult{
			Engine:     a.Name(),
			ExitCode:   1,
			DurationMs: time.Since(start).Milliseconds(),
			Artifacts:  &SessionArtifacts{},
		}, err
	}

	envVars := a.qoderRunEnvVars()
	opts = a.mergeExecOptionsEnv(ctx, opts, envVars, a.buildAgentObservabilityAttrs(nil))
	ctx = observability.ContextWithConfiguredAgentSpanAttributes(ctx, opts.Env)

	result, err := rt.Exec(ctx, cmd, opts)
	sessionResult := a.buildSessionResult(ctx, rt, opts, instruction, start, result)
	resultErr := qoderResultError(result.Stdout, result.Stderr, a.appliedModelName(ctx))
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
		return sessionResult, fmt.Errorf("%s run failed%s: %w", a.profile.binary, a.modelErrorContext(), errors.Join(err, resultErr))
	}

	if result.ExitCode != 0 {
		return sessionResult, errors.Join(fmt.Errorf("%s run failed%s (exit %d): %s", a.profile.binary, a.modelErrorContext(), result.ExitCode, result.Stderr), resultErr)
	}

	if resultErr != nil {
		return sessionResult, fmt.Errorf("%s run failed%s: %w", a.profile.binary, a.modelErrorContext(), resultErr)
	}
	return sessionResult, nil
}

func (a *QoderCLIAgent) appliedModelName(_ context.Context) string {
	return strings.TrimSpace(a.Cfg.ModelName)
}

func (a *QoderCLIAgent) modelErrorContext() string {
	if model := strings.TrimSpace(a.Cfg.ModelName); model != "" {
		return fmt.Sprintf(" with model %q", model)
	}
	return ""
}

func (a *QoderCLIAgent) qoderRunEnvVars() map[string]string {
	envVars := a.credentialEnvVars("", "")
	if _, configured := envVars[a.profile.exposeUsageEnv]; !configured {
		envVars[a.profile.exposeUsageEnv] = qoderExposeTokenUsageEnabled
	}
	return envVars
}

func buildQoderRunCmd(instruction, model string) string {
	return buildQoderRunCmdForBinary("qodercli", instruction, model)
}

func buildQoderRunCmdForBinary(binary, instruction, model string) string {
	cmd := qoderCLIInvocation(binary) + " --permission-mode=bypass_permissions" + qoderJSONOutputFlag
	if model != "" {
		cmd += " --model " + shellQuote(model)
	}
	cmd += " -p " + shellQuote(instruction)

	return cmd
}

func buildQoderRunStdinCmdForBinary(binary, promptPath, model string) string {
	cmd := "cat " + shellQuote(promptPath) + " | " + qoderCLIInvocation(binary) + " --permission-mode=bypass_permissions" + qoderJSONOutputFlag
	if model != "" {
		cmd += " --model " + shellQuote(model)
	}
	cmd += " -p -"

	return cmd
}

// qoderCLIInvocation prevents a nested ordinary CLI invocation from inheriting the
// Agent SDK marker set by hosts such as Qoder Work. A non-empty marker forces
// qodercli into the stream-json SDK protocol, which this adapter does not use.
func qoderCLIInvocation(binary string) string {
	return "env -u " + qoderAgentSDKEntrypointEnv + " " + binary
}

// buildQoderResumeCmd constructs a Global qodercli command that resumes an existing
// session identified by sessionID and sends a new user prompt.
func buildQoderResumeCmd(instruction, model, sessionID string) string {
	return buildQoderResumeCmdForBinary("qodercli", instruction, model, sessionID)
}

func buildQoderResumeCmdForBinary(binary, instruction, model, sessionID string) string {
	cmd := qoderCLIInvocation(binary) + " --permission-mode=bypass_permissions" + qoderJSONOutputFlag
	if model != "" {
		cmd += " --model " + shellQuote(model)
	}
	cmd += " -r " + shellQuote(sessionID)
	cmd += " -p " + shellQuote(instruction)
	return cmd
}

func (a *QoderCLIAgent) buildSessionResult(ctx context.Context, rt Runtime, opts ExecOptions, instruction string, start time.Time, result ExecResult) *SessionResult {
	streamParsed := parseStreamOutputResult(result.Stdout)
	trans, finalMsg := streamParsed.transcript, streamParsed.finalMsg
	inputTokens, outputTokens := 0, 0
	if streamParsed.usage != nil {
		inputTokens = streamParsed.usage.InputTotal()
		outputTokens = streamParsed.usage.OutputTotal()
	}
	usage := streamParsed.usage
	model := streamParsed.model
	sessionID := parseQoderSessionID(result.Stdout)

	cleanupCtx, cleanupCancel := sessionCleanupContext(ctx)
	defer cleanupCancel()

	generatedFiles := []string{}
	if artifactPath, err := persistSessionArtifact(cleanupCtx, rt, opts.ArtifactDir, "stdout.json", result.Stdout); err == nil {
		if opts.ArtifactDir == "" {
			generatedFiles = append(generatedFiles, artifactPath)
		}
	}

	sessionFilePath := a.findSessionFile(cleanupCtx, rt)
	if sessionID == "" && sessionFilePath != "" {
		sessionID = extractSessionIDFromPath(sessionFilePath)
	}

	var cleanupSession func()
	generatedFiles, cleanupSession = withDownloadedSession(
		cleanupCtx, rt, opts.ArtifactDir, sessionFilePath, generatedFiles,
		func(artifactPath string) {
			sessionParsed := parseSessionFileResult(ctx, artifactPath)
			if len(sessionParsed.transcript) > 0 {
				trans = sessionParsed.transcript
				if sessionParsed.finalMsg != "" {
					finalMsg = sessionParsed.finalMsg
				}
			}
			usage = tokenusage.Max(usage, sessionParsed.usage)
			if usage != nil {
				inputTokens = max(inputTokens, usage.InputTotal())
				outputTokens = max(outputTokens, usage.OutputTotal())
			}
			if sessionParsed.model != "" {
				model = sessionParsed.model
			}
		},
	)
	defer cleanupSession()

	if trans == nil {
		assistantMessage := finalMsg
		if assistantMessage == "" {
			assistantMessage = strings.TrimSpace(result.Stdout)
		}
		if assistantMessage != "" {
			trans = transcript.Transcript{
				{Role: transcript.RoleUser, Content: instruction, Turn: 1},
				{Role: transcript.RoleAssistant, Content: assistantMessage, Turn: 1},
			}
			finalMsg = assistantMessage
		}
	}
	return &SessionResult{
		Engine:       a.Name(),
		Model:        model,
		SessionID:    sessionID,
		ExitCode:     result.ExitCode,
		DurationMs:   time.Since(start).Milliseconds(),
		Turns:        countTurns(trans),
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
		Usage:        usage,
		FinalMessage: finalMsg,
		Stderr:       result.Stderr,
		Transcript:   trans,
		Artifacts: &SessionArtifacts{
			GeneratedFiles: generatedFiles,
		},
	}
}

// qoderResultError checks the CLI's result envelope independently of its exit
// code. Older clients can exit zero while stopping in an unfinished tool turn.
func qoderResultError(output, stderr, requestedModel string) error {
	if requestedModel != "" && strings.Contains(stderr, fmt.Sprintf("Model %q is not available right now; using ", requestedModel)) {
		return fmt.Errorf("%w: qoder selected a fallback instead of %q; choose an available model with --list-models", ErrRequestedModelUnavailable, requestedModel)
	}
	trimmed := strings.TrimSpace(output)
	data := []byte(trimmed)
	if !strings.HasPrefix(trimmed, "{") || !json.Valid(data) {
		return nil
	}
	var header struct {
		Type any `json:"type"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return fmt.Errorf("decode qoder result type: %w", err)
	}
	kind, ok := header.Type.(string)
	if !ok || kind != "result" {
		return nil
	}
	var result struct {
		Subtype    string `json:"subtype"`
		IsError    bool   `json:"is_error"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("decode qoder result envelope: %w", err)
	}
	if result.IsError || strings.HasPrefix(result.Subtype, "error") {
		return fmt.Errorf("qoder reported an error result (subtype=%q)", result.Subtype)
	}
	if result.StopReason == qoderStopReasonToolUse {
		return fmt.Errorf("qoder returned an incomplete result (stop_reason=%q); check the CLI version and upgrade if needed", result.StopReason)
	}
	return nil
}

func parseQoderSessionID(output string) string {
	var envelope struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &envelope); err != nil {
		return ""
	}
	return envelope.SessionID
}

// RunTurn resumes an existing QoderCLI session and sends a single user
// message. If sessionID is empty, it starts a new session (first turn).
// This implements the SessionResumer interface for multi-turn evaluation.
func (a *QoderCLIAgent) RunTurn(ctx context.Context, rt Runtime, opts ExecOptions, message transcript.Message, sessionID string) (finalResult *SessionResult, finalErr error) {
	defer func() { a.annotateSessionResult(finalResult) }()
	if sessionID == "" {
		// First turn — delegate to Run which creates a new session.
		return a.Run(ctx, rt, opts, []transcript.Message{message})
	}

	if err := requireBashTargetShell(rt); err != nil {
		return nil, fmt.Errorf("%s: %w", a.Name(), err)
	}
	start := time.Now()

	instruction := message.Content
	cmd, promptDelivery, err := deliverPrompt(ctx, rt, opts, instruction, promptCommandBuilder{
		Inline: func(prompt string) string {
			return buildQoderResumeCmdForBinary(a.profile.binary, prompt, a.appliedModelName(ctx), sessionID)
		},
		StdinFile: func(path string) string {
			return "cat " + shellQuote(path) + " | " + buildQoderResumeCmdForBinary(a.profile.binary, "-", a.appliedModelName(ctx), sessionID)
		},
	})
	if err != nil {
		return &SessionResult{
			Engine: a.Name(), SessionID: sessionID, ExitCode: 1,
			DurationMs: time.Since(start).Milliseconds(), Artifacts: &SessionArtifacts{},
		}, err
	}

	envVars := a.qoderRunEnvVars()
	opts = a.mergeExecOptionsEnv(ctx, opts, envVars, a.buildAgentObservabilityAttrs(nil))
	ctx = observability.ContextWithConfiguredAgentSpanAttributes(ctx, opts.Env)

	result, err := rt.Exec(ctx, cmd, opts)
	sessionResult := a.buildSessionResult(ctx, rt, opts, instruction, start, result)
	resultErr := qoderResultError(result.Stdout, result.Stderr, a.appliedModelName(ctx))
	if sessionResult != nil {
		sessionResult.SessionID = sessionID
		sessionResult.recordPromptDelivery(promptDelivery)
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
		return sessionResult, fmt.Errorf("%s resume failed%s: %w", a.profile.binary, a.modelErrorContext(), errors.Join(err, resultErr))
	}

	if result.ExitCode != 0 {
		return sessionResult, errors.Join(fmt.Errorf("%s resume failed%s (exit %d): %s", a.profile.binary, a.modelErrorContext(), result.ExitCode, result.Stderr), resultErr)
	}

	if resultErr != nil {
		return sessionResult, fmt.Errorf("%s resume failed%s: %w", a.profile.binary, a.modelErrorContext(), resultErr)
	}
	return sessionResult, nil
}

// findQoderSessionFile resolves the newest session JSONL that belongs to this
// workspace under the Qoder projects tree. Per runtime isolation, HOME and the
// tree are read only inside the runtime via Exec (not os.Getenv / host os.Stat).
//
// sessionDepth of 1 matters beyond performance: a Skill or Task call spawns a
// sub-agent whose transcript is written to <sessionID>/subagents/agent-*.jsonl
// inside this same tree. Those are often the newest files, and their names are
// not resumable session ids.
func findQoderSessionFile(ctx context.Context, rt Runtime) string {
	return findQoderSessionFileInConfigDir(ctx, rt, ".qoder")
}

func (a *QoderCLIAgent) findSessionFile(ctx context.Context, rt Runtime) string {
	return findQoderSessionFileInConfigDir(ctx, rt, a.profile.configDir)
}

// qoderSessionLookup describes where qodercli keeps its per-workspace session
// directories. The lookup and the post-run cleanup share it so they cannot
// disagree about which directory belongs to this run; the projects root differs
// between the global and CN editions.
func qoderSessionLookup(configDir string) agentSessionLookup {
	return agentSessionLookup{
		projectsRootTmpl: "$home/" + configDir + "/projects",
		sessionDepth:     1,
		findExtra:        `! -name "*-session.json"`,
	}
}

func findQoderSessionFileInConfigDir(ctx context.Context, rt Runtime, configDir string) string {
	return findAgentSessionJSONL(ctx, rt, qoderSessionLookup(configDir))
}

// CleanupSessionDir removes the project directory qodercli created for this
// workspace. Without it, every run deposits a transcript into the user's own
// session history even though the workspace itself is deleted. The directory
// also holds the sub-agent transcripts under <sessionID>/subagents/ and the
// <sessionID>-session.json metadata; both belong to this run and go with it.
func (a *QoderCLIAgent) CleanupSessionDir(ctx context.Context, rt Runtime) error {
	return removeAgentSessionDir(ctx, rt, qoderSessionLookup(a.profile.configDir))
}

// Install installs the selected Qoder CLI edition via its official install script.
//
//nolint:dupl // each agent Install shares the same probe→merge→exec lifecycle; the deltas (probe const, default install cmd) are pulled out, leaving the orchestration intentionally similar.
func (a *QoderCLIAgent) Install(ctx context.Context, rt Runtime) error {
	a.probeAndMergePATH(ctx, rt, a.profile.execPathProbe)

	opts := ExecOptions{Cwd: "/"}
	opts = a.mergeExecOptionsEnv(ctx, opts, nil, nil)

	installCmd := a.Cfg.InstallCmd
	if installCmd == "" {
		installCmd = defaultQoderCLIInstallCmdForProfile(a.profile)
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

// InstallMCP installs MCP servers with the Qoder CLI.
func (a *QoderCLIAgent) InstallMCP(ctx context.Context, rt Runtime, mcpCfg runtime.MCPConfig) error {
	return installMCPServers(ctx, rt, mcpCfg, func(server runtime.MCPServerConfig) (string, error) {
		return buildQoderMCPInstallCmdForBinary(a.profile.binary, server)
	})
}

func buildQoderMCPInstallCmd(server runtime.MCPServerConfig) (string, error) {
	return buildQoderMCPInstallCmdForBinary("qodercli", server)
}

func buildQoderMCPInstallCmdForBinary(binary string, server runtime.MCPServerConfig) (string, error) {
	return buildClaudeCompatibleMCPInstallCmd(qoderCLIInvocation(binary), binary, server)
}

func defaultQoderCLIInstallCmd() string {
	return defaultQoderCLIInstallCmdForProfile(qoderProfileForKwargs(nil))
}

func defaultQoderCLIInstallCmdForProfile(profile qoderCLIProfile) string {
	return strings.Join([]string{
		"set -e",
		"if command -v " + profile.binary + " >/dev/null 2>&1; then exit 0; fi",
		"curl -fsSL " + profile.installURL + " | bash",
	}, "\n")
}
