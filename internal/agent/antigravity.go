package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/internal/tokenusage"
	"github.com/alibaba/skill-up/pkg/transcript"
)

// AntigravityAgent runs the Antigravity CLI (`agy`) in a non-interactive session.
type AntigravityAgent struct {
	CLIAgent

	usageMu   sync.Mutex
	lastUsage map[string]antigravityUsage
}

const (
	antigravityEngineName        = "antigravity"
	antigravityBinary            = "agy"
	antigravityDefaultVersion    = "1.6.0"
	antigravityRunArtifactPrefix = ".skill-up-agy-"
	antigravityVersionCmd        = "agy --version"
	antigravityExecPathProbeCmd  = `printf '%s' "$HOME/.local/bin:$PATH"`

	// antigravityAutoUpdateEnv disables the 1.6.0 background self-updater.
	// Feasibility probe: only the exact value "true" disables it; "1" and "yes"
	// did not take the disabled path.
	antigravityAutoUpdateEnv   = "AGY_CLI_DISABLE_AUTO_UPDATE"
	antigravityAutoUpdateValue = "true"

	// The AGY_LLM_GATEWAY_* variables are not in the public 1.6.0 docs; they
	// were observed in the 1.6.0 binary and verified end-to-end against a local
	// mock endpoint. They are pinned to antigravityDefaultVersion.
	antigravityGatewayURL          = "AGY_LLM_GATEWAY_URL"
	antigravityGatewayAPIKey       = "AGY_LLM_GATEWAY_API_KEY" //nolint:gosec // environment variable name, not a credential
	antigravityGatewayModels       = "AGY_LLM_GATEWAY_MODELS"
	antigravityGatewayWireProtocol = "AGY_LLM_GATEWAY_WIRE_PROTOCOL"

	// Gemini API key mode selected by `modelProvider: gemini`: the CLI reads
	// GEMINI_API_KEY and GOOGLE_GEMINI_BASE_URL instead of the gateway surface.
	antigravityGeminiBaseURL = "GOOGLE_GEMINI_BASE_URL"
	antigravityGeminiAPIKey  = "GEMINI_API_KEY" //nolint:gosec // environment variable name, not a credential
	antigravityGeminiSetting = `{"modelProvider":"gemini"}`

	// The build id embedded in the published 1.6.0 GCS object paths.
	antigravityBuildID = "1.6.0-6289397793030144"
	antigravityGCSBase = "https://storage.googleapis.com/antigravity-public/antigravity-cli/" + antigravityBuildID

	// agy takes the prompt as one argv element (-p). Linux caps a single argument
	// at MAX_ARG_STRLEN = 128 KiB; 120 KiB leaves headroom for the argv element
	// and fails with a clear error instead of an E2BIG from exec. Inline delivery
	// is separately bounded by deliverPrompt after accounting for shell quoting.
	antigravityMaxPromptBytes = 120 * 1024

	antigravityEventInit       = "init"
	antigravityEventStepUpdate = "step_update"
	antigravityEventResult     = "result"
)

// antigravityArtifact is the pinned 1.6.0 download for one manifest platform key.
type antigravityArtifact struct {
	url    string
	sha512 string
}

// antigravityArtifacts maps the manifest platform keys to the exact 1.6.0 GCS
// objects and SHA512 digests published by the official manifests on 2026-12-18.
// install.sh always installs the latest version and has no pin flag, so the
// adapter downloads these versioned objects directly.
var antigravityArtifacts = map[string]antigravityArtifact{
	"linux_amd64": {
		url:    antigravityGCSBase + "/linux-x64/cli_linux_x64.tar.gz",
		sha512: "213ec4765c6d34a570a65755ab67ffb3f64888be7481e2359873aaaa828a99bda23e8b982375a560d05026b52fa12a4750e791b129b78659a35a4fc0669ca843",
	},
	"linux_arm64": {
		url:    antigravityGCSBase + "/linux-arm/cli_linux_arm64.tar.gz",
		sha512: "ca6f71b519e4d00c010dc15895c49eddf51cd7701cd2a8c2629b2fa29d5e5f383600988d18f240531cf4318561315e2f133e51cb92d6e7b28043a152de8a4564",
	},
	"linux_amd64_musl": {
		url:    antigravityGCSBase + "/linux-x64-musl/cli_linux_x64_musl.tar.gz",
		sha512: "4d24a41fa3bad8db9d303969db2004d6bd5bc9392747c27d8fe739f048fc59ffade4c66ab97ae84814b07de8d66ebd1cf97a07b1e084655532da2487ae6c3fbc",
	},
	"linux_arm64_musl": {
		url:    antigravityGCSBase + "/linux-arm-musl/cli_linux_arm64_musl.tar.gz",
		sha512: "b765827e9b8c57d50504959c69c263db94e11baa0f7be08c4cef823522a238a2e203de03130d7cfb53a31f4756c3cdb45d0d7440cfcdb8339bbbff698412e029",
	},
	"darwin_amd64": {
		url:    antigravityGCSBase + "/darwin-x64/cli_mac_x64.tar.gz",
		sha512: "c0e86507afb1d1e5d7bfafbda5d64c234c4aa93373b59c071c0d04555519616b1afc780436ad3fc7313a479a79f39b7cb466c57d4f2a12bf5a6ac5949e44e7a4",
	},
	"darwin_arm64": {
		url:    antigravityGCSBase + "/darwin-arm/cli_mac_arm64.tar.gz",
		sha512: "26c6467ccb35f97d8b23b42fd4aa2afe65d9dfa908126bfb7b8e3ef5f5b20ed4c19baa471a9c078c8ea9cf4f680b91fa5aa61414b825dcbe81e955054b3e6a4d",
	},
}

var antigravityVersionRegexp = regexp.MustCompile(
	`(?:^|[^0-9A-Za-z.+-])v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)(?:$|[^0-9A-Za-z.+-])`,
)

type antigravityRuntimeMCP struct {
	owner   *AntigravityAgent
	servers []runtime.MCPServerConfig
}

var antigravityMCPByRuntime = struct {
	sync.Mutex

	entries map[string]antigravityRuntimeMCP
}{entries: make(map[string]antigravityRuntimeMCP)}

// antigravityRuntimeKey reuses Copilot's runtime identity (pointer + workspace)
// so two runtimes over the same workspace never share per-runtime MCP state.
func antigravityRuntimeKey(rt Runtime) string {
	return copilotRuntimeKey(rt)
}

// NewAntigravityAgent creates an Antigravity CLI adapter.
func NewAntigravityAgent(cfg Config) *AntigravityAgent {
	if cfg.Name == "" {
		cfg.Name = agentkind.Antigravity
	}
	if cfg.CheckCmd == "" {
		cfg.CheckCmd = "command -v " + antigravityBinary
	}
	if cfg.VersionCmd == "" {
		cfg.VersionCmd = antigravityVersionCmd
	}
	if cfg.SkillPath == "" {
		cfg.SkillPath = ".agents/skills"
	}
	return &AntigravityAgent{CLIAgent: CLIAgent{BaseAgent: NewBaseAgent(cfg)}}
}

func detectAntigravityAgent(cfg Config) (Agent, error) {
	if cfg.Custom != nil {
		return nil, errors.New(agentkind.AntigravityCustomConflict)
	}
	return NewAntigravityAgent(cfg), nil
}

// Install installs the pinned Antigravity CLI build when the requested version
// is absent. Only 1.6.0 has published, SHA512-verified artifacts.
func (a *AntigravityAgent) Install(ctx context.Context, rt Runtime) error {
	a.probeAndMergePATH(ctx, rt, antigravityExecPathProbeCmd)

	installCmd := a.Cfg.InstallCmd
	if installCmd == "" {
		defaultCmd, err := defaultAntigravityInstallCmdForVersion(a.Cfg.Version)
		if err != nil {
			return err
		}
		installCmd = defaultCmd
	}
	opts := ExecOptions{Cwd: "/", Env: map[string]string{antigravityAutoUpdateEnv: antigravityAutoUpdateValue}}
	opts = a.mergeExecOptionsEnv(ctx, opts, nil, nil)
	result, err := rt.Exec(ctx, installCmd, opts)
	if err != nil {
		return fmt.Errorf("install failed: %w", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("install failed: %w: %s", ErrAgentInstallFailed, result.Stderr)
	}
	return nil
}

func antigravityPinnedVersion(version string) (string, error) {
	expected := normalizedConfiguredVersion(version)
	if expected == "" {
		return antigravityDefaultVersion, nil
	}
	if expected != antigravityDefaultVersion {
		return "", fmt.Errorf(
			"antigravity CLI install materializes only the pinned %s build; engine.version %q has no pinned artifact",
			antigravityDefaultVersion, version,
		)
	}
	return expected, nil
}

// defaultAntigravityInstallCmdForVersion builds a self-contained installer that
// downloads the versioned GCS tarball, verifies its SHA512, and installs the
// `antigravity` binary as `$HOME/.local/bin/agy`. It never runs install.sh,
// which only installs the latest version.
func defaultAntigravityInstallCmdForVersion(version string) (string, error) {
	expected, err := antigravityPinnedVersion(version)
	if err != nil {
		return "", err
	}

	var script strings.Builder
	script.WriteString("set -e\n")
	script.WriteString("export " + antigravityAutoUpdateEnv + "=" + antigravityAutoUpdateValue + "\n")
	if guard := installedVersionGuard(antigravityBinary, expected); guard != "" {
		script.WriteString(guard + "\n")
	}
	script.WriteString(`os="$(uname -s)"
arch="$(uname -m)"
case "$os" in
  Darwin) os=darwin ;;
  Linux)
    if [ "$(uname -o 2>/dev/null)" = "Android" ]; then
      echo "antigravity: unsupported platform Android" >&2
      exit 1
    fi
    os=linux
    ;;
  *)
    echo "antigravity: unsupported operating system: $os" >&2
    exit 1
    ;;
esac
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "antigravity: unsupported architecture: $arch" >&2; exit 1 ;;
esac
if [ "$os" = "linux" ] && { [ -f /lib/libc.musl-x86_64.so.1 ] || [ -f /lib/libc.musl-aarch64.so.1 ] || ldd /bin/ls 2>&1 | grep -q musl; }; then
  platform="linux_${arch}_musl"
else
  platform="${os}_${arch}"
fi
case "$platform" in
`)
	for _, key := range slices.Sorted(maps.Keys(antigravityArtifacts)) {
		artifact := antigravityArtifacts[key]
		script.WriteString("  " + key + ") url=" + shellQuote(artifact.url) + "; sha512=" + shellQuote(artifact.sha512) + " ;;\n")
	}
	script.WriteString(`  *) echo "antigravity: unsupported platform: $platform" >&2; exit 1 ;;
esac
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
if command -v curl >/dev/null 2>&1; then
  curl -fsSL "$url" -o "$tmp/agy.tar.gz"
elif command -v wget >/dev/null 2>&1; then
  wget -q -O "$tmp/agy.tar.gz" "$url"
else
  echo "antigravity: curl or wget is required to download the pinned build" >&2
  exit 1
fi
if command -v sha512sum >/dev/null 2>&1; then
  actual="$(sha512sum "$tmp/agy.tar.gz" | cut -d' ' -f1)"
elif command -v shasum >/dev/null 2>&1; then
  actual="$(shasum -a 512 "$tmp/agy.tar.gz" | cut -d' ' -f1)"
else
  echo "antigravity: sha512sum or shasum is required to verify the pinned build" >&2
  exit 1
fi
if [ "$actual" != "$sha512" ]; then
  echo "antigravity: sha512 mismatch for $url" >&2
  exit 1
fi
tar -xzf "$tmp/agy.tar.gz" -C "$tmp" antigravity
mkdir -p -m 755 "$HOME/.local/bin"
cp "$tmp/antigravity" "$HOME/.local/bin/agy"
chmod 755 "$HOME/.local/bin/agy"
`)
	return script.String(), nil
}

// InspectRuntime normalizes `agy --version` (which prints a bare 1.6.0) and
// compares it with the configured version.
func (a *AntigravityAgent) InspectRuntime(ctx context.Context, rt Runtime) (RuntimeObservation, error) {
	versionCmd := a.Cfg.VersionCmd
	if versionCmd == "" {
		versionCmd = antigravityVersionCmd
	}
	result, err := rt.Exec(ctx, versionCmd, a.mergeExecOptionsEnv(ctx, ExecOptions{}, nil, nil))
	if err != nil {
		return RuntimeObservation{}, fmt.Errorf("version check failed: %w", err)
	}
	if result.ExitCode != 0 {
		return RuntimeObservation{}, fmt.Errorf(
			"version check failed for %s (exit %d): %s", a.Name(), result.ExitCode, result.Stderr,
		)
	}
	output := result.Stdout + "\n" + result.Stderr
	detected := ""
	if match := antigravityVersionRegexp.FindStringSubmatch(output); len(match) == 2 && agentkind.IsExactVersion(match[1]) {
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

// CheckCredentials reports the gateway (or Gemini API) credential state without
// requiring it: agy may also use an existing Antigravity login.
func (a *AntigravityAgent) CheckCredentials(ctx context.Context) error {
	if a.usesGeminiAPI() {
		a.logCredentialStatus(
			ctx,
			antigravityGeminiAPIKey,
			antigravityGeminiBaseURL,
			"GEMINI_API_KEY not set, antigravity will rely on existing login state if available",
		)
		return nil
	}
	a.logCredentialStatus(
		ctx,
		antigravityGatewayAPIKey,
		antigravityGatewayURL,
		"AGY_LLM_GATEWAY_API_KEY not set, antigravity will rely on existing login state if available",
	)
	return nil
}

// InstallMCP records Antigravity's per-runtime MCP configuration. Nothing is
// written to the user's global ~/.gemini/config/mcp_config.json.
func (a *AntigravityAgent) InstallMCP(_ context.Context, rt Runtime, mcpCfg runtime.MCPConfig) error {
	key := antigravityRuntimeKey(rt)
	antigravityMCPByRuntime.Lock()
	defer antigravityMCPByRuntime.Unlock()

	if len(mcpCfg.Servers) == 0 {
		antigravityClearMCPLocked(key, a)
		return nil
	}
	if _, err := antigravityMCPConfigJSON(mcpCfg.Servers); err != nil {
		return err
	}
	antigravityMCPByRuntime.entries[key] = antigravityRuntimeMCP{
		owner:   a,
		servers: cloneAntigravityMCPServers(mcpCfg.Servers),
	}
	return nil
}

func antigravityClearMCPLocked(key string, owner *AntigravityAgent) {
	if current, ok := antigravityMCPByRuntime.entries[key]; ok && current.owner != owner {
		return
	}
	delete(antigravityMCPByRuntime.entries, key)
}

func cloneAntigravityMCPServers(servers []runtime.MCPServerConfig) []runtime.MCPServerConfig {
	cloned := make([]runtime.MCPServerConfig, len(servers))
	for i, server := range servers {
		cloned[i] = server
		cloned[i].Args = slices.Clone(server.Args)
		cloned[i].Env = maps.Clone(server.Env)
		cloned[i].Headers = maps.Clone(server.Headers)
		cloned[i].HeaderEnv = maps.Clone(server.HeaderEnv)
	}
	return cloned
}

func antigravityMCPForRuntime(rt Runtime) []runtime.MCPServerConfig {
	antigravityMCPByRuntime.Lock()
	defer antigravityMCPByRuntime.Unlock()
	return cloneAntigravityMCPServers(antigravityMCPByRuntime.entries[antigravityRuntimeKey(rt)].servers)
}

// ReleaseRuntime drops the per-runtime MCP configuration once its case ends.
func (a *AntigravityAgent) ReleaseRuntime(rt Runtime) {
	antigravityMCPByRuntime.Lock()
	defer antigravityMCPByRuntime.Unlock()
	delete(antigravityMCPByRuntime.entries, antigravityRuntimeKey(rt))
}

type antigravityMCPFile struct {
	MCPServers map[string]antigravityMCPServer `json:"mcpServers"`
}

type antigravityMCPServer struct {
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	ServerURL string            `json:"serverUrl,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

func resolveAntigravityMCPFile(servers []runtime.MCPServerConfig) (antigravityMCPFile, error) {
	file := antigravityMCPFile{MCPServers: make(map[string]antigravityMCPServer, len(servers))}
	for _, server := range servers {
		if server.Name == "" {
			return antigravityMCPFile{}, errors.New("antigravity MCP server name is required")
		}
		entry, err := antigravityMCPServerEntry(server)
		if err != nil {
			return antigravityMCPFile{}, err
		}
		file.MCPServers[server.Name] = entry
	}
	return file, nil
}

func antigravityMCPConfigJSON(servers []runtime.MCPServerConfig) ([]byte, error) {
	file, err := resolveAntigravityMCPFile(servers)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(file)
	if err != nil {
		return nil, fmt.Errorf("encode antigravity MCP config: %w", err)
	}
	return data, nil
}

func antigravityMCPServerEntry(server runtime.MCPServerConfig) (antigravityMCPServer, error) {
	entry := antigravityMCPServer{}
	switch server.Transport {
	case mcpTransportStdio:
		if server.Command == "" {
			return entry, fmt.Errorf("mcp server %q stdio transport requires command", server.Name)
		}
		entry.Command = server.Command
		entry.Args = append([]string(nil), server.Args...)
		entry.Env = maps.Clone(server.Env)
	case "", mcpTransportHTTP:
		// agy does not expand environment references inside mcp_config.json, so
		// resolve them here and write literal values into the owner-only file.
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
		entry.ServerURL = endpoint
		entry.Headers = headers
	default:
		return entry, fmt.Errorf("mcp server %q transport %q is not supported by %s", server.Name, server.Transport, antigravityEngineName)
	}
	return entry, nil
}

// Run executes a batch prompt in a new Antigravity CLI session.
func (a *AntigravityAgent) Run(ctx context.Context, rt Runtime, opts ExecOptions, messages []transcript.Message) (*SessionResult, error) {
	return a.execute(ctx, rt, opts, BuildInstructionFromMessages(messages), "")
}

// RunTurn resumes the exact Antigravity conversation returned by the previous turn.
func (a *AntigravityAgent) RunTurn(ctx context.Context, rt Runtime, opts ExecOptions, message transcript.Message, sessionID string) (*SessionResult, error) {
	return a.execute(ctx, rt, opts, message.Content, sessionID)
}

// RequiresSessionIDForNextTurn prevents accidentally resuming an unrelated session.
func (*AntigravityAgent) RequiresSessionIDForNextTurn() bool { return true }

// ReturnsIncrementalSessionResults reports that the stream only carries the
// current turn; cumulative usage is converted to per-turn deltas before return.
func (*AntigravityAgent) ReturnsIncrementalSessionResults() bool { return true }

func (a *AntigravityAgent) usesGeminiAPI() bool {
	if a.Cfg.Protocol == string(ProtocolGemini) {
		return true
	}
	for _, provider := range []string{a.Cfg.ModelProvider, a.Cfg.RequestedProvider} {
		if strings.EqualFold(strings.TrimSpace(provider), "gemini") {
			return true
		}
	}
	return false
}

func (a *AntigravityAgent) antigravityRunEnvVars() map[string]string {
	envVars := mapsClone(a.Cfg.EnvVars)
	envVars[antigravityAutoUpdateEnv] = antigravityAutoUpdateValue
	if a.usesGeminiAPI() {
		if a.Cfg.APIKey != "" {
			envVars[antigravityGeminiAPIKey] = a.Cfg.APIKey
		}
		if a.Cfg.BaseURL != "" {
			envVars[antigravityGeminiBaseURL] = a.Cfg.BaseURL
		}
		return envVars
	}
	gatewayConfigured := a.Cfg.APIKey != "" || a.Cfg.BaseURL != ""
	if a.Cfg.APIKey != "" {
		envVars[antigravityGatewayAPIKey] = a.Cfg.APIKey
	}
	if a.Cfg.BaseURL != "" {
		envVars[antigravityGatewayURL] = a.Cfg.BaseURL
	}
	if gatewayConfigured {
		if model := strings.TrimSpace(a.Cfg.ModelName); model != "" {
			envVars[antigravityGatewayModels] = model
		}
		// skill-up materializes OpenAI-compatible connections; the gateway
		// defaults to the Gemini wire, so select the OpenAI wire explicitly
		// unless the caller already chose one.
		if _, ok := envVars[antigravityGatewayWireProtocol]; !ok {
			envVars[antigravityGatewayWireProtocol] = "openai"
		}
	}
	return envVars
}

func (a *AntigravityAgent) antigravitySettingsJSON() string {
	if a.usesGeminiAPI() {
		return antigravityGeminiSetting
	}
	return ""
}

// antigravityChatCommand builds the headless command. Permissions: agy's
// headless default is request-review, which silently soft-denies tools with
// exit 0 + denied_actions. An unattended evaluation needs the same auto-approval
// as Copilot's --allow-all-tools, so this passes --dangerously-skip-permissions,
// which approves every tool without prompting. That is NOT a sandbox boundary:
// run untrusted skills under Docker or OpenSandbox. Operators who want
// finer-grained grants can set settings permissions.allow; skill-up has no
// allow-rule input of its own and does not overwrite a user's permissions.
func (a *AntigravityAgent) antigravityChatCommand(sessionID string) string {
	cmd := antigravityBinary + " --output-format stream-json --dangerously-skip-permissions"
	if model := strings.TrimSpace(a.Cfg.ModelName); model != "" {
		cmd += " --model " + shellQuote(model)
	}
	if sessionID != "" {
		cmd += " --conversation " + shellQuote(sessionID)
	}
	if settings := a.antigravitySettingsJSON(); settings != "" {
		cmd += " --settings " + shellQuote(settings)
	}
	return cmd
}

func (a *AntigravityAgent) antigravitySecretValues(env map[string]string, runtimeSecrets ...string) []string {
	candidates := []string{
		a.Cfg.APIKey,
		a.Cfg.EnvVars[antigravityGatewayAPIKey],
		a.Cfg.EnvVars[antigravityGeminiAPIKey],
		os.Getenv(antigravityGatewayAPIKey),
		os.Getenv(antigravityGeminiAPIKey),
	}
	if env != nil {
		candidates = append(candidates, env[antigravityGatewayAPIKey], env[antigravityGeminiAPIKey])
	}
	candidates = append(candidates, runtimeSecrets...)
	seen := make(map[string]struct{}, len(candidates))
	unique := candidates[:0]
	for _, value := range candidates {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	slices.Sort(unique)
	return unique
}

func maskAntigravitySecrets(value string, secrets ...string) string {
	if value == "" {
		return value
	}
	const redacted = "***REDACTED***"
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, redacted)
		}
	}
	return value
}

func antigravityRuntimeSecretProbeScript() string {
	return `printf '%s\0%s' "${` + antigravityGatewayAPIKey + `:-}" "${` + antigravityGeminiAPIKey + `:-}"`
}

// antigravityRuntimeSecretValues reads model-credential variables from the
// target shell's baseline environment, which may contain values from
// environment.env that Go cannot see. The script expands the values inside the
// target shell and returns them over stdout; the probe command itself never
// contains a credential. Any probe failure fails closed.
func antigravityRuntimeSecretValues(ctx context.Context, rt Runtime) ([]string, error) {
	if rt == nil {
		return nil, nil
	}
	result, err := rt.Exec(ctx, antigravityRuntimeSecretProbeScript(), ExecOptions{})
	if err != nil {
		return nil, fmt.Errorf("antigravity: cannot isolate the model credential: %w", err)
	}
	if result.ExitCode != 0 {
		return nil, fmt.Errorf(
			"antigravity: cannot isolate the model credential: exit %d: %s",
			result.ExitCode, strings.TrimSpace(result.Stderr),
		)
	}
	return strings.Split(result.Stdout, "\x00"), nil
}

func checkAntigravityPromptSize(prompt string) error {
	if len(prompt) <= antigravityMaxPromptBytes {
		return nil
	}
	return fmt.Errorf(
		"antigravity prompt is %d bytes, exceeding the agy argv-safe limit of %d bytes; "+
			"the prompt is passed as one argv element (-p) and file delivery still expands it into argv, "+
			"so split the eval into smaller cases",
		len(prompt), antigravityMaxPromptBytes,
	)
}

type antigravityMCPState struct {
	path       string
	dir        string
	backup     []byte
	hadFile    bool
	dirCreated bool
	installed  bool
}

const (
	antigravitySymlinkDirExit  = 41
	antigravitySymlinkFileExit = 42
)

// checkAntigravityMCPPathSymlinks refuses to follow a symlinked directory or
// config path. It runs in the target shell so Docker/OpenSandbox runtimes get
// the same protection as the local runtime.
func checkAntigravityMCPPathSymlinks(ctx context.Context, rt Runtime, dir, path string) error {
	command := fmt.Sprintf(
		"if [ -L %s ]; then exit %d; fi\nif [ -L %s ]; then exit %d; fi",
		shellQuote(dir), antigravitySymlinkDirExit, shellQuote(path), antigravitySymlinkFileExit,
	)
	result, err := rt.Exec(ctx, command, ExecOptions{})
	if err != nil {
		return fmt.Errorf("check antigravity MCP config symlinks: %w", err)
	}
	switch result.ExitCode {
	case 0:
		return nil
	case antigravitySymlinkDirExit:
		return fmt.Errorf("antigravity MCP config directory %s is a symlink; refusing to write through it", dir)
	case antigravitySymlinkFileExit:
		return fmt.Errorf("antigravity MCP config %s is a symlink; refusing to write through it", path)
	default:
		return fmt.Errorf("check antigravity MCP config symlinks: exit %d: %s", result.ExitCode, strings.TrimSpace(result.Stderr))
	}
}

func checkAntigravityMCPConfigSecrets(mcpConfig antigravityMCPFile, secrets []string) error {
	for name, server := range mcpConfig.MCPServers {
		values := []string{name, server.Command, server.ServerURL}
		values = append(values, server.Args...)
		for key, value := range server.Env {
			values = append(values, key, value)
		}
		for key, value := range server.Headers {
			values = append(values, key, value)
		}
		for _, value := range values {
			for _, secret := range secrets {
				if secret != "" && strings.Contains(value, secret) {
					return errors.New("antigravity MCP config would copy the resolved model credential; configure a separate credential for MCP servers")
				}
			}
		}
	}
	return nil
}

func createAntigravityMCPStage(ctx context.Context, rt Runtime, filePath string) (string, error) {
	stageResult, err := rt.Exec(
		ctx,
		"umask 077 && mktemp "+shellQuote(filePath+".tmp.XXXXXX"),
		ExecOptions{},
	)
	if err != nil {
		return "", fmt.Errorf("create temporary antigravity MCP config: %w", err)
	}
	if stageResult.ExitCode != 0 {
		return "", fmt.Errorf("create temporary antigravity MCP config: exit %d: %s", stageResult.ExitCode, strings.TrimSpace(stageResult.Stderr))
	}
	stagePath := strings.TrimSpace(stageResult.Stdout)
	if stagePath == "" {
		return "", errors.New("create temporary antigravity MCP config: no path returned")
	}
	return stagePath, nil
}

func removeAntigravityMCPStage(ctx context.Context, rt Runtime, dir, stagePath string, cause error) error {
	cleanupCtx, cancel := sessionCleanupContext(ctx)
	defer cancel()
	if err := checkAntigravityMCPPathSymlinks(cleanupCtx, rt, dir, stagePath); err != nil {
		return fmt.Errorf("%w; refusing to remove temporary MCP config %s: %w", cause, stagePath, err)
	}
	removeResult, removeErr := rt.Exec(cleanupCtx, "rm -f -- "+shellQuote(stagePath), ExecOptions{})
	if removeErr != nil {
		return fmt.Errorf("%w; remove temporary antigravity MCP config: %w", cause, removeErr)
	}
	if removeResult.ExitCode != 0 {
		return fmt.Errorf("%w; remove temporary antigravity MCP config: exit %d", cause, removeResult.ExitCode)
	}
	return cause
}

func secureAntigravityMCPStage(ctx context.Context, rt Runtime, stagePath string) error {
	chmodResult, err := rt.Exec(ctx, "chmod 600 "+shellQuote(stagePath), ExecOptions{})
	if err != nil {
		return fmt.Errorf("secure temporary antigravity MCP config: %w", err)
	}
	if chmodResult.ExitCode != 0 {
		return fmt.Errorf("secure temporary antigravity MCP config: exit %d: %s", chmodResult.ExitCode, strings.TrimSpace(chmodResult.Stderr))
	}
	return nil
}

// replaceAntigravityMCPConfig stages content beside the verified destination
// and renames it into place, leaving the destination untouched on failure.
func replaceAntigravityMCPConfig(ctx context.Context, rt Runtime, dir, filePath, content string) error {
	if err := checkAntigravityMCPPathSymlinks(ctx, rt, dir, filePath); err != nil {
		return err
	}
	stagePath, err := createAntigravityMCPStage(ctx, rt, filePath)
	if err != nil {
		return err
	}
	if err := checkAntigravityMCPPathSymlinks(ctx, rt, dir, stagePath); err != nil {
		return removeAntigravityMCPStage(ctx, rt, dir, stagePath, err)
	}
	if err := persistRuntimeArtifact(ctx, rt, stagePath, content); err != nil {
		cause := fmt.Errorf("stage antigravity MCP config: %w", err)
		if symlinkErr := checkAntigravityMCPPathSymlinks(ctx, rt, dir, filePath); symlinkErr != nil {
			cause = symlinkErr
		}
		return removeAntigravityMCPStage(ctx, rt, dir, stagePath, cause)
	}
	if err := checkAntigravityMCPPathSymlinks(ctx, rt, dir, stagePath); err != nil {
		return removeAntigravityMCPStage(ctx, rt, dir, stagePath, err)
	}
	if err := secureAntigravityMCPStage(ctx, rt, stagePath); err != nil {
		return removeAntigravityMCPStage(ctx, rt, dir, stagePath, err)
	}
	if err := checkAntigravityMCPPathSymlinks(ctx, rt, dir, stagePath); err != nil {
		return removeAntigravityMCPStage(ctx, rt, dir, stagePath, err)
	}
	if err := checkAntigravityMCPPathSymlinks(ctx, rt, dir, filePath); err != nil {
		return removeAntigravityMCPStage(ctx, rt, dir, stagePath, err)
	}
	moveResult, err := rt.Exec(ctx, "mv -f -- "+shellQuote(stagePath)+" "+shellQuote(filePath), ExecOptions{})
	if err != nil {
		return removeAntigravityMCPStage(ctx, rt, dir, stagePath, fmt.Errorf("replace antigravity MCP config: %w", err))
	}
	if moveResult.ExitCode != 0 {
		return removeAntigravityMCPStage(
			ctx, rt, dir, stagePath,
			fmt.Errorf("replace antigravity MCP config: exit %d: %s", moveResult.ExitCode, strings.TrimSpace(moveResult.Stderr)),
		)
	}
	return nil
}

func (s *antigravityMCPState) restore(ctx context.Context, rt Runtime) error {
	if s == nil || s.path == "" {
		return nil
	}
	cleanupCtx, cancel := sessionCleanupContext(ctx)
	defer cancel()
	if !s.installed {
		// A failed initial replacement left the destination untouched.
		if s.dirCreated {
			_, _ = rt.Exec(cleanupCtx, "rmdir -- "+shellQuote(s.dir)+" 2>/dev/null || true", ExecOptions{})
		}
		return nil
	}
	if s.hadFile {
		return s.restoreExisting(cleanupCtx, rt)
	}
	if err := checkAntigravityMCPPathSymlinks(cleanupCtx, rt, s.dir, s.path); err != nil {
		logging.WarnContextf(cleanupCtx, "AntigravityAgent: refusing to remove %s: %v", s.path, err)
		return err
	}
	if result, err := rt.Exec(cleanupCtx, "rm -f -- "+shellQuote(s.path), ExecOptions{}); err != nil || result.ExitCode != 0 {
		logging.WarnContextf(cleanupCtx, "AntigravityAgent: failed to remove %s: err=%v exit=%d", s.path, err, result.ExitCode)
		if err != nil {
			return fmt.Errorf("remove antigravity MCP config %s: %w", s.path, err)
		}
		return fmt.Errorf("remove antigravity MCP config %s: exit %d", s.path, result.ExitCode)
	}
	if s.dirCreated {
		_, _ = rt.Exec(cleanupCtx, "rmdir -- "+shellQuote(s.dir)+" 2>/dev/null || true", ExecOptions{})
	}
	return nil
}

func (s *antigravityMCPState) restoreExisting(cleanupCtx context.Context, rt Runtime) error {
	if err := checkAntigravityMCPPathSymlinks(cleanupCtx, rt, s.dir, s.path); err != nil {
		logging.WarnContextf(cleanupCtx, "AntigravityAgent: refusing to restore %s: %v", s.path, err)
		return err
	}
	if err := replaceAntigravityMCPConfig(cleanupCtx, rt, s.dir, s.path, string(s.backup)); err != nil {
		logging.WarnContextf(cleanupCtx, "AntigravityAgent: failed to restore %s: %v", s.path, err)
		return s.removeAfterRestoreFailure(cleanupCtx, rt, err)
	}
	return nil
}

func (s *antigravityMCPState) removeAfterRestoreFailure(cleanupCtx context.Context, rt Runtime, cause error) error {
	restoreErr := fmt.Errorf("restore antigravity MCP config %s: %w", s.path, cause)
	if err := checkAntigravityMCPPathSymlinks(cleanupCtx, rt, s.dir, s.path); err != nil {
		logging.WarnContextf(cleanupCtx, "AntigravityAgent: refusing to remove un-restored %s: %v", s.path, err)
		return fmt.Errorf("%w; refusing to remove the file: %w", restoreErr, err)
	}
	removeResult, removeErr := rt.Exec(cleanupCtx, "rm -f -- "+shellQuote(s.path), ExecOptions{})
	if removeErr != nil || removeResult.ExitCode != 0 {
		logging.WarnContextf(cleanupCtx, "AntigravityAgent: failed to remove un-restored %s: err=%v exit=%d", s.path, removeErr, removeResult.ExitCode)
		if removeErr != nil {
			return fmt.Errorf("%w; failed to remove the file: %w", restoreErr, removeErr)
		}
		return fmt.Errorf("%w; failed to remove the file: exit %d", restoreErr, removeResult.ExitCode)
	}
	return restoreErr
}

// writeAntigravityMCPConfig writes the per-runtime MCP config to the workspace
// path agy reads in headless mode, backing up any pre-existing file so it can
// be restored. The file holds resolved MCP secrets, so it is owner-only (0600)
// and never logged.
func writeAntigravityMCPConfig(ctx context.Context, rt Runtime, secrets []string) (*antigravityMCPState, error) {
	servers := antigravityMCPForRuntime(rt)
	if len(servers) == 0 {
		return &antigravityMCPState{}, nil
	}
	mcpFile, err := resolveAntigravityMCPFile(servers)
	if err != nil {
		return nil, err
	}
	if err := checkAntigravityMCPConfigSecrets(mcpFile, secrets); err != nil {
		return nil, err
	}
	mcpConfig, err := json.Marshal(mcpFile)
	if err != nil {
		return nil, fmt.Errorf("encode antigravity MCP config: %w", err)
	}
	dir := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents")
	mcpPath := targetPathJoin(rt.Shell().GOOS, dir, "mcp_config.json")
	state := &antigravityMCPState{path: mcpPath, dir: dir}
	if err := checkAntigravityMCPPathSymlinks(ctx, rt, dir, mcpPath); err != nil {
		return nil, err
	}
	if existing, readErr := rt.ReadFile(ctx, mcpPath); readErr == nil {
		state.hadFile = true
		state.backup = existing
	} else if !errors.Is(readErr, runtime.ErrFileNotFound) {
		return nil, fmt.Errorf("read existing antigravity MCP config: %w", readErr)
	}
	prep, err := rt.Exec(ctx,
		"if [ -d "+shellQuote(dir)+" ]; then printf exists; else mkdir -p -m 700 -- "+shellQuote(dir)+" && printf created; fi",
		ExecOptions{})
	if err != nil {
		return nil, fmt.Errorf("prepare antigravity MCP config directory: %w", err)
	}
	if prep.ExitCode != 0 {
		return nil, fmt.Errorf("prepare antigravity MCP config directory: exit %d: %s", prep.ExitCode, strings.TrimSpace(prep.Stderr))
	}
	state.dirCreated = strings.TrimSpace(prep.Stdout) == "created"
	if err := checkAntigravityMCPPathSymlinks(ctx, rt, dir, mcpPath); err != nil {
		return nil, err
	}
	if err := replaceAntigravityMCPConfig(ctx, rt, dir, mcpPath, string(mcpConfig)); err != nil {
		_ = state.restore(ctx, rt)
		return nil, err
	}
	state.installed = true
	return state, nil
}

type antigravityInvocation struct {
	command  string
	delivery *PromptDeliveryMetadata
	mcp      *antigravityMCPState
}

func (a *AntigravityAgent) prepareAntigravityInvocation(ctx context.Context, rt Runtime, opts ExecOptions, prompt, sessionID string, secrets []string) (*antigravityInvocation, error) {
	mcpState, err := writeAntigravityMCPConfig(ctx, rt, secrets)
	if err != nil {
		return nil, err
	}
	baseCmd := a.antigravityChatCommand(sessionID)
	inline := func(value string) string { return baseCmd + " -p " + shellQuote(value) }
	cmd, delivery, err := deliverPrompt(ctx, rt, opts, prompt, promptCommandBuilder{
		Inline:     inline,
		InlineSize: func(value string) int { return len([]byte(inline(value))) },
		StdinFile:  func(path string) string { return baseCmd + ` -p "$(cat ` + shellQuote(path) + `)"` },
	})
	if err != nil {
		_ = mcpState.restore(ctx, rt)
		return nil, err
	}
	return &antigravityInvocation{command: cmd, delivery: delivery, mcp: mcpState}, nil
}

func (a *AntigravityAgent) applyAntigravityUsage(res *SessionResult, cumulative antigravityUsage) {
	key := res.SessionID
	var previous antigravityUsage
	if key != "" {
		a.usageMu.Lock()
		if a.lastUsage == nil {
			a.lastUsage = make(map[string]antigravityUsage)
		}
		previous = a.lastUsage[key]
		a.lastUsage[key] = cumulative
		a.usageMu.Unlock()
	}
	delta := cumulative.delta(previous)
	res.InputTokens = intValue(delta.InputTokens)
	res.OutputTokens = intValue(delta.OutputTokens)
	counts := tokenusage.Counts{
		InputTokens:     delta.InputTokens,
		OutputTokens:    delta.OutputTokens,
		CacheReadTokens: delta.CacheReadTokens,
		TotalTokens:     delta.TotalTokens,
	}
	if counts.Known() {
		res.Usage = &counts
	}
}

func (a *AntigravityAgent) execute(ctx context.Context, rt Runtime, opts ExecOptions, prompt, sessionID string) (finalResult *SessionResult, finalErr error) {
	defer func() { a.annotateSessionResult(finalResult) }()
	if err := checkAntigravityPromptSize(prompt); err != nil {
		return nil, err
	}
	if err := requireBashTargetShell(rt); err != nil {
		return nil, fmt.Errorf("antigravity: %w", err)
	}
	start := time.Now()
	opts = a.mergeExecOptionsEnv(ctx, opts, a.antigravityRunEnvVars(), a.buildAgentObservabilityAttrs(nil))
	ctx = observability.ContextWithConfiguredAgentSpanAttributes(ctx, opts.Env)
	runtimeSecrets, err := antigravityRuntimeSecretValues(ctx, rt)
	if err != nil {
		return &SessionResult{
			Engine: a.Name(), ExitCode: 1, DurationMs: time.Since(start).Milliseconds(), Artifacts: &SessionArtifacts{},
		}, err
	}
	secrets := a.antigravitySecretValues(opts.Env, runtimeSecrets...)

	invocation, err := a.prepareAntigravityInvocation(ctx, rt, opts, prompt, sessionID, secrets)
	if err != nil {
		return &SessionResult{
			Engine: a.Name(), ExitCode: 1, DurationMs: time.Since(start).Milliseconds(), Artifacts: &SessionArtifacts{},
		}, err
	}

	out, execErr := rt.Exec(ctx, invocation.command, opts)
	safeStdout := maskAntigravitySecrets(out.Stdout, secrets...)
	safeStderr := maskAntigravitySecrets(out.Stderr, secrets...)
	res := &SessionResult{
		Engine:     a.Name(),
		ExitCode:   out.ExitCode,
		DurationMs: time.Since(start).Milliseconds(),
		Stderr:     safeStderr,
		Artifacts:  &SessionArtifacts{},
	}
	res.recordPromptDelivery(invocation.delivery)
	defer func() {
		if restoreErr := invocation.mcp.restore(ctx, rt); restoreErr != nil {
			res.Warnings = appendUniqueWarning(res.Warnings, "Antigravity MCP config restore failed: "+restoreErr.Error())
		}
	}()

	cleanupCtx, cleanupCancel := sessionCleanupContext(ctx)
	defer cleanupCancel()
	if file, persistErr := persistSessionArtifact(cleanupCtx, rt, opts.ArtifactDir, "stdout.jsonl", safeStdout); persistErr == nil && opts.ArtifactDir == "" {
		res.Artifacts.GeneratedFiles = append(res.Artifacts.GeneratedFiles, file)
	}

	cumulative, parseErr := parseAntigravityEvents(safeStdout, prompt, res, sessionID)
	if parseErr == nil {
		a.applyAntigravityUsage(res, cumulative)
	}
	switch {
	case execErr != nil:
		err = fmt.Errorf("antigravity run failed: %w", execErr)
	case out.ExitCode != 0:
		err = fmt.Errorf("antigravity run failed (exit %d): %s", out.ExitCode, safeStderr)
	case parseErr != nil:
		err = parseErr
	default:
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

type antigravityUsage struct {
	InputTokens     *int `json:"input_tokens"`
	OutputTokens    *int `json:"output_tokens"`
	ThinkingTokens  *int `json:"thinking_tokens"`
	CacheReadTokens *int `json:"cache_read_tokens"`
	TotalTokens     *int `json:"total_tokens"`
}

func (u antigravityUsage) delta(previous antigravityUsage) antigravityUsage {
	return antigravityUsage{
		InputTokens:     subtractInt(u.InputTokens, previous.InputTokens),
		OutputTokens:    subtractInt(u.OutputTokens, previous.OutputTokens),
		ThinkingTokens:  subtractInt(u.ThinkingTokens, previous.ThinkingTokens),
		CacheReadTokens: subtractInt(u.CacheReadTokens, previous.CacheReadTokens),
		TotalTokens:     subtractInt(u.TotalTokens, previous.TotalTokens),
	}
}

func subtractInt(current, previous *int) *int {
	if current == nil {
		return nil
	}
	value := *current
	if previous != nil {
		value -= *previous
	}
	if value < 0 {
		value = 0
	}
	return new(value)
}

func intValue(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

type antigravityEvent struct {
	Event          string                 `json:"event"`
	ConversationID string                 `json:"conversation_id"`
	Init           *antigravityInit       `json:"init"`
	StepUpdate     *antigravityStepUpdate `json:"step_update"`
	Result         *antigravityResult     `json:"result"`
}

type antigravityInit struct {
	Model          string `json:"model"`
	Cwd            string `json:"cwd"`
	PermissionMode string `json:"permission_mode"`
}

type antigravityStepUpdate struct {
	ConversationID string               `json:"conversation_id"`
	StepIndex      int                  `json:"step_index"`
	State          string               `json:"state"`
	StepType       string               `json:"step_type"`
	TextDelta      string               `json:"text_delta"`
	ToolName       string               `json:"tool_name"`
	ToolInfo       *antigravityToolInfo `json:"tool_info"`
}

type antigravityToolInfo struct {
	Name       string                `json:"name"`
	Parameters json.RawMessage       `json:"parameters"`
	Output     json.RawMessage       `json:"output"`
	Error      *antigravityToolError `json:"error"`
}

type antigravityToolError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type antigravityResult struct {
	ConversationID  string                    `json:"conversation_id"`
	Status          string                    `json:"status"`
	Response        string                    `json:"response"`
	Error           string                    `json:"error"`
	NumTurns        int                       `json:"num_turns"`
	DurationSeconds float64                   `json:"duration_seconds"`
	Usage           *antigravityUsage         `json:"usage"`
	DeniedActions   []antigravityDeniedAction `json:"denied_actions"`
	FinishedReason  string                    `json:"finished_reason"`
}

type antigravityDeniedAction struct {
	Action      string `json:"action"`
	DisplayName string `json:"display_name"`
}

type antigravityParseState struct {
	res        *SessionResult
	streamed   strings.Builder
	final      *antigravityResult
	toolStates map[int]*antigravityToolState
}

type antigravityToolState struct {
	callID   string
	recorded bool
}

func parseAntigravityEvents(output, instruction string, res *SessionResult, expectedSessionID string) (antigravityUsage, error) {
	res.Transcript = transcript.Transcript{{Role: transcript.RoleUser, Content: instruction, Turn: 1}}
	state := &antigravityParseState{res: res, toolStates: make(map[int]*antigravityToolState)}
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		event, err := decodeAntigravityEvent(line)
		if err != nil {
			return antigravityUsage{}, err
		}
		if err := state.apply(event); err != nil {
			return antigravityUsage{}, err
		}
	}
	return state.finish(expectedSessionID)
}

func decodeAntigravityEvent(line string) (antigravityEvent, error) {
	var event antigravityEvent
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		return event, fmt.Errorf("invalid antigravity event: %w", err)
	}
	if event.Event == "" && event.Result == nil && event.StepUpdate == nil && event.Init == nil {
		// Tolerate a bare --output-format json envelope on one line.
		var envelope antigravityResult
		if err := json.Unmarshal([]byte(line), &envelope); err == nil && envelope.Status != "" {
			event.Event = antigravityEventResult
			event.Result = &envelope
		}
	}
	return event, nil
}

func (s *antigravityParseState) apply(event antigravityEvent) error {
	switch event.Event {
	case antigravityEventInit:
		if err := recordAntigravitySession(s.res, event.ConversationID); err != nil {
			return err
		}
		if event.Init != nil && event.Init.Model != "" {
			s.res.Model = event.Init.Model
		}
	case antigravityEventStepUpdate:
		if event.StepUpdate == nil {
			return nil
		}
		if err := recordAntigravitySession(s.res, event.StepUpdate.ConversationID); err != nil {
			return err
		}
		applyAntigravityStep(s.res, event.StepUpdate, &s.streamed, s.toolStates)
	case antigravityEventResult:
		if event.Result == nil {
			return nil
		}
		if err := recordAntigravitySession(s.res, event.Result.ConversationID); err != nil {
			return err
		}
		s.final = event.Result
	}
	return nil
}

func (s *antigravityParseState) finish(expectedSessionID string) (antigravityUsage, error) {
	if s.final == nil {
		return antigravityUsage{}, errors.New("antigravity stream ended without result")
	}
	if status := strings.TrimSpace(s.final.Status); !strings.EqualFold(status, "SUCCESS") {
		detail := strings.TrimSpace(s.final.Error)
		if detail == "" {
			detail = "no error detail"
		}
		return antigravityUsage{}, fmt.Errorf("antigravity run ended with status %q: %s", status, detail)
	}
	message := strings.TrimSpace(s.final.Response)
	if message == "" {
		message = strings.TrimSpace(s.streamed.String())
	}
	if message == "" {
		return antigravityUsage{}, errors.New("antigravity returned no assistant message")
	}
	s.res.FinalMessage = message
	s.res.Transcript = append(s.res.Transcript, transcript.Message{
		Role: transcript.RoleAssistant, Content: message, Turn: 1,
	})
	if expectedSessionID != "" && s.res.SessionID != expectedSessionID {
		return antigravityUsage{}, errors.New("antigravity did not resume the requested session")
	}
	if len(s.final.DeniedActions) > 0 {
		labels := make([]string, 0, len(s.final.DeniedActions))
		for _, denied := range s.final.DeniedActions {
			if label := antigravityDeniedLabel(denied); label != "" {
				labels = append(labels, label)
			}
		}
		s.res.Warnings = appendUniqueWarning(s.res.Warnings, fmt.Sprintf(
			"antigravity auto-denied tool actions (%s); headless mode cannot prompt for tool permissions",
			strings.Join(labels, ", "),
		))
	}
	if s.final.Usage == nil {
		return antigravityUsage{}, nil
	}
	return *s.final.Usage, nil
}

func antigravityDeniedLabel(denied antigravityDeniedAction) string {
	label := strings.TrimSpace(denied.Action)
	if name := strings.TrimSpace(denied.DisplayName); name != "" {
		label += ":" + name
	}
	return label
}

func recordAntigravitySession(res *SessionResult, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	if res.SessionID != "" && res.SessionID != sessionID {
		return errors.New("antigravity session changed during run")
	}
	res.SessionID = sessionID
	return nil
}

func applyAntigravityStep(res *SessionResult, step *antigravityStepUpdate, streamed *strings.Builder, toolStates map[int]*antigravityToolState) {
	switch step.StepType {
	case "agent_response":
		streamed.WriteString(step.TextDelta)
	case "tool":
		toolState := toolStates[step.StepIndex]
		if toolState == nil {
			callID := fmt.Sprintf("agy-step-%d", step.StepIndex)
			var name string
			var parameters json.RawMessage
			if step.ToolInfo != nil {
				name = strings.TrimSpace(step.ToolInfo.Name)
				parameters = step.ToolInfo.Parameters
			}
			if name == "" {
				name = strings.TrimSpace(step.ToolName)
			}
			res.Transcript = append(res.Transcript, transcript.Message{
				Role: transcript.RoleToolCall, Turn: 1,
				ToolCall: &transcript.ToolCallInfo{
					ID:        callID,
					Name:      name,
					Arguments: antigravityToolArguments(parameters),
				},
			})
			toolState = &antigravityToolState{callID: callID}
			toolStates[step.StepIndex] = toolState
		}
		if toolState.recorded {
			return
		}
		status, content, ok := antigravityToolResult(step)
		if !ok {
			return
		}
		res.Transcript = append(res.Transcript, transcript.Message{
			Role: transcript.RoleToolResult, Turn: 1,
			ToolResult: &transcript.ToolResultInfo{
				CallID:  toolState.callID,
				Status:  status,
				Content: content,
			},
		})
		toolState.recorded = true
	}
}

func antigravityToolResult(step *antigravityStepUpdate) (status, content string, ok bool) {
	state := strings.TrimSpace(step.State)
	done := strings.EqualFold(state, "DONE")
	failed := strings.EqualFold(state, "ERROR")
	hasOutput := step.ToolInfo != nil && len(step.ToolInfo.Output) > 0 && strings.TrimSpace(string(step.ToolInfo.Output)) != copilotNullJSON
	hasError := step.ToolInfo != nil && step.ToolInfo.Error != nil
	if !done && !failed && !hasOutput && !hasError {
		return "", "", false
	}
	if failed || hasError {
		var err *antigravityToolError
		if step.ToolInfo != nil {
			err = step.ToolInfo.Error
		}
		return toolStatusError, antigravityToolErrorText(err), true
	}
	if step.ToolInfo != nil {
		content = antigravityToolOutput(step.ToolInfo.Output)
	}
	return toolStatusSuccess, content, true
}

func antigravityToolArguments(raw json.RawMessage) map[string]any {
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

func antigravityToolOutput(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == copilotNullJSON {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return strings.TrimSpace(string(raw))
}

func antigravityToolErrorText(err *antigravityToolError) string {
	if err == nil {
		return ""
	}
	if message := strings.TrimSpace(err.Message); message != "" {
		return message
	}
	return strings.TrimSpace(err.Type)
}

var (
	_ RuntimeReleaser           = (*AntigravityAgent)(nil)
	_ StrictSessionResumer      = (*AntigravityAgent)(nil)
	_ IncrementalSessionResumer = (*AntigravityAgent)(nil)
)
