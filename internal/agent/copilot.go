package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

// CopilotAgent runs the GitHub Copilot CLI in a non-interactive session.
type CopilotAgent struct{ CLIAgent }

const (
	copilotEngineName        = "copilot"
	copilotPackage           = "@github/copilot"
	copilotBinary            = "copilot"
	copilotDefaultVersion    = "1.0.126"
	copilotVersionCmd        = "copilot --version"
	copilotRunArtifactPrefix = ".skill-up-copilot-"
	copilotProviderBaseURL   = "COPILOT_PROVIDER_BASE_URL"
	copilotProviderType      = "COPILOT_PROVIDER_TYPE"
	copilotProviderAPIKey    = "COPILOT_PROVIDER_API_KEY"
	copilotModelEnv          = "COPILOT_MODEL"
	copilotNullJSON          = "null"
	// copilotEnvScanExitNoHashTool is the scan script's exit code when the
	// target shell has no SHA-256 tool, so the caller can fail closed with a
	// configuration error instead of silently finding no secret names.
	copilotEnvScanExitNoHashTool = 97
	copilotEnvScanExitNoPrintenv = 98
	copilotEnvScanMarker         = "# skill-up: copilot env name scan"
	copilotEnvScanBYOKLine       = "SKILL_UP_COPILOT_BYOK"
	copilotEnvScanNamePrefix     = "SKILL_UP_COPILOT_SECRET_ENV:"
	// Copilot takes the prompt as one argv element (-p). Linux caps a single
	// argument at MAX_ARG_STRLEN = 32 pages = 128 KiB on a 4 KiB-page kernel;
	// 120 KiB leaves headroom for the shell's quoting around it and fails with
	// a clear error instead of an E2BIG from exec.
	//
	// `copilot --help` (1.0.126) offers no way to keep the prompt out of argv:
	// there is no --prompt-file, and "piped stdin is context" rather than the
	// prompt, so -p is the only prompt entry point. deliverPrompt's file mode
	// only swaps shell quoting for `-p "$(cat <file>)"`, which still expands
	// into one argv element, so the limit is enforced for both delivery modes.
	copilotMaxPromptBytes = 120 * 1024
)

const copilotExecPathProbeCmd = `printf '%s' "$HOME/.local/bin:$HOME/.nvm/current/bin:$PATH"`

// copilotMissingCLIHint explains the most common cause of a missing `copilot`:
// the GitHub Action pins a runner image that predates the built-in Copilot
// engine. The repo has to rebuild and republish that image; this PR only makes
// the failure explicit and early instead of a late runtime crash.
const copilotMissingCLIHint = "the pinned runner image may not include the Copilot CLI; " +
	"rebuild it from action/Dockerfile or install @github/copilot"

const copilotProvidersConfigProbe = `providers="${COPILOT_PROVIDERS_CONFIG:-}"
if [ -z "$providers" ]; then
  base="${COPILOT_HOME:-}"
  [ -n "$base" ] || base="${HOME:-}/.copilot"
  providers="$base/providers.json"
fi
if [ -f "$providers" ]; then printf '%s' "$providers"; fi`

var copilotVersionRegexp = regexp.MustCompile(
	`GitHub Copilot CLI\s+v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)\.?`,
)

type copilotRuntimeMCP struct {
	owner   *CopilotAgent
	servers []runtime.MCPServerConfig
}

var copilotMCPByRuntime = struct {
	sync.Mutex

	entries map[string]copilotRuntimeMCP
}{entries: make(map[string]copilotRuntimeMCP)}

func copilotRuntimeKey(rt Runtime) string {
	if v := reflect.ValueOf(rt); v.Kind() == reflect.Pointer {
		return fmt.Sprintf("%T@%x:%s", rt, v.Pointer(), rt.Workspace())
	}
	return rt.Workspace()
}

// NewCopilotAgent creates a GitHub Copilot CLI adapter.
func NewCopilotAgent(cfg Config) *CopilotAgent {
	if cfg.Name == "" {
		cfg.Name = agentkind.Copilot
	}
	if cfg.CheckCmd == "" {
		cfg.CheckCmd = "command -v " + copilotBinary
	}
	if cfg.VersionCmd == "" {
		cfg.VersionCmd = copilotVersionCmd
	}
	if cfg.SkillPath == "" {
		cfg.SkillPath = ".github/skills"
	}
	return &CopilotAgent{CLIAgent: CLIAgent{BaseAgent: NewBaseAgent(cfg)}}
}

func detectCopilotAgent(cfg Config) (Agent, error) {
	if cfg.Custom != nil {
		return nil, errors.New(agentkind.CopilotCustomConflict)
	}
	return NewCopilotAgent(cfg), nil
}

// Install installs the pinned GitHub Copilot CLI when the requested version is absent.
//
//nolint:dupl // each agent Install shares the same probe→merge→exec lifecycle; the deltas (probe const, default install cmd) are pulled out, leaving the orchestration intentionally similar.
func (a *CopilotAgent) Install(ctx context.Context, rt Runtime) error {
	a.probeAndMergePATH(ctx, rt, copilotExecPathProbeCmd)

	opts := ExecOptions{Cwd: "/"}
	opts = a.mergeExecOptionsEnv(ctx, opts, nil, nil)
	installCmd := a.Cfg.InstallCmd
	if installCmd == "" {
		installCmd = defaultCopilotInstallCmdForVersion(a.Cfg.Version)
	}
	result, err := rt.Exec(ctx, installCmd, opts)
	if err != nil {
		return fmt.Errorf("install failed: %w", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("install failed: %w: %s", ErrAgentInstallFailed, result.Stderr)
	}
	return nil
}

func installedCopilotVersionGuard(version string) string {
	expected := normalizedConfiguredVersion(version)
	if expected == "" {
		expected = copilotDefaultVersion
	}
	pattern := `(^|[[:space:]])v?` + regexp.QuoteMeta(expected) + `\.?([[:space:]]|$)`
	return "if command -v copilot >/dev/null 2>&1 && copilot --version 2>&1 | grep -Eq " +
		shellQuote(pattern) + "; then exit 0; fi"
}

func defaultCopilotInstallCmdForVersion(version string) string {
	if strings.TrimSpace(version) == "" {
		version = copilotDefaultVersion
	}
	lines := []string{"set -e", installedCopilotVersionGuard(version)}
	lines = append(lines, nodeBootstrapLines(agentNodeDefaultVersion)...)
	lines = append(lines, "npm install -g --include=optional "+shellQuote(versionedPackage(copilotPackage, version)))
	return strings.Join(lines, "\n")
}

// InspectRuntime normalizes Copilot's trailing period in its version banner.
func (a *CopilotAgent) InspectRuntime(ctx context.Context, rt Runtime) (RuntimeObservation, error) {
	versionCmd := a.Cfg.VersionCmd
	if versionCmd == "" {
		versionCmd = copilotVersionCmd
	}
	result, err := rt.Exec(ctx, versionCmd, a.mergeExecOptionsEnv(ctx, ExecOptions{}, nil, nil))
	if err != nil {
		return RuntimeObservation{}, fmt.Errorf("version check failed: %w; %s", err, copilotMissingCLIHint)
	}
	if result.ExitCode != 0 {
		return RuntimeObservation{}, fmt.Errorf(
			"version check failed for %s (exit %d): %s; %s",
			a.Name(), result.ExitCode, result.Stderr, copilotMissingCLIHint,
		)
	}
	output := result.Stdout + "\n" + result.Stderr
	detected := ""
	if match := copilotVersionRegexp.FindStringSubmatch(output); len(match) == 2 && agentkind.IsExactVersion(match[1]) {
		detected = match[1]
	}
	if detected == "" {
		detected = normalizeVersionOutput(output)
	}
	if detected == "" {
		if normalizedConfiguredVersion(a.Cfg.Version) != "" {
			return RuntimeObservation{}, fmt.Errorf("version check for %s returned no version", a.Name())
		}
		return RuntimeObservation{}, nil
	}
	if expected := normalizedConfiguredVersion(a.Cfg.Version); expected != "" && detected != expected {
		return RuntimeObservation{}, fmt.Errorf("agent %s version mismatch: found %s, want %s", a.Name(), detected, expected)
	}
	return RuntimeObservation{Version: detected}, nil
}

// CheckCredentials reports Copilot's BYOK variables without requiring them:
// the CLI may use a runtime-local GitHub login instead.
func (a *CopilotAgent) CheckCredentials(ctx context.Context) error {
	a.logCredentialStatus(
		ctx,
		copilotProviderAPIKey,
		copilotProviderBaseURL,
		"COPILOT_PROVIDER_API_KEY not set, copilot will rely on existing GitHub login state if available",
	)
	return nil
}

// InstallMCP records Copilot's per-session MCP configuration for the runtime.
// Nothing is written to the user's Copilot configuration.
func (a *CopilotAgent) InstallMCP(_ context.Context, rt Runtime, mcpCfg runtime.MCPConfig) error {
	key := copilotRuntimeKey(rt)
	copilotMCPByRuntime.Lock()
	defer copilotMCPByRuntime.Unlock()

	if len(mcpCfg.Servers) == 0 {
		if current, ok := copilotMCPByRuntime.entries[key]; ok && current.owner != a {
			return nil
		}
		delete(copilotMCPByRuntime.entries, key)
		return nil
	}
	if _, err := copilotMCPConfigJSON(mcpCfg.Servers); err != nil {
		return err
	}
	servers := make([]runtime.MCPServerConfig, len(mcpCfg.Servers))
	for i, server := range mcpCfg.Servers {
		servers[i] = server
		servers[i].Args = append([]string(nil), server.Args...)
		servers[i].Env = maps.Clone(server.Env)
		servers[i].Headers = maps.Clone(server.Headers)
		servers[i].HeaderEnv = maps.Clone(server.HeaderEnv)
	}
	copilotMCPByRuntime.entries[key] = copilotRuntimeMCP{owner: a, servers: servers}
	return nil
}

func copilotMCPForRuntime(rt Runtime) []runtime.MCPServerConfig {
	copilotMCPByRuntime.Lock()
	defer copilotMCPByRuntime.Unlock()
	current := copilotMCPByRuntime.entries[copilotRuntimeKey(rt)]
	servers := make([]runtime.MCPServerConfig, len(current.servers))
	for i, server := range current.servers {
		servers[i] = server
		servers[i].Args = append([]string(nil), server.Args...)
		servers[i].Env = maps.Clone(server.Env)
		servers[i].Headers = maps.Clone(server.Headers)
		servers[i].HeaderEnv = maps.Clone(server.HeaderEnv)
	}
	return servers
}

// ReleaseRuntime drops the per-runtime MCP configuration once its case ends.
func (a *CopilotAgent) ReleaseRuntime(rt Runtime) {
	copilotMCPByRuntime.Lock()
	defer copilotMCPByRuntime.Unlock()
	delete(copilotMCPByRuntime.entries, copilotRuntimeKey(rt))
}

type copilotMCPFile struct {
	MCPServers map[string]copilotMCPServer `json:"mcpServers"`
}

type copilotMCPServer struct {
	Type    string            `json:"type"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Tools   []string          `json:"tools"`
}

func copilotMCPConfigJSON(servers []runtime.MCPServerConfig) ([]byte, error) {
	file := copilotMCPFile{MCPServers: make(map[string]copilotMCPServer, len(servers))}
	for _, server := range servers {
		if server.Name == "" {
			return nil, errors.New("copilot MCP server name is required")
		}
		entry, err := copilotMCPServerEntry(server)
		if err != nil {
			return nil, err
		}
		file.MCPServers[server.Name] = entry
	}
	data, err := json.Marshal(file)
	if err != nil {
		return nil, fmt.Errorf("encode copilot MCP config: %w", err)
	}
	return data, nil
}

func copilotMCPServerEntry(server runtime.MCPServerConfig) (copilotMCPServer, error) {
	entry := copilotMCPServer{Tools: []string{"*"}}
	switch server.Transport {
	case mcpTransportStdio:
		if server.Command == "" {
			return entry, fmt.Errorf("mcp server %q stdio transport requires command", server.Name)
		}
		entry.Type = "local"
		entry.Command = server.Command
		entry.Args = append([]string(nil), server.Args...)
		entry.Env = maps.Clone(server.Env)
	case "", mcpTransportHTTP:
		endpoint, err := copilotMCPExpandEnv(server.Endpoint, server.Env)
		if err != nil {
			return entry, fmt.Errorf("mcp server %q endpoint is invalid: %w", server.Name, err)
		}
		if endpoint == "" {
			return entry, fmt.Errorf("mcp server %q http transport requires endpoint", server.Name)
		}
		headers, err := copilotMCPHeaders(server)
		if err != nil {
			return entry, err
		}
		entry.Type = "http"
		entry.URL = endpoint
		entry.Headers = headers
	default:
		return entry, fmt.Errorf("mcp server %q transport %q is not supported by %s", server.Name, server.Transport, copilotEngineName)
	}
	return entry, nil
}

func copilotMCPHeaders(server runtime.MCPServerConfig) (map[string]string, error) {
	headers := make(map[string]string, len(server.Headers))
	for key, value := range server.Headers {
		header, err := copilotMCPExpandEnv(value, server.Env)
		if err != nil {
			return nil, fmt.Errorf("mcp server %q header %q is invalid: %w", server.Name, key, err)
		}
		headers[key] = header
	}
	for key, envName := range server.HeaderEnv {
		if _, exists := headers[key]; exists {
			continue
		}
		value, ok := server.Env[envName]
		if !ok {
			return nil, fmt.Errorf("mcp server %q header %q environment variable %q is unavailable", server.Name, key, envName)
		}
		headers[key] = value
	}
	if len(headers) == 0 {
		return nil, nil
	}
	return headers, nil
}

func copilotMCPExpandEnv(value string, env map[string]string) (string, error) {
	if name, ok := wholeShellEnvRef(value); ok {
		resolved, exists := env[name]
		if !exists || resolved == "" {
			return "", fmt.Errorf("referenced environment variable %s is not set", name)
		}
		return resolved, nil
	}
	if !validShellEnvRefSyntax(value) {
		return "", fmt.Errorf("invalid environment variable reference %q", value)
	}
	var missing []string
	resolved := shellEnvRefPattern.ReplaceAllStringFunc(value, func(match string) string {
		name := shellEnvRefPattern.FindStringSubmatch(match)[1]
		envValue, ok := env[name]
		if !ok || envValue == "" {
			missing = append(missing, name)
			return match
		}
		return envValue
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("referenced environment variable %s is not set", strings.Join(missing, ", "))
	}
	return resolved, nil
}

// Run executes a batch prompt in a new Copilot CLI session.
func (a *CopilotAgent) Run(ctx context.Context, rt Runtime, opts ExecOptions, messages []transcript.Message) (*SessionResult, error) {
	return a.execute(ctx, rt, opts, BuildInstructionFromMessages(messages), "")
}

// RunTurn resumes the exact Copilot session returned by the previous turn.
func (a *CopilotAgent) RunTurn(ctx context.Context, rt Runtime, opts ExecOptions, message transcript.Message, sessionID string) (*SessionResult, error) {
	return a.execute(ctx, rt, opts, message.Content, sessionID)
}

// RequiresSessionIDForNextTurn prevents accidentally resuming an unrelated session.
func (*CopilotAgent) RequiresSessionIDForNextTurn() bool { return true }

// ReturnsIncrementalSessionResults reports that Copilot emits only the current turn.
func (*CopilotAgent) ReturnsIncrementalSessionResults() bool { return true }

func (a *CopilotAgent) copilotRunEnvVars() map[string]string {
	envVars := a.credentialEnvVars(copilotProviderAPIKey, copilotProviderBaseURL)
	if a.usesCopilotProviderEnv(nil) {
		envVars[copilotProviderType] = "openai"
		if model := strings.TrimSpace(a.Cfg.ModelName); model != "" {
			envVars[copilotModelEnv] = model
		}
	}
	return envVars
}

func (a *CopilotAgent) usesCopilotProviderEnv(env map[string]string) bool {
	if strings.TrimSpace(a.Cfg.BaseURL) != "" || strings.TrimSpace(a.Cfg.APIKey) != "" {
		return true
	}
	if env != nil && (strings.TrimSpace(env[copilotProviderBaseURL]) != "" || strings.TrimSpace(env[copilotProviderAPIKey]) != "") {
		return true
	}
	if strings.TrimSpace(os.Getenv(copilotProviderBaseURL)) != "" || strings.TrimSpace(os.Getenv(copilotProviderAPIKey)) != "" {
		return true
	}
	if a.Cfg.EnvVars == nil {
		return false
	}
	return a.Cfg.EnvVars[copilotProviderBaseURL] != "" || a.Cfg.EnvVars[copilotProviderAPIKey] != ""
}

// copilotCredentialPlan carries the credential decision for one run: whether
// BYOK mode applies, and which variable names must stay out of tool shells.
type copilotCredentialPlan struct {
	byok           bool
	secretEnvNames []string
}

func (a *CopilotAgent) copilotChatCommand(usagePath, mcpPath, sessionID string, plan copilotCredentialPlan) string {
	// Copilot headless runs auto-approve tools, matching the other built-in
	// engines behind an isolated runtime. --allow-all-tools is not a sandbox
	// boundary: Copilot still executes shell commands it classifies as
	// read-only even without an allow rule. Run untrusted skills under Docker
	// or OpenSandbox rather than relying on tool approval.
	cmd := "copilot --output-format json --no-auto-update --allow-all-tools --no-color"
	if plan.byok && len(plan.secretEnvNames) > 0 {
		// Keep every environment variable carrying the resolved BYOK key out of
		// tool shells and MCP server environments, not just the canonical name.
		cmd += " --secret-env-vars=" + strings.Join(plan.secretEnvNames, ",")
	}
	if mcpPath != "" {
		cmd += " --additional-mcp-config " + shellQuote("@"+mcpPath)
	}
	if !plan.byok && strings.TrimSpace(a.Cfg.ModelName) != "" {
		cmd += " --model " + shellQuote(strings.TrimSpace(a.Cfg.ModelName))
	}
	if sessionID != "" {
		cmd += " --resume " + shellQuote(sessionID)
	}
	cmd += " --usage-output-file " + shellQuote(usagePath)
	return cmd
}

func (a *CopilotAgent) copilotSecretValues(env map[string]string) []string {
	values := []string{a.Cfg.APIKey, a.Cfg.EnvVars[copilotProviderAPIKey], os.Getenv(copilotProviderAPIKey), env[copilotProviderAPIKey]}
	for _, name := range a.copilotSecretEnvCandidates() {
		if name != copilotProviderAPIKey {
			values = append(values, os.Getenv(name), env[name])
		}
	}
	seen := make(map[string]struct{}, len(values))
	unique := values[:0]
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	return unique
}

// copilotSecretEnvNames returns every environment variable name that carries a
// resolved BYOK secret value, and whether the run is in BYOK mode. It looks at
// the merged opts.Env (which includes overrides), the host process
// environment, and the runtime environment (environment.env / runtime config),
// so neither a synonym nor a credential that only the runtime baseline holds
// is left unprotected.
func (a *CopilotAgent) copilotSecretEnvNames(ctx context.Context, rt Runtime, opts ExecOptions) ([]string, bool, error) {
	secrets := a.copilotSecretValues(opts.Env)
	candidates := a.copilotSecretEnvCandidates()
	names := make(map[string]struct{})
	for name, value := range opts.Env {
		if value != "" && slices.Contains(secrets, value) {
			names[name] = struct{}{}
		}
	}
	for _, name := range candidates {
		if value := os.Getenv(name); value != "" && slices.Contains(secrets, value) {
			names[name] = struct{}{}
		}
	}
	// Always scan. Go-side knowledge cannot rule out a credential that only the
	// runtime baseline holds, so a "Go says no BYOK" early exit would reintroduce
	// the fail-open gap. The scan itself returns before probing for a hash tool
	// when it finds no BYOK variable, so a login-mode run costs one extra shell
	// round trip and nothing else.
	scan, err := copilotRuntimeSecretEnvNames(ctx, rt, opts, secrets, candidates)
	if err != nil {
		return nil, false, err
	}
	for _, name := range scan.names {
		names[name] = struct{}{}
	}
	byok := scan.byok || a.usesCopilotProviderEnv(opts.Env)
	if !byok {
		// Login mode: the CLI reads no BYOK variables, so nothing needs to be
		// stripped from tool or MCP environments.
		return nil, false, nil
	}
	if len(names) == 0 {
		// BYOK by endpoint with no locally known key value (for example a proxy
		// that injects the credential) still needs the canonical name hidden, so
		// a stray inherited key cannot reach tool shells. This only names the
		// canonical variable; it never widens the list.
		names[copilotProviderAPIKey] = struct{}{}
	}
	sorted := slices.Sorted(maps.Keys(names))
	for _, name := range sorted {
		if !shellEnvNamePattern.MatchString(name) {
			return nil, false, fmt.Errorf(
				"copilot: environment variable name %q cannot be passed to --secret-env-vars; it must match %s",
				name, shellEnvNamePattern.String(),
			)
		}
	}
	return sorted, byok, nil
}

// copilotSecretEnvCandidates lists the names that can carry a model API key for
// Copilot BYOK: the canonical Copilot variable, the generic OpenAI/Anthropic
// key names, and the configured provider alias.
func (a *CopilotAgent) copilotSecretEnvCandidates() []string {
	candidates := []string{copilotProviderAPIKey, "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}
	for _, provider := range []string{a.Cfg.RequestedProvider, a.Cfg.ModelProvider} {
		if name := strings.ToUpper(strings.TrimSpace(provider)) + "_API_KEY"; provider != "" && name != "_API_KEY" {
			candidates = append(candidates, name)
		}
	}
	slices.Sort(candidates)
	return slices.Compact(candidates)
}

// copilotEnvScanScript builds the target-shell scan. It decides BYOK mode first
// (from the candidate names, which include values only the runtime baseline may
// hold), prints the mode marker, then requires a hash tool and reports only the
// variable names whose digest matches a resolved secret. Values never leave the
// shell.
func copilotEnvScanScript(secrets, candidateNames []string) string {
	digests := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		sum := sha256.Sum256([]byte(secret))
		digests = append(digests, hex.EncodeToString(sum[:]))
	}
	var script strings.Builder
	// BYOK is decided inside the target shell: a credential may exist only in
	// the runtime baseline (environment.env), which the adapter cannot read
	// from Go. The mode marker is printed before any hashing so login-mode runs
	// need no hash tool at all. Once BYOK is confirmed, a missing hash tool
	// must fail closed rather than silently match nothing.
	script.WriteString(copilotEnvScanMarker + `
if ! command -v printenv >/dev/null 2>&1; then
  printf '%s\n' 'copilot credential isolation requires printenv in the target shell' >&2
  exit ` + strconv.Itoa(copilotEnvScanExitNoPrintenv) + `
fi
byok=0
for n in`)
	for _, name := range candidateNames {
		script.WriteString(" " + shellQuote(name))
	}
	script.WriteString(`; do
  v=$(printenv "$n" 2>/dev/null) || continue
  [ -n "$v" ] || continue
  byok=1
done
if [ "$byok" = 1 ]; then printf '%s\n' '` + copilotEnvScanBYOKLine + `'; else exit 0; fi
if command -v sha256sum >/dev/null 2>&1; then hash_tool=sha256sum
elif command -v shasum >/dev/null 2>&1; then hash_tool=shasum
elif command -v openssl >/dev/null 2>&1; then hash_tool=openssl
else
  printf '%s\n' 'copilot credential isolation requires sha256sum, shasum -a 256, or openssl dgst -sha256 in the target shell' >&2
  exit ` + strconv.Itoa(copilotEnvScanExitNoHashTool) + `
fi
h() {
  case "$hash_tool" in
    sha256sum) sha256sum | cut -d' ' -f1 ;;
    shasum) shasum -a 256 | cut -d' ' -f1 ;;
    *) openssl dgst -sha256 -r | cut -d' ' -f1 ;;
  esac
}
basis=''
for d in`)
	for _, digest := range digests {
		script.WriteString(" " + shellQuote(digest))
	}
	script.WriteString(`; do basis="${basis:+$basis|}$d"; done
# The credential may exist only in the runtime environment, under a known
# provider name. Add its digest to the basis so a synonym under an arbitrary
# key is still found. Only digests are compared here; no value is printed.
for n in`)
	for _, name := range candidateNames {
		script.WriteString(" " + shellQuote(name))
	}
	script.WriteString(`; do
  v=$(printenv "$n" 2>/dev/null) || continue
  [ -n "$v" ] || continue
  d=$(printf '%s' "$v" | h)
  [ -n "$d" ] || continue
  basis="${basis:+$basis|}$d"
done
[ -n "$basis" ] || exit 0
env | cut -d= -f1 | sort -u | while IFS= read -r n; do
  [ -n "$n" ] || continue
  v=$(printenv "$n" 2>/dev/null) || continue
  [ -n "$v" ] || continue
  d=$(printf '%s' "$v" | h)
  [ -n "$d" ] || continue
  for want in $(printf '%s' "$basis" | tr '|' ' '); do
    if [ "$d" = "$want" ]; then printf '%s%s\n' '` + copilotEnvScanNamePrefix + `' "$n"; break; fi
  done
done
`)
	return script.String()
}

type copilotEnvScan struct {
	names []string
	byok  bool
}

// copilotRuntimeSecretEnvNames asks the target shell which environment variables
// hold exactly a resolved secret, and whether the run is in BYOK mode. Working
// inside the target shell is deliberate: a credential may exist only in the
// runtime baseline (environment.env), which the adapter cannot read from Go,
// yet the CLI and its tool shells do see it. The script therefore decides
// BYOK itself from the candidate names and never prints a value — only names
// and a mode marker — so the secret never appears in a docker exec argv or
// process listing.
func copilotRuntimeSecretEnvNames(ctx context.Context, rt Runtime, opts ExecOptions, secrets, candidateNames []string) (copilotEnvScan, error) {
	if rt == nil {
		return copilotEnvScan{}, nil
	}
	for _, name := range candidateNames {
		if !shellEnvNamePattern.MatchString(name) {
			return copilotEnvScan{}, fmt.Errorf(
				"copilot: credential environment name %q cannot be scanned; it must match %s",
				name, shellEnvNamePattern.String(),
			)
		}
	}
	script := copilotEnvScanScript(secrets, candidateNames)
	// Run with the CLI's own options so the scan sees opts.Env overrides on top
	// of the runtime baseline, exactly as Copilot will.
	result, err := rt.Exec(ctx, script, opts)
	if err != nil {
		return copilotEnvScan{}, fmt.Errorf("detect copilot secret environment names: %w", err)
	}
	if result.ExitCode != 0 {
		if result.ExitCode == copilotEnvScanExitNoHashTool {
			return copilotEnvScan{}, fmt.Errorf(
				"copilot: cannot isolate the model credential: %s", strings.TrimSpace(result.Stderr),
			)
		}
		if result.ExitCode == copilotEnvScanExitNoPrintenv {
			return copilotEnvScan{}, fmt.Errorf(
				"copilot: cannot isolate the model credential: %s", strings.TrimSpace(result.Stderr),
			)
		}
		return copilotEnvScan{}, fmt.Errorf("detect copilot secret environment names: exit %d: %s", result.ExitCode, strings.TrimSpace(result.Stderr))
	}
	scan := copilotEnvScan{}
	for line := range strings.SplitSeq(result.Stdout, "\n") {
		switch {
		case strings.TrimSpace(line) == copilotEnvScanBYOKLine:
			scan.byok = true
		case strings.HasPrefix(line, copilotEnvScanNamePrefix):
			scan.names = append(scan.names, strings.TrimPrefix(line, copilotEnvScanNamePrefix))
		}
	}
	names := scan.names
	slices.Sort(names)
	scan.names = slices.Compact(names)
	return scan, nil
}

func (a *CopilotAgent) checkCopilotEndpointOverride(env map[string]string) error {
	type source struct {
		name  string
		value string
	}
	sources := []source{
		{"resolved evaluation endpoint", strings.TrimSpace(a.Cfg.BaseURL)},
		{"run environment", strings.TrimSpace(env[copilotProviderBaseURL])},
		{"host environment", strings.TrimSpace(os.Getenv(copilotProviderBaseURL))},
	}
	var seen []source
	for _, src := range sources {
		if src.value == "" {
			continue
		}
		for _, prior := range seen {
			if prior.value != src.value {
				return fmt.Errorf(
					"copilot: %s %s=%q conflicts with the %s %q; remove the override so the evaluation endpoint is not silently ignored",
					src.name, copilotProviderBaseURL, src.value, prior.name, prior.value,
				)
			}
		}
		seen = append(seen, src)
	}
	return nil
}

func (a *CopilotAgent) checkCopilotProvidersConfig(ctx context.Context, rt Runtime, opts ExecOptions) error {
	if strings.TrimSpace(opts.Env[copilotProviderBaseURL]) == "" {
		return nil
	}
	// Probe with the same options Copilot runs with; the CLI reads its
	// providers config from opts.Env, so an empty environment would miss a
	// COPILOT_PROVIDERS_CONFIG/COPILOT_HOME/HOME override passed by the caller.
	result, err := rt.Exec(ctx, copilotProvidersConfigProbe, opts)
	if err != nil {
		return fmt.Errorf("check copilot provider config: %w", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("check copilot provider config: exit %d: %s", result.ExitCode, strings.TrimSpace(result.Stderr))
	}
	if path := strings.TrimSpace(result.Stdout); path != "" {
		return fmt.Errorf(
			"copilot: explicit endpoint %s conflicts with inherited providers config %s; remove that file or unset the endpoint",
			copilotProviderBaseURL, path,
		)
	}
	return nil
}

// checkCopilotPromptSize rejects prompts that cannot be passed as one argv
// element, before any runtime work starts. It applies to inline and file
// delivery alike, and to new and resumed sessions, because -p is the only
// prompt entry point in Copilot CLI 1.0.126.
func checkCopilotPromptSize(prompt string) error {
	if len(prompt) <= copilotMaxPromptBytes {
		return nil
	}
	return fmt.Errorf(
		"copilot prompt is %d bytes, exceeding the Copilot CLI arity-safe limit of %d bytes; "+
			"the prompt is passed as one argv element (-p) and file delivery still expands it into argv, "+
			"so split the eval into smaller cases",
		len(prompt), copilotMaxPromptBytes,
	)
}

// prepareCopilotCredentials resolves the secret values, the environment names
// that carry them, and rejects endpoint overrides that would bypass the
// evaluation endpoint or shadow it with an inherited providers.json.
func (a *CopilotAgent) prepareCopilotCredentials(ctx context.Context, rt Runtime, opts ExecOptions) (secrets, secretEnvNames []string, byok bool, err error) {
	if err := a.checkCopilotEndpointOverride(opts.Env); err != nil {
		return nil, nil, false, err
	}
	secrets = a.copilotSecretValues(opts.Env)
	secretEnvNames, byok, err = a.copilotSecretEnvNames(ctx, rt, opts)
	if err != nil {
		return nil, nil, false, err
	}
	if err := a.checkCopilotProvidersConfig(ctx, rt, opts); err != nil {
		return nil, nil, false, err
	}
	return secrets, secretEnvNames, byok, nil
}

func (a *CopilotAgent) execute(ctx context.Context, rt Runtime, opts ExecOptions, prompt, sessionID string) (finalResult *SessionResult, finalErr error) {
	defer func() { a.annotateSessionResult(finalResult) }()
	if err := checkCopilotPromptSize(prompt); err != nil {
		return nil, err
	}
	if err := requireBashTargetShell(rt); err != nil {
		return nil, fmt.Errorf("copilot: %w", err)
	}
	start := time.Now()
	opts = a.mergeExecOptionsEnv(ctx, opts, a.copilotRunEnvVars(), a.buildAgentObservabilityAttrs(nil))
	ctx = observability.ContextWithConfiguredAgentSpanAttributes(ctx, opts.Env)
	invocation, err := a.prepareCopilotRun(ctx, rt, opts, prompt, sessionID)
	if err != nil {
		return &SessionResult{
			Engine: a.Name(), ExitCode: 1, DurationMs: time.Since(start).Milliseconds(), Artifacts: &SessionArtifacts{},
		}, err
	}
	defer invocation.cleanup()

	out, execErr := rt.Exec(ctx, invocation.command, opts)
	safeStdout := a.maskAPIKey(out.Stdout, invocation.secrets...)
	safeStderr := a.maskAPIKey(out.Stderr, invocation.secrets...)
	res := &SessionResult{
		Engine:     a.Name(),
		ExitCode:   out.ExitCode,
		DurationMs: time.Since(start).Milliseconds(),
		Stderr:     safeStderr,
		Artifacts:  &SessionArtifacts{},
	}
	res.recordPromptDelivery(invocation.delivery)

	cleanupCtx, cleanupCancel := sessionCleanupContext(ctx)
	defer cleanupCancel()
	if file, persistErr := persistSessionArtifact(cleanupCtx, rt, opts.ArtifactDir, "stdout.jsonl", safeStdout); persistErr == nil && opts.ArtifactDir == "" {
		res.Artifacts.GeneratedFiles = append(res.Artifacts.GeneratedFiles, file)
	}

	usage := a.collectUsage(cleanupCtx, rt, opts.ArtifactDir, invocation.usagePath, invocation.secrets, res)
	parseErr := parseCopilotEvents(safeStdout, prompt, res, sessionID)
	if usage.parsed {
		res.InputTokens = usage.inputTokens
		res.OutputTokens = usage.outputTokens
	}
	parseErr = errors.Join(parseErr, usage.parseErr)
	switch {
	case execErr != nil:
		err = fmt.Errorf("copilot run failed: %w", execErr)
	case out.ExitCode != 0:
		err = fmt.Errorf("copilot run failed (exit %d): %s", out.ExitCode, safeStderr)
	case parseErr != nil:
		err = parseErr
	default:
		if usage.readErr != nil {
			res.Warnings = appendUniqueWarning(res.Warnings, "Copilot did not produce a readable usage file; token totals may be incomplete")
		}
		res.Turns = 1
	}
	if err != nil {
		if res.ExitCode == 0 {
			res.ExitCode = 1
		}
		return res, err
	}
	return res, nil
}

// prepareCopilotRun validates endpoint/credential isolation and builds the
// command. It runs before ensureNodeRuntime so configuration errors surface
// without touching the runtime.
func (a *CopilotAgent) prepareCopilotRun(ctx context.Context, rt Runtime, opts ExecOptions, prompt, sessionID string) (*copilotInvocation, error) {
	secrets, secretEnvNames, byok, err := a.prepareCopilotCredentials(ctx, rt, opts)
	if err != nil {
		return nil, err
	}
	if err := ensureNodeRuntime(ctx, rt, copilotBinary, opts); err != nil {
		return nil, fmt.Errorf("%w; %s", err, copilotMissingCLIHint)
	}
	return a.prepareInvocation(ctx, rt, opts, prompt, sessionID, secrets, copilotCredentialPlan{byok: byok, secretEnvNames: secretEnvNames})
}

type copilotInvocation struct {
	command   string
	usagePath string
	delivery  *PromptDeliveryMetadata
	cleanup   func()
	secrets   []string
}

func (a *CopilotAgent) prepareInvocation(ctx context.Context, rt Runtime, opts ExecOptions, prompt, sessionID string, secrets []string, plan copilotCredentialPlan) (*copilotInvocation, error) {
	runDir := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), copilotRunArtifactPrefix+uuid.NewString())
	createResult, err := rt.Exec(ctx, "mkdir -p -m 700 -- "+shellQuote(runDir), ExecOptions{})
	if err != nil {
		return nil, fmt.Errorf("create copilot run directory: %w", err)
	}
	if createResult.ExitCode != 0 {
		return nil, fmt.Errorf("create copilot run directory: exit %d: %s", createResult.ExitCode, strings.TrimSpace(createResult.Stderr))
	}
	cleanup := func() { cleanupCopilotRunDir(ctx, rt, runDir) }

	usagePath := targetPathJoin(rt.Shell().GOOS, runDir, "usage.json")
	mcpPath, err := writeCopilotMCPConfig(ctx, rt, runDir, secrets)
	if err != nil {
		cleanup()
		return nil, err
	}
	baseCmd := a.copilotChatCommand(usagePath, mcpPath, sessionID, plan)
	cmd, delivery, err := deliverPrompt(ctx, rt, opts, prompt, promptCommandBuilder{
		Inline: func(value string) string { return baseCmd + " -p " + shellQuote(value) },
		StdinFile: func(path string) string {
			return baseCmd + ` -p "$(cat ` + shellQuote(path) + `)"`
		},
	})
	if err != nil {
		cleanup()
		return nil, err
	}
	return &copilotInvocation{command: cmd, usagePath: usagePath, delivery: delivery, cleanup: cleanup, secrets: secrets}, nil
}

func writeCopilotMCPConfig(ctx context.Context, rt Runtime, runDir string, secrets []string) (string, error) {
	servers := copilotMCPForRuntime(rt)
	if len(servers) == 0 {
		return "", nil
	}
	mcpConfig, err := copilotMCPConfigJSON(servers)
	if err != nil {
		return "", err
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(string(mcpConfig), secret) {
			return "", errors.New("copilot MCP config would copy the resolved model credential; configure a separate credential for MCP servers")
		}
	}
	mcpPath := targetPathJoin(rt.Shell().GOOS, runDir, "mcp.json")
	if err := persistRuntimeArtifact(ctx, rt, mcpPath, string(mcpConfig)); err != nil {
		return "", err
	}
	chmodResult, err := rt.Exec(ctx, "chmod 600 "+shellQuote(mcpPath), ExecOptions{})
	if err != nil {
		return "", fmt.Errorf("secure copilot MCP config: %w", err)
	}
	if chmodResult.ExitCode != 0 {
		return "", fmt.Errorf("secure copilot MCP config: exit %d: %s", chmodResult.ExitCode, strings.TrimSpace(chmodResult.Stderr))
	}
	return mcpPath, nil
}

type copilotUsage struct {
	inputTokens  int
	outputTokens int
	parsed       bool
	readErr      error
	parseErr     error
}

func (a *CopilotAgent) collectUsage(ctx context.Context, rt Runtime, artifactDir, usagePath string, secrets []string, res *SessionResult) copilotUsage {
	data, readErr := rt.ReadFile(ctx, usagePath)
	if readErr != nil {
		return copilotUsage{readErr: readErr}
	}
	safeData := a.maskAPIKey(string(data), secrets...)
	inputTokens, outputTokens, parseErr := parseCopilotUsage(data)
	result := copilotUsage{inputTokens: inputTokens, outputTokens: outputTokens, parsed: parseErr == nil, parseErr: parseErr}
	if artifactDir != "" {
		if file, writeErr := writeLocalArtifact(artifactDir, "usage.json", safeData); writeErr == nil {
			res.Artifacts.GeneratedFiles = append(res.Artifacts.GeneratedFiles, file)
		}
	}
	return result
}

func cleanupCopilotRunDir(ctx context.Context, rt Runtime, dir string) {
	cleanupCtx, cancel := sessionCleanupContext(ctx)
	defer cancel()
	if result, err := rt.Exec(cleanupCtx, "rm -rf -- "+shellQuote(dir), ExecOptions{}); err != nil || result.ExitCode != 0 {
		logging.WarnContextf(cleanupCtx, "CopilotAgent: failed to remove run directory %s: err=%v exit_code=%d", dir, err, result.ExitCode)
	}
}

func (a *CopilotAgent) maskAPIKey(value string, extraSecrets ...string) string {
	if value == "" {
		return value
	}
	const redacted = "***REDACTED***"
	secrets := append([]string{a.Cfg.APIKey, a.Cfg.EnvVars[copilotProviderAPIKey], os.Getenv(copilotProviderAPIKey)}, extraSecrets...)
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, redacted)
		}
	}
	return value
}

type copilotJSONEvent struct {
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data"`
	SessionID string          `json:"sessionId"`
	ExitCode  *int            `json:"exitCode"`
}

func parseCopilotEvents(output, instruction string, res *SessionResult, expectedSessionID string) error {
	res.Transcript = transcript.Transcript{{Role: transcript.RoleUser, Content: instruction, Turn: 1}}
	parser := copilotEventParser{res: res, calls: make(map[string]*transcript.ToolCallInfo)}
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event copilotJSONEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return fmt.Errorf("invalid copilot event: %w", err)
		}
		if err := parser.handle(event); err != nil {
			return err
		}
	}
	return parser.finish(expectedSessionID)
}

type copilotEventParser struct {
	res            *SessionResult
	calls          map[string]*transcript.ToolCallInfo
	finalText      string
	eventErr       error
	lastFailure    string
	lastResultExit int
	sawResult      bool
}

func (p *copilotEventParser) handle(event copilotJSONEvent) error {
	switch event.Type {
	case "session.start", "session.resume":
		return p.handleSession(event.Data)
	case "model.call_final_result":
		var data struct {
			Model string `json:"model"`
		}
		if len(event.Data) > 0 && json.Unmarshal(event.Data, &data) == nil && data.Model != "" {
			p.res.Model = data.Model
		}
	case "assistant.message":
		return p.handleAssistantMessage(event.Data)
	case "tool.execution_start":
		return p.handleToolStart(event.Data)
	case "tool.execution_complete":
		return p.handleToolComplete(event.Data)
	case "session.error":
		if p.eventErr == nil {
			p.eventErr = fmt.Errorf("copilot session error: %s", copilotErrorOrUnknown(event.Data))
		}
	case "model.call_failure":
		p.lastFailure = copilotErrorOrUnknown(event.Data)
	case claudeResultEventType:
		p.sawResult = true
		if event.ExitCode != nil {
			p.lastResultExit = *event.ExitCode
			if p.lastResultExit != 0 {
				p.res.ExitCode = p.lastResultExit
			}
		}
		return recordCopilotSession(p.res, event.SessionID)
	}
	return nil
}

func (p *copilotEventParser) handleSession(raw json.RawMessage) error {
	var data struct {
		SessionID     string `json:"sessionId"`
		SelectedModel string `json:"selectedModel"`
	}
	if len(raw) > 0 && string(raw) != copilotNullJSON {
		if err := json.Unmarshal(raw, &data); err != nil {
			return fmt.Errorf("invalid copilot session event: %w", err)
		}
	}
	if err := recordCopilotSession(p.res, data.SessionID); err != nil {
		return err
	}
	if data.SelectedModel != "" {
		p.res.Model = data.SelectedModel
	}
	return nil
}

func (p *copilotEventParser) handleAssistantMessage(raw json.RawMessage) error {
	var data struct {
		Content      string `json:"content"`
		OutputTokens int    `json:"outputTokens"`
		ToolRequests []struct {
			ToolCallID string          `json:"toolCallId"`
			Name       string          `json:"name"`
			Arguments  json.RawMessage `json:"arguments"`
		} `json:"toolRequests"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return fmt.Errorf("invalid copilot assistant message: %w", err)
	}
	p.res.OutputTokens += data.OutputTokens
	if data.Content != "" {
		p.finalText = data.Content
		p.res.Transcript = append(p.res.Transcript, transcript.Message{
			Role: transcript.RoleAssistant, Content: data.Content, Turn: 1,
		})
	}
	for _, tool := range data.ToolRequests {
		call := &transcript.ToolCallInfo{
			ID: tool.ToolCallID, Name: tool.Name, Arguments: copilotToolArguments(tool.Arguments),
		}
		p.calls[tool.ToolCallID] = call
		p.res.Transcript = append(p.res.Transcript, transcript.Message{
			Role: transcript.RoleToolCall, Turn: 1, ToolCall: call,
		})
	}
	return nil
}

func (p *copilotEventParser) handleToolStart(raw json.RawMessage) error {
	var data struct {
		ToolCallID string          `json:"toolCallId"`
		ToolName   string          `json:"toolName"`
		Arguments  json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return fmt.Errorf("invalid copilot tool start event: %w", err)
	}
	if call := p.calls[data.ToolCallID]; call != nil {
		if call.Name == "" {
			call.Name = data.ToolName
		}
		if len(call.Arguments) == 0 {
			call.Arguments = copilotToolArguments(data.Arguments)
		}
		return nil
	}
	call := &transcript.ToolCallInfo{
		ID: data.ToolCallID, Name: data.ToolName, Arguments: copilotToolArguments(data.Arguments),
	}
	p.calls[data.ToolCallID] = call
	p.res.Transcript = append(p.res.Transcript, transcript.Message{
		Role: transcript.RoleToolCall, Turn: 1, ToolCall: call,
	})
	return nil
}

func (p *copilotEventParser) handleToolComplete(raw json.RawMessage) error {
	var data struct {
		ToolCallID string          `json:"toolCallId"`
		Success    *bool           `json:"success"`
		Result     json.RawMessage `json:"result"`
		Error      json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return fmt.Errorf("invalid copilot tool result event: %w", err)
	}
	status := toolStatusError
	if data.Success != nil && *data.Success {
		status = toolStatusSuccess
	}
	content := copilotToolResultContent(data.Result)
	if status == toolStatusError {
		if message := copilotEventError(data.Error); message != "" {
			content = message
		}
	}
	p.res.Transcript = append(p.res.Transcript, transcript.Message{
		Role: transcript.RoleToolResult, Turn: 1,
		ToolResult: &transcript.ToolResultInfo{CallID: data.ToolCallID, Status: status, Content: content},
	})
	return nil
}

func (p *copilotEventParser) finish(expectedSessionID string) error {
	if p.eventErr != nil {
		return p.eventErr
	}
	if !p.sawResult {
		return errors.New("copilot stream ended without result")
	}
	if p.lastResultExit != 0 {
		return fmt.Errorf("copilot reported exit code %d", p.lastResultExit)
	}
	if p.finalText == "" {
		if p.lastFailure != "" {
			return fmt.Errorf("copilot model call failed: %s", p.lastFailure)
		}
		return errors.New("copilot returned no assistant message")
	}
	p.res.FinalMessage = p.finalText
	if expectedSessionID != "" && p.res.SessionID != expectedSessionID {
		return errors.New("copilot did not resume the requested session")
	}
	return nil
}

func recordCopilotSession(res *SessionResult, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	if res.SessionID != "" && res.SessionID != sessionID {
		return errors.New("copilot session changed during run")
	}
	res.SessionID = sessionID
	return nil
}

func copilotToolArguments(raw json.RawMessage) map[string]any {
	if len(raw) == 0 || string(raw) == copilotNullJSON {
		return nil
	}
	var arguments map[string]any
	if json.Unmarshal(raw, &arguments) == nil {
		return arguments
	}
	var value any
	if json.Unmarshal(raw, &value) == nil {
		return map[string]any{"input": value}
	}
	return nil
}

func copilotToolResultContent(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == copilotNullJSON {
		return ""
	}
	var value struct {
		Content         string `json:"content"`
		DetailedContent string `json:"detailedContent"`
	}
	if json.Unmarshal(raw, &value) == nil {
		if value.Content != "" {
			return value.Content
		}
		if value.DetailedContent != "" {
			return value.DetailedContent
		}
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return strings.TrimSpace(string(raw))
}

func copilotEventError(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == copilotNullJSON {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var value map[string]any
	if json.Unmarshal(raw, &value) != nil {
		return strings.TrimSpace(string(raw))
	}
	for _, key := range []string{"message", "error", "transportErrorKind", "errorType", "code"} {
		switch field := value[key].(type) {
		case string:
			if field != "" {
				return field
			}
		case map[string]any:
			if message, ok := field["message"].(string); ok && message != "" {
				return message
			}
		}
	}
	return strings.TrimSpace(string(raw))
}

func copilotErrorOrUnknown(raw json.RawMessage) string {
	if message := copilotEventError(raw); message != "" {
		return message
	}
	return "unknown error"
}

type copilotUsageFile struct {
	ModelMetrics map[string]copilotUsageMetric `json:"modelMetrics"`
	AgentMetrics map[string]struct {
		ModelMetrics map[string]copilotUsageMetric `json:"modelMetrics"`
	} `json:"agentMetrics"`
}

type copilotUsageMetric struct {
	Usage struct {
		InputTokens  int `json:"inputTokens"`
		OutputTokens int `json:"outputTokens"`
	} `json:"usage"`
}

func parseCopilotUsage(data []byte) (inputTokens, outputTokens int, err error) {
	var usage copilotUsageFile
	if err = json.Unmarshal(data, &usage); err != nil {
		return 0, 0, fmt.Errorf("parse copilot usage output: %w", err)
	}
	for _, metric := range usage.ModelMetrics {
		inputTokens += metric.Usage.InputTokens
		outputTokens += metric.Usage.OutputTokens
	}
	if len(usage.ModelMetrics) > 0 {
		return inputTokens, outputTokens, nil
	}
	for _, agent := range usage.AgentMetrics {
		for _, metric := range agent.ModelMetrics {
			inputTokens += metric.Usage.InputTokens
			outputTokens += metric.Usage.OutputTokens
		}
	}
	return inputTokens, outputTokens, nil
}

var (
	_ RuntimeReleaser           = (*CopilotAgent)(nil)
	_ StrictSessionResumer      = (*CopilotAgent)(nil)
	_ IncrementalSessionResumer = (*CopilotAgent)(nil)
)
