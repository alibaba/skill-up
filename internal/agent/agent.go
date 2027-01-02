// Package agent provides agent installation and execution for skill-up.
package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/customengine"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/measurement"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/internal/platform"
	"github.com/alibaba/skill-up/internal/redact"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/internal/shellquote"
	"github.com/alibaba/skill-up/internal/skillactivation"
	"github.com/alibaba/skill-up/internal/tokenusage"
	"github.com/alibaba/skill-up/pkg/transcript"
)

// ErrRequestedModelUnavailable prevents accepting output from an unintended fallback model.
var ErrRequestedModelUnavailable = errors.New("requested model unavailable")

// ErrAgentNotFound is returned when the agent executable is not found.
var ErrAgentNotFound = errors.New("agent not found in PATH")

// ErrAgentRequiresBash is returned when an agent CLI targets Windows without
// a bash-compatible target shell. Agent commands use POSIX shell syntax.
var ErrAgentRequiresBash = errors.New("agent CLI execution on Windows requires a bash target shell")

func requireBashTargetShell(rt Runtime) error {
	shell := rt.Shell()
	if err := shell.Validate(); err != nil {
		return fmt.Errorf("invalid runtime shell: %w", err)
	}
	if shell.GOOS != platform.GOOSWindows {
		return nil
	}
	if shell.IsBash() {
		return nil
	}
	return ErrAgentRequiresBash
}

// ErrAgentInstallFailed is returned when agent installation fails.
var ErrAgentInstallFailed = errors.New("agent installation failed")

// SessionResult holds the result of an agent session execution.
type SessionResult struct {
	Engine            string                  `json:"engine,omitempty"`
	AppliedProtocol   string                  `json:"applied_protocol,omitempty"`
	RequestedProvider string                  `json:"requested_provider,omitempty"`
	AppliedProvider   string                  `json:"applied_provider,omitempty"`
	RequestedModel    string                  `json:"requested_model,omitempty"`
	AppliedModel      string                  `json:"applied_model,omitempty"`
	Model             string                  `json:"model,omitempty"`   // Agent-reported observed model; empty when unavailable.
	Version           string                  `json:"version,omitempty"` // CLI version observed by the static preflight.
	Warnings          []string                `json:"warnings,omitempty"`
	SessionID         string                  `json:"session_id,omitempty"`
	ExitCode          int                     `json:"exit_code"`
	DurationMs        int64                   `json:"duration_ms"`
	Turns             int                     `json:"turns"`
	InputTokens       int                     `json:"input_tokens,omitempty"`
	OutputTokens      int                     `json:"output_tokens,omitempty"`
	Usage             *tokenusage.Counts      `json:"usage,omitempty"`
	UsageByModel      []tokenusage.ModelUsage `json:"usage_by_model,omitempty"`
	FinalMessage      string                  `json:"final_message,omitempty"`
	Stderr            string                  `json:"stderr,omitempty"`
	Transcript        transcript.Transcript   `json:"transcript,omitempty"`
	Artifacts         *SessionArtifacts       `json:"artifacts,omitempty"`
	PromptDelivery    *PromptDeliveryMetadata `json:"prompt_delivery,omitempty"`
	// Measurements holds the runtime measurements a Custom Engine reported,
	// after validation and masking. They are informational: nothing in grading
	// reads them. Both measurement fields stay out of the SessionResult JSON
	// form, so the validating parser is the only way to populate them.
	Measurements *measurement.Set `json:"-"`
	// MeasurementDiagnostics records every measurement object or entry that
	// validation rejected.
	MeasurementDiagnostics []measurement.Diagnostic `json:"-"`
	// TranscriptIntegrity records parse-completeness signals captured while the
	// adapter decoded a native structured transcript. It stays out of the
	// SessionResult JSON form so only the adapter parser populates it.
	TranscriptIntegrity *skillactivation.TranscriptIntegrity `json:"-"`
}

// SessionResumer is an optional interface that agents may implement to support
// multi-turn conversation evaluation. It allows the evaluator to resume an
// existing session and send additional messages without starting a new session.
//
// Agents that implement SessionResumer know how to start/resume their own CLI
// sessions. The evaluator checks for this interface and passes the SessionID
// forward between turns.
type SessionResumer interface {
	RunTurn(ctx context.Context, rt Runtime, opts ExecOptions, message transcript.Message, sessionID string) (*SessionResult, error)
}

// StrictSessionResumer identifies resumable agents that cannot continue a
// conversation without the session ID returned by the preceding turn.
type StrictSessionResumer interface {
	RequiresSessionIDForNextTurn() bool
}

// IncrementalSessionResumer identifies agents whose RunTurn results contain
// only the current logical turn rather than the complete session to date.
type IncrementalSessionResumer interface {
	ReturnsIncrementalSessionResults() bool
}

// RuntimeObservation contains metadata obtained from side-effect-free runtime
// inspection. It does not include authentication or login state.
type RuntimeObservation struct {
	Version string
}

// RuntimeInspector is implemented by agents that can inspect runtime metadata
// after the executable availability check succeeds.
type RuntimeInspector interface {
	InspectRuntime(ctx context.Context, rt Runtime) (RuntimeObservation, error)
}

// SessionDirCleaner is implemented by agents that keep per-workspace state
// outside the workspace itself — Claude Code writes a project directory under
// $HOME/.claude/projects and qodercli under $HOME/.qoder/projects for every
// workspace they run in. Deleting the workspace leaves that directory behind,
// which is what this removes.
//
// The evaluator calls it only when the workspace is deleted, so --no-delete
// keeps both.
type SessionDirCleaner interface {
	CleanupSessionDir(ctx context.Context, rt Runtime) error
}

// RuntimeReleaser is implemented by agents that keep in-process state for a
// runtime between InstallMCP and Run. The evaluator calls it once a case is
// done with its runtime, before closing it, whether or not the case succeeded.
type RuntimeReleaser interface {
	ReleaseRuntime(rt Runtime)
}

// ReleaseRuntime lets ag drop any state it keeps for rt. Agents without such
// state are left alone.
func ReleaseRuntime(ag Agent, rt Runtime) {
	if releaser, ok := ag.(RuntimeReleaser); ok {
		releaser.ReleaseRuntime(rt)
	}
}

// Preflight checks executable availability and then collects optional static
// runtime metadata. It never probes authentication or makes a model request.
func Preflight(ctx context.Context, rt Runtime, ag Agent) (RuntimeObservation, error) {
	if err := ag.Check(ctx, rt); err != nil {
		return RuntimeObservation{}, err
	}
	inspector, ok := ag.(RuntimeInspector)
	if !ok {
		return RuntimeObservation{}, nil
	}
	return inspector.InspectRuntime(ctx, rt)
}

// SessionArtifacts holds artifacts produced during an agent session.
type SessionArtifacts struct {
	WorkspaceDiff        string         `json:"workspace_diff,omitempty"`
	GeneratedFiles       []string       `json:"generated_files,omitempty"` // Runtime file paths, e.g. ["outputs/stdout.json", "outputs/transcript.jsonl"]
	GeneratedFileSources []string       `json:"-"`                         // Original workspace paths retained for diff exclusion after archiving.
	Files                []ArtifactFile `json:"files,omitempty"`           // Structured artifact declarations (Custom Engine).
	Logs                 string         `json:"logs,omitempty"`
}

// ArtifactFile is a structured artifact declaration returned by an agent.
// Exactly one of Path, URL, Content, ContentBase64 should be set.
type ArtifactFile struct {
	Name          string `json:"name"`
	Path          string `json:"path,omitempty"`
	URL           string `json:"url,omitempty"`
	Content       string `json:"content,omitempty"`
	ContentBase64 string `json:"content_base64,omitempty"`
	ContentType   string `json:"content_type,omitempty"`
}

// Config configures the agent.
type Config struct {
	Name            string
	Version         string
	InstallCmd      string
	RunCmd          string // Command template for running agent; use %s for instruction placeholder
	VersionCmd      string
	CheckCmd        string
	InstallMCPCmd   string // Template for installing MCP server, supports {{.Name}}, {{.Endpoint}}, {{.ConfigRef}}, {{.Workspace}}, {{.Env}}, {{.Headers}}
	InstallSkillCmd string // Template for installing skill, supports {{.Source}}, {{.Target}}, {{.Workspace}}
	EnvVars         map[string]string
	// SkillPath is the directory where the agent reads skills.
	// If not set, agent uses default location (~/.claude/skills/).
	SkillPath          string
	ModelName          string
	RequestedModelName string
	RequestedProvider  string
	ModelProvider      string
	Protocol           string
	Warnings           []string
	APIKey             string
	BaseURL            string
	// Kwargs carries agent-specific key/value options forwarded from
	// EngineConfig.Kwargs. Each agent reads only the keys it understands;
	// unknown keys are ignored. See agent kwargs helpers in kwargs.go.
	Kwargs map[string]string
	// Custom carries the custom engine configuration when Name does not match
	// a built-in agent. It is nil for built-in agents.
	Custom *customengine.Config
}

// Runtime is an alias for runtime.Runtime for agent package convenience.
type Runtime = runtime.Runtime

// ExecOptions is an alias for runtime.ExecOptions.
type ExecOptions = runtime.ExecOptions

// ExecResult is an alias for runtime.ExecResult.
type ExecResult = runtime.ExecResult

// Agent interface for agent installation and execution.
type Agent interface {
	// Name returns the agent name.
	Name() string
	// Install installs the agent in the environment.
	Install(ctx context.Context, rt Runtime) error
	// InstallMCP installs MCP servers.
	InstallMCP(ctx context.Context, rt Runtime, mcpCfg runtime.MCPConfig) error
	// InstallSkill installs a skill to the agent's skill directory.
	InstallSkill(ctx context.Context, rt Runtime, skillCfg runtime.SkillConfig) error
	// Run runs the agent with the given messages and returns output.
	Run(ctx context.Context, rt Runtime, opts ExecOptions, messages []transcript.Message) (*SessionResult, error)
	// Check checks if the agent is available.
	Check(ctx context.Context, rt Runtime) error
	// CheckCredentials checks if the required credentials are set.
	CheckCredentials(ctx context.Context) error
}

// Compile-time interface satisfaction checks for SessionResumer.
var (
	_ SessionResumer = (*ClaudeCodeAgent)(nil)
	_ SessionResumer = (*CopilotAgent)(nil)
	_ SessionResumer = (*QoderCLIAgent)(nil)
	_ SessionResumer = (*CodexAgent)(nil)
	_ SessionResumer = (*KiroAgent)(nil)
	_ SessionResumer = (*OpenCodeAgent)(nil)

	_ RuntimeReleaser = (*CodexAgent)(nil)
	_ RuntimeReleaser = (*CopilotAgent)(nil)
)

// BaseAgent provides common functionality for agents.
// Embedded by specific agent implementations.
type BaseAgent struct {
	Cfg     Config
	Version string
}

// ExitCodeSignalKilled is the ExitCode value in SessionResult when the agent
// process was terminated by a signal (SIGKILL, SIGSEGV, etc.).
// This matches Go's os.ProcessState.ExitCode() behavior on Unix, which returns
// -1 when the process did not exit normally.
const ExitCodeSignalKilled = -1

const (
	agentProviderOpenAI    = "openai"
	agentProviderAnthropic = "anthropic"
)

// NewBaseAgent creates a new BaseAgent with the given config.
// It preserves the resolved config passed from the caller.
func NewBaseAgent(cfg Config) BaseAgent {
	redact.Register(cfg.APIKey)
	redact.RegisterEnv(cfg.EnvVars)
	if cfg.Custom != nil {
		for _, value := range cfg.Custom.Env {
			redact.Register(value)
		}
		redact.RegisterEnv(cfg.Custom.Kwargs)
		if cfg.Custom.HTTP != nil {
			redact.RegisterEnv(cfg.Custom.HTTP.Headers)
		}
	}
	redact.RegisterEnv(cfg.Kwargs)
	if cfg.EnvVars == nil {
		cfg.EnvVars = make(map[string]string)
	}
	cfg.Warnings = slices.Clone(cfg.Warnings)

	return BaseAgent{
		Cfg:     cfg,
		Version: cfg.Version,
	}
}

// Name returns the agent name.
func (a *BaseAgent) Name() string {
	return a.Cfg.Name
}

// SkillPath returns the agent's default skill installation path.
func (a *BaseAgent) SkillPath() string {
	return a.Cfg.SkillPath
}

// CheckCredentials checks if the required credentials are set.
func (a *BaseAgent) CheckCredentials(ctx context.Context) error {
	provider := a.Cfg.RequestedProvider
	if provider == "" {
		provider = a.Cfg.ModelProvider
	}
	switch provider {
	case agentProviderOpenAI:
		a.logCredentialStatus(
			ctx,
			credential.EnvOpenAIAPIKey,
			credential.EnvOpenAIBaseURL,
			"OPENAI_API_KEY not set, agent will rely on existing login state if available",
		)
	case agentProviderAnthropic:
		a.logCredentialStatus(
			ctx,
			credential.EnvAnthropicAPIKey,
			credential.EnvAnthropicBaseURL,
			"ANTHROPIC_API_KEY not set, agent will rely on existing login state if available",
		)
	}

	return nil
}

func (a *BaseAgent) logCredentialStatus(ctx context.Context, credentialEnvName, baseURLEnv, missingMessage string) {
	if a.Cfg.APIKey != "" {
		logging.DebugContextf(ctx, "%s detected for %s (source=agent_config)", credentialEnvName, a.Name())
		if baseURLEnv != "" && a.Cfg.BaseURL != "" {
			logging.DebugContextf(ctx, "%s detected for %s (value: %s, source=agent_config)", baseURLEnv, a.Name(), a.Cfg.BaseURL)
		}
		return
	}
	// Fall back to the current provider's process env for observability only.
	// This does not scan unrelated providers.
	if os.Getenv(credentialEnvName) != "" {
		logging.DebugContextf(ctx, "%s detected for %s (source=process_env)", credentialEnvName, a.Name())
		if baseURLEnv != "" && os.Getenv(baseURLEnv) != "" {
			logging.DebugContextf(ctx, "%s detected for %s (source=process_env)", baseURLEnv, a.Name())
		}
		return
	}
	logging.WarnContextf(ctx, "%s", missingMessage)
}

func (a *BaseAgent) credentialEnvVars(apiKeyEnv, baseURLEnv string) map[string]string {
	envVars := mapsClone(a.Cfg.EnvVars)
	if a.Cfg.APIKey != "" && apiKeyEnv != "" {
		envVars[apiKeyEnv] = a.Cfg.APIKey
	}
	if a.Cfg.BaseURL != "" && baseURLEnv != "" {
		envVars[baseURLEnv] = a.Cfg.BaseURL
	}

	return envVars
}

// installSkillDefault is the fallback skill installer used when an agent does
// not configure its own InstallSkillCmd template. It installs the skill source
// under a.Cfg.SkillPath (or the caller-supplied target). Defined on BaseAgent
// so both CLIAgent and CustomAgent share it via embedding, without making
// CustomAgent inherit the rest of CLIAgent.
func (a *BaseAgent) installSkillDefault(ctx context.Context, rt Runtime, skillCfg runtime.SkillConfig) error {
	target := skillCfg.Target
	if target == "" && a.Cfg.SkillPath != "" {
		target = filepath.Join(a.Cfg.SkillPath, skillCfg.DirName())
	}
	return installSkill(ctx, rt, skillCfg.Source, target, skillCfg.Include, skillCfg.Exclude)
}

func persistRuntimeArtifact(ctx context.Context, rt Runtime, targetPath, content string) error {
	f, err := os.CreateTemp("", "skill-up-artifact-*")
	if err != nil {
		return fmt.Errorf("create temp artifact file: %w", err)
	}
	tmpPath := f.Name()
	defer os.Remove(tmpPath) //nolint:errcheck

	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp artifact file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp artifact file: %w", err)
	}
	if err := rt.UploadFile(ctx, tmpPath, targetPath); err != nil {
		return fmt.Errorf("upload %s: %w", targetPath, err)
	}
	return nil
}

func persistSessionArtifact(ctx context.Context, rt Runtime, artifactDir, targetPath, content string) (string, error) {
	if artifactDir != "" {
		return writeLocalArtifact(artifactDir, filepath.Base(targetPath), content)
	}
	if err := persistRuntimeArtifact(ctx, rt, targetPath, redact.Content(content)); err != nil {
		return "", err
	}
	return targetPath, nil
}

func writeLocalArtifact(artifactDir, fileName, content string) (string, error) {
	if redact.Text(fileName) != fileName {
		return "", errors.New("artifact name contains a credential")
	}
	safe, err := redact.Artifact([]byte(content))
	if err != nil {
		return "", err
	}
	path := filepath.Join(artifactDir, filepath.Base(fileName))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("create artifact directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("write artifact file %s: %w", path, err)
	}
	if _, err := f.Write(safe); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("write artifact file %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close artifact file %s: %w", path, err)
	}
	return path, nil
}

func downloadSessionArtifact(ctx context.Context, rt Runtime, artifactDir, sessionFilePath string) (artifactPath, registeredPath string, cleanup func(), ok bool) {
	noop := func() {}
	tempDir, err := os.MkdirTemp("", "skill-up-session-*")
	if err != nil {
		return "", "", noop, false
	}
	cleanup = func() { _ = os.RemoveAll(tempDir) }
	staged := filepath.Join(tempDir, filepath.Base(sessionFilePath))
	if err := rt.DownloadFile(ctx, sessionFilePath, staged); err != nil {
		cleanup()
		return "", "", noop, false
	}
	if err := redact.File(staged); err != nil {
		cleanup()
		return "", "", noop, false
	}
	if artifactDir == "" {
		return staged, sessionFilePath, cleanup, true
	}
	defer cleanup()
	data, err := os.ReadFile(staged)
	if err != nil {
		return "", "", noop, false
	}
	artifactPath, err = writeLocalArtifact(artifactDir, filepath.Base(sessionFilePath), string(data))
	return artifactPath, "", noop, err == nil
}

func (a *BaseAgent) mergeExecOptionsEnv(ctx context.Context, opts ExecOptions, envVars map[string]string, attrs map[string]string) ExecOptions {
	merged := map[string]string{}
	maps.Copy(merged, envVars)
	maps.Copy(merged, opts.Env)
	redact.RegisterEnv(merged)
	maps.Copy(merged, observability.AgentEnv(ctx, merged, attrs))
	opts.Env = merged
	return opts
}

// probeAndMergePATH runs probeCmd against rt and merges the literal result
// into rt's env baseline under key "PATH". Each agent's Install calls this
// with its own probeCmd (e.g. claudeCodeExecPathProbeCmd) so the resolved
// PATH covers the directories where that agent's binaries actually live.
//
// On probe failure the runtime's default PATH stands and a warning is
// logged; the install command still runs (its own bootstrap, if any, may
// still succeed).
func (a *BaseAgent) probeAndMergePATH(ctx context.Context, rt Runtime, probeCmd string) {
	res, err := rt.Exec(ctx, probeCmd, ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		logging.WarnContextf(ctx, "agent %s: PATH probe failed (err=%v exit=%d); using runtime default PATH", a.Name(), err, res.ExitCode)
		return
	}
	path := strings.TrimSpace(res.Stdout)
	if path == "" {
		return
	}
	rt.MergeEnv(map[string]string{"PATH": path})
}

func (a *BaseAgent) buildAgentObservabilityAttrs(extra map[string]string) map[string]string {
	attrs := mapsClone(extra)
	if attrs == nil {
		attrs = make(map[string]string)
	}
	if a.Name() != "" {
		attrs["skill_up.engine"] = a.Name()
	}
	if a.Cfg.Protocol != "" {
		attrs["skill_up.protocol.applied"] = a.Cfg.Protocol
	}
	if a.Cfg.ModelProvider != "" {
		attrs["skill_up.provider.applied"] = a.Cfg.ModelProvider
	}
	if a.Cfg.RequestedProvider != "" {
		attrs["skill_up.provider.requested"] = a.Cfg.RequestedProvider
	}
	// Cfg.ModelName is the materialized id: ResolveAdapterConfig dispatched the
	// engine-specific materialization before the adapter was built.
	if model := strings.TrimSpace(a.Cfg.ModelName); model != "" {
		attrs["skill_up.model"] = formatAgentModel(a.Cfg.ModelProvider, model)
		attrs["skill_up.model.applied"] = formatAgentModel(a.Cfg.ModelProvider, model)
	}
	if a.Cfg.RequestedModelName != "" {
		attrs["skill_up.model.requested"] = formatAgentModel(a.Cfg.RequestedProvider, a.Cfg.RequestedModelName)
	}
	return attrs
}

func (a *BaseAgent) annotateSessionResult(result *SessionResult) {
	if result == nil {
		return
	}
	if result.Engine == "" {
		result.Engine = a.Name()
	}
	result.AppliedProtocol = a.Cfg.Protocol
	result.RequestedProvider = a.Cfg.RequestedProvider
	result.AppliedProvider = a.Cfg.ModelProvider
	result.RequestedModel = a.Cfg.RequestedModelName
	result.AppliedModel = strings.TrimSpace(a.Cfg.ModelName)
	for _, warning := range a.Cfg.Warnings {
		result.Warnings = appendUniqueWarning(result.Warnings, warning)
	}
	redactSessionResult(result)
}

func formatAgentModel(provider, model string) string {
	if provider == "" {
		return model
	}
	if model == "" {
		return provider
	}
	// A materialized id already carries the provider; do not prefix it again.
	if strings.HasPrefix(model, provider+"/") {
		return model
	}
	return provider + "/" + model
}

func versionedPackage(packageName, version string) string {
	version = strings.TrimSpace(version)
	if version == "" {
		return packageName
	}
	return packageName + "@" + version
}

func installedVersionGuard(binary, version string) string {
	expected := normalizedConfiguredVersion(version)
	if expected == "" {
		return ""
	}
	return "if command -v " + binary + " >/dev/null 2>&1 && " + binary +
		" --version 2>&1 | grep -Eq " + shellQuote(`(^|[^0-9A-Za-z])v?`+regexp.QuoteMeta(expected)+`([^0-9A-Za-z.+-]|$)`) + "; then exit 0; fi"
}

// shellQuote quotes a string for safe POSIX shell usage. Agent commands are
// always composed for and executed by bash (via the Node/nvm bootstrap), so
// POSIX quoting is correct even when skill-up itself runs on a Windows host.
// It delegates to internal/shellquote so the project keeps a single quoting
// implementation.
func shellQuote(s string) string {
	return shellquote.QuotePOSIX(s)
}

// BuildInstructionFromMessages converts messages to a single instruction string.
// This is a fallback for agents that don't support structured input.
func BuildInstructionFromMessages(messages []transcript.Message) string {
	if len(messages) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, msg := range messages {
		if msg.Role == transcript.RoleUser {
			sb.WriteString(msg.Content)
			sb.WriteString("\n\n")
		}
	}
	return strings.TrimSpace(sb.String())
}
