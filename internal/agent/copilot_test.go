package agent

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/platform"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

const (
	copilotMockKey   = "mock-copilot-key-408"
	copilotStart     = `{"type":"session.start","data":{"sessionId":"session-408","selectedModel":"mock-model"}}`
	copilotResult    = `{"type":"result","sessionId":"session-408","exitCode":0}`
	copilotMockModel = "mock-model-408"
	copilotFinalText = "final answer"
	// copilotPromptInlineMode is deliverPrompt's inline mode label. It has no
	// exported constant, so name it here instead of repeating the literal.
	copilotPromptInlineMode = "inline"
)

func TestCopilotConfiguration(t *testing.T) {
	t.Parallel()
	for _, name := range []string{agentkind.Copilot, agentkind.CopilotCLIAlias} {
		if !agentkind.IsBuiltin(name) || !agentkind.SupportsVersion(name) {
			t.Fatalf("unexpected built-in/version support for %s", name)
		}
		capabilities := CapabilitiesForEngine(name)
		if capabilities.Protocol != ProtocolOpenAI || capabilities.ModelPolicy != ModelPolicyPassthrough ||
			!capabilities.SupportsBaseURL || !capabilities.SupportsVersion {
			t.Fatalf("capabilities for %s = %+v", name, capabilities)
		}
		ag, err := DetectAgent(name, Config{})
		if err != nil {
			t.Fatal(err)
		}
		copilot, ok := ag.(*CopilotAgent)
		if !ok {
			t.Fatalf("adapter = %T, want *CopilotAgent", ag)
		}
		if copilot.SkillPath() != ".github/skills" || copilot.Cfg.CheckCmd != "command -v copilot" || copilot.Cfg.VersionCmd != copilotVersionCmd {
			t.Fatalf("defaults for %s = %+v", name, copilot.Cfg)
		}
	}
}

func TestCopilotWrapperCannotReachBuiltin(t *testing.T) {
	t.Parallel()
	for _, name := range []string{agentkind.Copilot, agentkind.CopilotCLIAlias} {
		engine := config.EngineConfig{
			Name: name,
			Custom: &config.CustomEngineConfig{
				Transport: "local",
				Local:     &config.CustomLocalConfig{Command: "wrapper"},
			},
		}
		runner := credential.ResolveRunnerConfig(engine, nil, credential.CLIOverrides{})
		_, err := DetectAgentWithResolvedConfig(ResolveAdapterConfig(runner, nil))
		if err == nil || !strings.Contains(err.Error(), "GitHub Copilot CLI") {
			t.Errorf("%s: got %v, want GitHub Copilot CLI rename instructions", name, err)
		}
		if _, err := DetectAgent(name, Config{Custom: engine.Custom}); err == nil || err.Error() != agentkind.CopilotCustomConflict {
			t.Errorf("%s direct detect: got %v, want %q", name, err, agentkind.CopilotCustomConflict)
		}
	}
}

func TestCopilotCredentialResolution(t *testing.T) {
	t.Setenv("DASHSCOPE_API_KEY", copilotMockKey)
	t.Setenv("DASHSCOPE_BASE_URL", "http://127.0.0.1:18080/v1")
	t.Setenv("DASHSCOPE_MODEL", "")

	runner := credential.ResolveRunnerConfig(config.EngineConfig{
		Name: agentkind.Copilot,
		Model: config.ModelConfig{
			Provider: "dashscope",
			Name:     copilotMockModel,
		},
	}, nil, credential.CLIOverrides{})
	applied := ResolveAdapterConfig(runner, nil)
	if applied.Protocol != string(ProtocolOpenAI) || applied.AppliedProvider != "dashscope" ||
		applied.AppliedModel != copilotMockModel || applied.AppliedBaseURL != "http://127.0.0.1:18080/v1" ||
		applied.AppliedAPIKey != copilotMockKey {
		t.Fatalf("unexpected resolved connection: %+v", applied)
	}
	ag, err := DetectAgentWithResolvedConfig(applied)
	if err != nil {
		t.Fatal(err)
	}
	copilot, ok := ag.(*CopilotAgent)
	if !ok {
		t.Fatalf("adapter = %T, want *CopilotAgent", ag)
	}
	env := copilot.copilotRunEnvVars()
	if env[copilotProviderBaseURL] != "http://127.0.0.1:18080/v1" ||
		env[copilotProviderAPIKey] != copilotMockKey ||
		env[copilotProviderType] != agentProviderOpenAI ||
		env[copilotModelEnv] != copilotMockModel {
		t.Fatalf("copilot env = %#v", env)
	}
}

func TestCopilotInstallCommand(t *testing.T) {
	t.Parallel()
	cmd := defaultCopilotInstallCmdForVersion("")
	for _, want := range []string{
		copilotVersionCmd,
		`1\.0\.126`,
		"npm install -g --include=optional '@github/copilot@1.0.126'",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("default install command missing %q:\n%s", want, cmd)
		}
	}
	configured := defaultCopilotInstallCmdForVersion("1.2.3")
	if !strings.Contains(configured, `1\.2\.3`) || !strings.Contains(configured, "'@github/copilot@1.2.3'") {
		t.Fatalf("configured install command:\n%s", configured)
	}
	if strings.Contains(cmd, "if command -v copilot >/dev/null 2>&1; then exit 0; fi") {
		t.Fatalf("default install must use the version-aware Copilot guard:\n%s", cmd)
	}
}

// A runner image without Copilot CLI must fail with a hint that names the
// pinned image, so an Action user is not left with a bare "command not found".
func TestCopilotMissingCLIFailureNamesThePinnedImage(t *testing.T) {
	t.Parallel()
	ag := NewCopilotAgent(Config{})

	rt := newCopilotTestRuntime(t, runtime.ExecResult{ExitCode: 127, Stderr: "copilot: command not found\n"})
	rt.missingCopilot = true
	_, err := ag.InspectRuntime(context.Background(), rt)
	if err == nil || !strings.Contains(err.Error(), "the pinned runner image may not include the Copilot CLI") {
		t.Fatalf("version-check error = %v, want the pinned-image hint", err)
	}

	rt = newCopilotTestRuntime(t, runtime.ExecResult{})
	rt.missingCopilot = true
	_, runErr := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if runErr == nil || !strings.Contains(runErr.Error(), "the pinned runner image may not include the Copilot CLI") {
		t.Fatalf("run error = %v, want the pinned-image hint", runErr)
	}
	if rt.runCommand != "" {
		t.Fatalf("missing CLI must fail before invoking copilot: %s", rt.runCommand)
	}
}

func TestInstalledCopilotVersionGuardAcceptsBannerPeriod(t *testing.T) {
	if platform.Host().Target.GOOS == platform.GOOSWindows {
		t.Skip("POSIX shell fixture")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, copilotBinary)
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' 'GitHub Copilot CLI 1.0.126.'\n"), 0o700); err != nil { // #nosec G302,G306 -- private test CLI must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	guard := installedCopilotVersionGuard("1.0.126")
	if err := exec.CommandContext(t.Context(), "bash", "-c", guard+"\nexit 1").Run(); err != nil {
		t.Fatalf("guard rejected matching banner: %v\n%s", err, guard)
	}
	if err := exec.CommandContext(t.Context(), "bash", "-c", installedCopilotVersionGuard("1.0.1260")+"\nexit 1").Run(); err == nil {
		t.Fatal("guard accepted a longer version sharing the 1.0.126 prefix")
	}
	notMatch := installedCopilotVersionGuard("1.0.125")
	if err := exec.CommandContext(t.Context(), "bash", "-c", notMatch+"\nexit 1").Run(); err == nil {
		t.Fatalf("guard accepted wrong version: %s", notMatch)
	}
}

func TestCopilotChatCommandAndEnv(t *testing.T) {
	t.Parallel()
	byok := NewCopilotAgent(Config{
		APIKey:    copilotMockKey,
		BaseURL:   "http://127.0.0.1:18080/v1",
		ModelName: copilotMockModel,
	})
	env := byok.copilotRunEnvVars()
	if env[copilotProviderAPIKey] != copilotMockKey || env[copilotProviderBaseURL] != "http://127.0.0.1:18080/v1" ||
		env[copilotProviderType] != agentProviderOpenAI || env[copilotModelEnv] != copilotMockModel {
		t.Fatalf("BYOK env = %#v", env)
	}
	cmd := byok.copilotChatCommand("/tmp/usage.json", "/tmp/mcp.json", "session-408", copilotCredentialPlan{byok: true, secretEnvNames: []string{copilotProviderAPIKey}})
	for _, want := range []string{
		"copilot --output-format json",
		"--no-auto-update",
		"--allow-all-tools",
		"--no-color",
		"--additional-mcp-config '@/tmp/mcp.json'",
		"--resume 'session-408'",
		"--usage-output-file '/tmp/usage.json'",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command missing %q: %s", want, cmd)
		}
	}
	if strings.Contains(cmd, "--model ") {
		t.Fatalf("BYOK command should use COPILOT_MODEL instead of --model: %s", cmd)
	}
	if !strings.Contains(cmd, "--secret-env-vars=COPILOT_PROVIDER_API_KEY") {
		t.Fatalf("BYOK command should remove the provider key from tool environments: %s", cmd)
	}

	login := NewCopilotAgent(Config{ModelName: "gpt-4.1"})
	loginCmd := login.copilotChatCommand("/tmp/usage.json", "", "", copilotCredentialPlan{})
	if !strings.Contains(loginCmd, "--model 'gpt-4.1'") {
		t.Fatal("login-mode command should pass --model")
	}
	if strings.Contains(loginCmd, "--secret-env-vars") {
		t.Fatalf("login-mode command should not add BYOK-only flags: %s", loginCmd)
	}
	if got := login.copilotRunEnvVars(); len(got) != 0 {
		t.Fatalf("login-mode env should not configure BYOK: %#v", got)
	}
}

func TestCopilotRunUsesStructuredOutputAndToolStatus(t *testing.T) { //nolint:cyclop,gocyclo // assertion-dense run test covers command, env, transcript, and tool status.
	t.Parallel()
	events := strings.Join([]string{
		copilotStart,
		`{"type":"assistant.message","data":{"content":"","outputTokens":3,"toolRequests":[{"toolCallId":"call-1","name":"bash","arguments":{"command":"echo ok"}}]}}`,
		`{"type":"tool.execution_start","data":{"toolCallId":"call-1","toolName":"bash","arguments":{"command":"echo ok"}}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call-1","success":true,"result":{"content":"ok\n"}}}`,
		`{"type":"assistant.message","data":{"content":"` + copilotFinalText + `","outputTokens":7,"toolRequests":[]}}`,
		copilotResult,
	}, "\n")
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: t.TempDir()}, []transcript.Message{{Role: transcript.RoleUser, Content: "say it"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.FinalMessage != copilotFinalText || res.SessionID != "session-408" || res.Turns != 1 {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(rt.runCommand, "--output-format json") || !strings.Contains(rt.runCommand, "--no-auto-update") ||
		!strings.Contains(rt.runCommand, "--allow-all-tools") || !strings.Contains(rt.runCommand, "--usage-output-file") ||
		!strings.Contains(rt.runCommand, "--secret-env-vars=") {
		t.Fatalf("run command = %s", rt.runCommand)
	}
	if rt.runEnv[copilotProviderAPIKey] != copilotMockKey || rt.runEnv[copilotModelEnv] != copilotMockModel {
		t.Fatalf("run env = %#v", rt.runEnv)
	}
	if len(res.Transcript) != 4 || res.Transcript[1].ToolCall.ID != "call-1" ||
		res.Transcript[2].ToolResult.Status != toolStatusSuccess ||
		res.Transcript[2].ToolResult.Content != "ok\n" || res.Transcript[3].Content != copilotFinalText {
		t.Fatalf("transcript = %#v", res.Transcript)
	}
	if strings.Contains(rt.runCommand, copilotMockKey) || strings.Contains(rt.lastUploaded(), copilotMockKey) {
		t.Fatal("API key leaked into command or uploaded MCP config")
	}
}

func TestCopilotDetectsBYOKFromProcessEnv(t *testing.T) {
	t.Setenv(copilotProviderBaseURL, "http://127.0.0.1:18080/v1")
	t.Setenv(copilotProviderAPIKey, copilotMockKey)
	ag := NewCopilotAgent(Config{ModelName: copilotMockModel})
	cmd := ag.copilotChatCommand("/tmp/usage.json", "", "", copilotCredentialPlan{byok: true, secretEnvNames: []string{copilotProviderAPIKey}})
	if !strings.Contains(cmd, "--secret-env-vars="+copilotProviderAPIKey) {
		t.Fatalf("process-env BYOK command must hide the provider key: %s", cmd)
	}
	if strings.Contains(cmd, "--model ") {
		t.Fatalf("process-env BYOK command should use COPILOT_MODEL instead of --model: %s", cmd)
	}
}

func TestCopilotToolFailureIsRecordedWhenProcessSucceeds(t *testing.T) {
	t.Parallel()
	events := strings.Join([]string{
		copilotStart,
		`{"type":"assistant.message","data":{"content":"","toolRequests":[{"toolCallId":"call-deny","name":"mcp_tool","arguments":{}}]}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call-deny","success":false,"error":{"message":"Permission denied"}}}`,
		`{"type":"assistant.message","data":{"content":"I could not call the tool."}}`,
		`{"type":"result","sessionId":"session-408","exitCode":0}`,
	}, "\n")
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
	res, err := NewCopilotAgent(Config{}).Run(context.Background(), rt, ExecOptions{ArtifactDir: t.TempDir()}, []transcript.Message{{Role: transcript.RoleUser, Content: "call it"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit code = %d, want process success", res.ExitCode)
	}
	if len(res.Transcript) != 4 || res.Transcript[2].ToolResult.Status != toolStatusError ||
		res.Transcript[2].ToolResult.Content != "Permission denied" {
		t.Fatalf("tool failure transcript = %#v", res.Transcript)
	}
}

func TestCopilotResumeAndPendingMCPStatus(t *testing.T) {
	t.Parallel()
	events := strings.Join([]string{
		`{"type":"session.resume","data":{"sessionId":"session-408","selectedModel":"mock-model"}}`,
		`{"type":"session.mcp_servers_loaded","data":{"servers":[{"name":"fixture","status":"pending"}]}}`,
		`{"type":"assistant.message","data":{"content":"resumed","toolRequests":[]}}`,
		`{"type":"result","sessionId":"session-408","exitCode":0}`,
	}, "\n")
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
	res, err := NewCopilotAgent(Config{}).RunTurn(
		context.Background(), rt, ExecOptions{ArtifactDir: t.TempDir()},
		transcript.Message{Content: "continue"}, "session-408",
	)
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != "session-408" || res.FinalMessage != "resumed" || !strings.Contains(rt.runCommand, "--resume 'session-408'") {
		t.Fatalf("resume result=%+v command=%s", res, rt.runCommand)
	}
}

func TestParseCopilotEventsRejectsBadStreams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		events   string
		session  string
		wantText string
	}{
		{"invalid JSON", "{", "", "invalid copilot event"},
		{"missing result", copilotStart, "", "without result"},
		{"session error", `{"type":"session.error","data":{"message":"endpoint unavailable"}}` + "\n" + copilotResult, "", "endpoint unavailable"},
		{"failed result", copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"partial"}}` + "\n" + `{"type":"result","sessionId":"session-408","exitCode":2}`, "", "exit code 2"},
		{"missing final answer", copilotStart + "\n" + `{"type":"result","sessionId":"session-408","exitCode":0}`, "", "no assistant message"},
		{"session changed", copilotStart + "\n" + `{"type":"result","sessionId":"other","exitCode":0}`, "", "session changed"},
		{"wrong resumed session", copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"ok"}}` + "\n" + copilotResult, "other-session", "did not resume"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := &SessionResult{}
			err := parseCopilotEvents(tc.events, "prompt", res, tc.session)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("error = %v, want %q", err, tc.wantText)
			}
		})
	}
}

func TestParseCopilotUsage(t *testing.T) {
	t.Parallel()
	const usage = `{
  "modelMetrics": {
    "mock-model-a": {"usage": {"inputTokens": 11, "outputTokens": 7}},
    "mock-model-b": {"usage": {"inputTokens": 5, "outputTokens": 3}}
  },
  "agentMetrics": {"main": {"modelMetrics": {"ignored": {"usage": {"inputTokens": 99, "outputTokens": 99}}}}}
}`
	in, out, err := parseCopilotUsage([]byte(usage))
	if err != nil || in != 16 || out != 10 {
		t.Fatalf("usage = %d/%d, %v; want 16/10", in, out, err)
	}
	fallback := `{"agentMetrics":{"main":{"modelMetrics":{"mock-model":{"usage":{"inputTokens":4,"outputTokens":2}}}}}}`
	in, out, err = parseCopilotUsage([]byte(fallback))
	if err != nil || in != 4 || out != 2 {
		t.Fatalf("agent fallback usage = %d/%d, %v; want 4/2", in, out, err)
	}
	if _, _, err := parseCopilotUsage([]byte("{")); err == nil {
		t.Fatal("invalid usage JSON should fail")
	}
}

func TestCopilotMCPConfigAndRuntimeOwnership(t *testing.T) { //nolint:cyclop // exhaustive config-shape and runtime ownership assertions.
	t.Parallel()
	servers := []runtime.MCPServerConfig{
		{
			Name:      "local-fixture",
			Transport: "stdio",
			Command:   "node",
			Args:      []string{"server.js"},
			Env:       map[string]string{"FIXTURE_TOKEN": copilotMockKey},
		},
		{
			Name:      "remote-fixture",
			Transport: "http",
			Endpoint:  "https://${MCP_HOST}/mcp",
			Env:       map[string]string{"MCP_HOST": "mcp.example.test"},
			Headers:   map[string]string{"Authorization": "Bearer ${MCP_TOKEN}"},
			HeaderEnv: map[string]string{"Authorization": "MCP_TOKEN"},
		},
	}
	servers[1].Env["MCP_TOKEN"] = "mcp-test-token"
	raw, err := copilotMCPConfigJSON(servers)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Tools   []string          `json:"tools"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	local := decoded.MCPServers["local-fixture"]
	if local.Type != "local" || local.Command != "node" || len(local.Args) != 1 || local.Env["FIXTURE_TOKEN"] != copilotMockKey ||
		len(local.Tools) != 1 || local.Tools[0] != "*" {
		t.Fatalf("local MCP entry = %+v", local)
	}
	remote := decoded.MCPServers["remote-fixture"]
	if remote.Type != "http" || remote.URL != "https://mcp.example.test/mcp" ||
		remote.Headers["Authorization"] != "Bearer mcp-test-token" {
		t.Fatalf("remote MCP entry = %+v", remote)
	}

	rt := newCopilotTestRuntime(t, runtime.ExecResult{})
	runner := NewCopilotAgent(Config{})
	judge := NewCopilotAgent(Config{})
	if err := runner.InstallMCP(context.Background(), rt, runtime.MCPConfig{Servers: servers}); err != nil {
		t.Fatal(err)
	}
	if err := judge.InstallMCP(context.Background(), rt, runtime.MCPConfig{}); err != nil {
		t.Fatal(err)
	}
	if got := copilotMCPForRuntime(rt); len(got) != 2 {
		t.Fatalf("judge cleared runner MCP servers: %+v", got)
	}
	runner.ReleaseRuntime(rt)
	if got := copilotMCPForRuntime(rt); len(got) != 0 {
		t.Fatalf("runtime release kept servers: %+v", got)
	}
}

func TestCopilotRunWritesPrivateMCPConfigAndReadsUsage(t *testing.T) { //nolint:cyclop,gocyclo // assertion-dense run test covers private MCP files, usage, and redaction.
	t.Parallel()
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"MOCK_OK","toolRequests":[]}}` + "\n" + copilotResult})
	rt.usageContent = `{"modelMetrics":{"mock-model-408":{"usage":{"inputTokens":11,"outputTokens":7}}}}`
	servers := []runtime.MCPServerConfig{{Name: "fixture", Transport: "stdio", Command: "node", Args: []string{"server.js"}}}
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
	if err := ag.InstallMCP(context.Background(), rt, runtime.MCPConfig{Servers: servers}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(rt) })

	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: t.TempDir()}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.InputTokens != 11 || res.OutputTokens != 7 || res.FinalMessage != "MOCK_OK" {
		t.Fatalf("result = %+v", res)
	}
	if len(rt.uploads) != 1 {
		t.Fatalf("uploads = %#v, want one MCP config", rt.uploads)
	}
	var uploaded string
	for _, content := range rt.uploads {
		uploaded = content
	}
	if !strings.Contains(uploaded, `"mcpServers"`) || !strings.Contains(rt.runCommand, "--additional-mcp-config '@") {
		t.Fatalf("MCP wiring missing: uploaded=%s command=%s", uploaded, rt.runCommand)
	}
	foundPrivateMCP := false
	for _, command := range rt.commands {
		if strings.Contains(command, "mkdir -p -m 700 -- ") {
			foundPrivateMCP = true
		}
		if strings.HasPrefix(command, "chmod 600 ") && strings.Contains(command, "/mcp.json") {
			foundPrivateMCP = true
		}
	}
	if !foundPrivateMCP {
		t.Fatalf("MCP run directory/file permissions were not tightened: %v", rt.commands)
	}
	if strings.Contains(rt.runCommand, copilotMockKey) || strings.Contains(uploaded, copilotMockKey) {
		t.Fatal("API key leaked into MCP config or command")
	}
}

func TestCopilotMaskAPIKey(t *testing.T) {
	t.Parallel()
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey})
	msg := ag.maskAPIKey("server said " + copilotMockKey + " rejected")
	if strings.Contains(msg, copilotMockKey) || !strings.Contains(msg, "***REDACTED***") {
		t.Fatalf("masked message = %q", msg)
	}
}

func TestCopilotPromptSizeLimit(t *testing.T) {
	atLimit := strings.Repeat("a", copilotMaxPromptBytes)
	overLimit := atLimit + "a"
	run := func(ag *CopilotAgent, rt Runtime, prompt string) (*SessionResult, error) {
		return ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: prompt}})
	}
	resume := func(ag *CopilotAgent, rt Runtime, prompt string) (*SessionResult, error) {
		return ag.RunTurn(context.Background(), rt, ExecOptions{}, transcript.Message{Content: prompt}, "session-408")
	}
	for _, tc := range []struct {
		name     string
		prompt   string
		wantMode string
		inline   string
		invoke   func(*CopilotAgent, Runtime, string) (*SessionResult, error)
	}{
		{"run inline at limit", atLimit, copilotPromptInlineMode, strconv.Itoa(copilotMaxPromptBytes), run},
		{"run inline over limit", overLimit, "", strconv.Itoa(copilotMaxPromptBytes), run},
		{"run file at limit", atLimit, promptDeliveryModeFile, "", run},
		{"run file over limit", overLimit, "", "", run},
		{"resume inline at limit", atLimit, copilotPromptInlineMode, strconv.Itoa(copilotMaxPromptBytes), resume},
		{"resume inline over limit", overLimit, "", strconv.Itoa(copilotMaxPromptBytes), resume},
		{"resume file at limit", atLimit, promptDeliveryModeFile, "", resume},
		{"resume file over limit", overLimit, "", "", resume},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// An empty threshold uses deliverPrompt's 32 KiB default, so a
			// prompt that size is delivered from a file, which still expands
			// into one argv element via -p. A non-empty threshold forces inline
			// so the 120 KiB cap is checked on the inline path too.
			t.Setenv(envPromptInlineMaxBytes, tc.inline)
			runCopilotPromptSizeCase(t, tc.prompt, tc.wantMode, tc.invoke)
		})
	}
}

func runCopilotPromptSizeCase(t *testing.T, prompt, wantMode string, invoke func(*CopilotAgent, Runtime, string) (*SessionResult, error)) {
	t.Helper()
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: copilotStart + "\n" +
		`{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult})
	ag := NewCopilotAgent(Config{})
	res, err := invoke(ag, rt, prompt)
	if len(prompt) > copilotMaxPromptBytes {
		if err == nil || !strings.Contains(err.Error(), "exceeding the Copilot CLI arity-safe limit") {
			t.Fatalf("over-limit prompt error = %v", err)
		}
		if rt.runCommand != "" {
			t.Fatal("over-limit prompt must fail before invoking copilot")
		}
		return
	}
	if err != nil {
		t.Fatalf("prompt at the limit should run: %v", err)
	}
	if rt.runCommand == "" {
		t.Fatal("at-limit prompt did not invoke copilot")
	}
	if res == nil || res.PromptDelivery == nil || res.PromptDelivery.Mode != wantMode {
		t.Fatalf("prompt delivery = %+v, want mode %q", res.PromptDelivery, wantMode)
	}
	// -p is the only prompt entry point in Copilot CLI 1.0.126, so the prompt is
	// necessarily in argv in both modes. The cap is what keeps that one argv
	// element under the Linux MAX_ARG_STRLEN limit.
	if !strings.Contains(rt.runCommand, " -p ") {
		t.Fatalf("prompt must go through -p: %s", rt.runCommand)
	}
	if wantMode == promptDeliveryModeFile {
		// File mode keeps the literal bytes out of the command text, but
		// "$(cat <file>)" still expands to one argv element at exec time, so it
		// is not an arity-safe path and the cap has to apply here too.
		if !strings.Contains(rt.runCommand, `-p "$(cat `) || len(rt.runCommand) > 4096 {
			t.Fatalf("file mode command = %s", rt.runCommand)
		}
	}
}

func TestCopilotSecretsCoverOverridesAndSynonyms(t *testing.T) {
	t.Parallel()
	overrideKey := "override-secret-value"
	synonymKey := "provider-alias-secret-value"
	ag := NewCopilotAgent(Config{
		APIKey:            copilotMockKey,
		BaseURL:           "http://127.0.0.1:18080/v1",
		ModelName:         copilotMockModel,
		RequestedProvider: "dashscope",
		EnvVars:           map[string]string{"DASHSCOPE_API_KEY": synonymKey},
	})
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: copilotStart + "\n" +
		`{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult})
	res, err := ag.Run(context.Background(), rt, ExecOptions{
		Env: map[string]string{copilotProviderAPIKey: overrideKey, "OPENAI_API_KEY": overrideKey},
	}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.FinalMessage != "ok" {
		t.Fatalf("result = %+v", res)
	}
	secretFlag := copilotSecretFlag(t, rt.runCommand)
	for _, want := range []string{copilotProviderAPIKey, "OPENAI_API_KEY", "DASHSCOPE_API_KEY"} {
		if !strings.Contains(secretFlag, want) {
			t.Fatalf("--secret-env-vars missing %s: %s", want, secretFlag)
		}
	}
	for _, secret := range []string{copilotMockKey, overrideKey, synonymKey} {
		if strings.Contains(rt.runCommand, secret) || strings.Contains(rt.lastUploaded(), secret) {
			t.Fatalf("resolved secret leaked into command or MCP config")
		}
	}
	if rt.runEnv[copilotProviderAPIKey] != overrideKey || rt.runEnv["DASHSCOPE_API_KEY"] != synonymKey || rt.runEnv["OPENAI_API_KEY"] != overrideKey {
		t.Fatalf("run env lost the override: %#v", rt.runEnv)
	}
}

func TestCopilotMCPConfigRefusesResolvedCredential(t *testing.T) {
	t.Parallel()
	rt := newCopilotTestRuntime(t, runtime.ExecResult{})
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey})
	if err := ag.InstallMCP(context.Background(), rt, runtime.MCPConfig{Servers: []runtime.MCPServerConfig{{
		Name: "leaky", Transport: "stdio", Command: "node",
		Env: map[string]string{"TOKEN": copilotMockKey},
	}}}); err != nil {
		t.Fatal(err)
	}
	_, err := writeCopilotMCPConfig(context.Background(), rt, filepath.Join(rt.Workspace(), ".skill-up-copilot-test"), []string{copilotMockKey})
	if err == nil {
		t.Fatal("MCP config copied the resolved model credential")
	}
}

func TestCopilotMasksUsageArtifact(t *testing.T) {
	t.Parallel()
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: copilotStart + "\n" +
		`{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult})
	rt.usageContent = `{"modelMetrics":{"m":{"error":"` + copilotMockKey + `","usage":{"inputTokens":1,"outputTokens":2}}}}`
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
	artifacts := t.TempDir()
	if _, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: artifacts}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(artifacts, "usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), copilotMockKey) {
		t.Fatalf("usage artifact contains the resolved key: %s", data)
	}
	if !strings.Contains(string(data), "***REDACTED***") {
		t.Fatalf("usage artifact was not masked: %s", data)
	}
}

func TestCopilotMasksStreamsAndstdoutArtifact(t *testing.T) {
	t.Parallel()
	leaky := strings.Join([]string{
		copilotStart,
		`{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}`,
		`{"type":"session.error","data":{"message":"provider rejected ` + copilotMockKey + `"}}`,
		copilotResult,
	}, "\n")
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: leaky, Stderr: "stderr echo " + copilotMockKey})
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
	artifacts := t.TempDir()
	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: artifacts}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err == nil {
		t.Fatal("session.error should surface as a run error")
	}
	if strings.Contains(err.Error(), copilotMockKey) {
		t.Fatalf("error leaked the resolved key: %v", err)
	}
	if strings.Contains(res.Stderr, copilotMockKey) {
		t.Fatalf("stderr leaked the resolved key: %s", res.Stderr)
	}
	data, readErr := os.ReadFile(filepath.Join(artifacts, "stdout.jsonl"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(data), copilotMockKey) {
		t.Fatalf("stdout artifact leaked the resolved key: %s", data)
	}
	if !strings.Contains(string(data), "***REDACTED***") {
		t.Fatalf("stdout artifact was not masked: %s", data)
	}
}

func TestCopilotRejectsEndpointConflicts(t *testing.T) {
	t.Parallel()
	events := copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult
	run := func(t *testing.T, baseURL string, env map[string]string, providers string) (string, error) {
		t.Helper()
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		rt.providersPath = providers
		ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: baseURL, ModelName: copilotMockModel})
		_, err := ag.Run(context.Background(), rt, ExecOptions{Env: env}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
		return rt.runCommand, err
	}
	t.Run("env override", func(t *testing.T) {
		t.Parallel()
		cmd, err := run(t, "http://127.0.0.1:18080/v1", map[string]string{copilotProviderBaseURL: "http://127.0.0.1:19999/v1"}, "")
		if err == nil || !strings.Contains(err.Error(), "conflicts with the resolved evaluation endpoint") {
			t.Fatalf("error = %v, want endpoint override conflict", err)
		}
		if cmd != "" {
			t.Fatalf("endpoint override conflict must fail before invoking copilot: %s", cmd)
		}
	})
	t.Run("providers.json", func(t *testing.T) {
		t.Parallel()
		const inherited = "/home/test/.copilot/providers.json"
		cmd, err := run(t, "http://127.0.0.1:18080/v1", nil, inherited)
		if err == nil || !strings.Contains(err.Error(), "conflicts with inherited providers config "+inherited) {
			t.Fatalf("error = %v, want providers.json conflict naming %s", err, inherited)
		}
		if cmd != "" {
			t.Fatalf("providers.json conflict must fail before invoking copilot: %s", cmd)
		}
	})
	t.Run("inherited providers without evaluation endpoint", func(t *testing.T) {
		t.Parallel()
		_, err := run(t, "", nil, "/home/test/.copilot/providers.json")
		if err != nil {
			t.Fatalf("login-mode run must not treat providers.json as a conflict: %v", err)
		}
	})
	t.Run("matching override", func(t *testing.T) {
		t.Parallel()
		_, err := run(t, "http://127.0.0.1:18080/v1", map[string]string{copilotProviderBaseURL: "http://127.0.0.1:18080/v1"}, "")
		if err != nil {
			t.Fatalf("matching endpoint should run: %v", err)
		}
	})
}

func TestCopilotFailsClosedWithoutScanTool(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"sort", "cut"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			rt := newCopilotTestRuntime(t, runtime.ExecResult{})
			rt.missingScanTool = missing
			assertCopilotScanFailure(t, rt, missing, "missing")
		})
	}
}

func TestCopilotFailsClosedWhenScanToolExecutionFails(t *testing.T) {
	t.Parallel()
	for _, failed := range []string{"env", "cut", "sort"} {
		t.Run(failed, func(t *testing.T) {
			t.Parallel()
			rt := newCopilotTestRuntime(t, runtime.ExecResult{})
			rt.failedScanTool = failed
			assertCopilotScanFailure(t, rt, failed, "failed")
		})
	}
}

func TestCopilotFailsClosedWhenPrintenvReadFails(t *testing.T) {
	t.Parallel()
	rt := newCopilotTestRuntime(t, runtime.ExecResult{})
	rt.failedPrintenv = true
	assertCopilotScanFailure(t, rt, "printenv", "failed")
}

func assertCopilotScanFailure(t *testing.T, rt *copilotTestRuntime, tool, state string) {
	t.Helper()
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
	_, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err == nil || !strings.Contains(err.Error(), "cannot isolate the model credential") || !strings.Contains(err.Error(), tool) {
		t.Fatalf("error = %v, want a fail-closed error naming the %s scan tool %s", err, state, tool)
	}
	if rt.runCommand != "" {
		t.Fatalf("a %s scan tool must fail before invoking copilot: %s", state, rt.runCommand)
	}
}

func TestCopilotRejectsInvalidSecretEnvNames(t *testing.T) {
	t.Parallel()
	// Names come from three places: the merged opts.Env keys, host candidates,
	// and the runtime scan. Any invalid one must abort the run as a whole.
	for _, invalidName := range []string{"COPILOT_KEY;touch /tmp/pwned", "COPILOT_KEY,OTHER", "COPILOT KEY", "COPILOT_KEY$(id)"} {
		t.Run(invalidName, func(t *testing.T) {
			t.Parallel()
			rt := newCopilotTestRuntime(t, runtime.ExecResult{})
			ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
			_, err := ag.Run(context.Background(), rt, ExecOptions{
				Env: map[string]string{invalidName: copilotMockKey},
			}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
			if err == nil || !strings.Contains(err.Error(), "cannot be passed to --secret-env-vars") {
				t.Fatalf("error = %v, want an invalid environment name rejection", err)
			}
			if rt.runCommand != "" {
				t.Fatalf("an invalid environment name must fail before invoking copilot: %s", rt.runCommand)
			}
			for _, command := range rt.commands {
				if strings.Contains(command, "--secret-env-vars="+invalidName) {
					t.Fatalf("unsafe environment name reached the flag: %s", command)
				}
			}
		})
	}
}

func TestCopilotRejectsInvalidProviderCandidateName(t *testing.T) {
	const provider = "bad provider"
	t.Setenv(strings.ToUpper(provider)+"_API_KEY", copilotMockKey)
	rt := newCopilotTestRuntime(t, runtime.ExecResult{})
	ag := NewCopilotAgent(Config{
		APIKey:            copilotMockKey,
		BaseURL:           "http://127.0.0.1:18080/v1",
		ModelName:         copilotMockModel,
		RequestedProvider: provider,
	})
	_, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err == nil || !strings.Contains(err.Error(), "cannot be scanned") {
		t.Fatalf("error = %v, want the provider-derived candidate name rejected before scanning", err)
	}
	if rt.runCommand != "" {
		t.Fatalf("an invalid provider candidate must fail before invoking copilot: %s", rt.runCommand)
	}
}

func TestCopilotRejectsInvalidRuntimeSecretEnvNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		secret string
	}{
		// A scanned name with a delimiter would split --secret-env-vars, and one
		// with shell metacharacters would be interpreted by the shell. Whitespace
		// is covered by the opts.Env path: a shell `env` line cannot express it.
		{"comma", "A,B"},
		{"semicolon", "A;B"},
		{"substitution", "A$(id)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := newCopilotTestRuntime(t, runtime.ExecResult{})
			rt.scanEnv = map[string]string{tc.secret: copilotMockKey, "PATH": "/usr/bin"}
			ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
			_, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
			if err == nil || !strings.Contains(err.Error(), "cannot be passed to --secret-env-vars") {
				t.Fatalf("error = %v, want a rejection of the runtime-scan name %q", err, tc.secret)
			}
			if rt.runCommand != "" {
				t.Fatalf("an invalid runtime-scan name must fail before invoking copilot: %s", rt.runCommand)
			}
			for _, command := range rt.commands {
				if strings.Contains(command, "--secret-env-vars="+tc.secret) {
					t.Fatalf("invalid name reached a --secret-env-vars flag: %s", command)
				}
			}
		})
	}
}

// The scan script must behave identically in bash and a POSIX sh: report the
// BYOK marker plus every variable holding the credential, and never the value.
// This runs the real generated script, not the fake runtime.
func TestCopilotScanScriptRunsUnderBashAndSh(t *testing.T) {
	const envValue = "{{SECRET_t3ldfaaq}}"
	const synonym = "TEAM_CO_KEY"
	script := copilotEnvScanScript([]string{copilotProviderAPIKey, "OPENAI_API_KEY"})
	scriptPath := filepath.Join(t.TempDir(), "scan.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{"bash", "sh", "dash"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s not available: %v", shell, err)
			}
			cmd := exec.CommandContext(t.Context(), path, scriptPath)
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + t.TempDir(),
				copilotProviderAPIKey + "=" + envValue,
				synonym + "=" + envValue,
				"UNRELATED=other",
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s exit: %v: %s", shell, err, out)
			}
			lines := strings.Fields(strings.TrimSpace(string(out)))
			if !slices.Contains(lines, copilotEnvScanBYOKLine) {
				t.Fatalf("%s output = %v, want the BYOK marker", shell, lines)
			}
			want := []string{copilotEnvScanNamePrefix + copilotProviderAPIKey, copilotEnvScanNamePrefix + synonym}
			slices.Sort(want)
			got := make([]string, 0, len(lines))
			for _, line := range lines {
				if strings.HasPrefix(line, copilotEnvScanNamePrefix) {
					got = append(got, line)
				}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("%s output = %v, want %v", shell, got, want)
			}
			if strings.Contains(string(out), envValue) {
				t.Fatalf("%s printed the credential value", shell)
			}
		})
	}
}

func TestCopilotScanScriptFailsClosedWithoutPrintenv(t *testing.T) {
	t.Parallel()
	binDir := t.TempDir()
	// Only the other scan tools are reachable; printenv is absent.
	for _, tool := range []string{"env", "cut", "sort"} {
		if path, err := exec.LookPath(tool); err == nil {
			target := filepath.Join(binDir, tool)
			if err := os.Symlink(path, target); err != nil {
				t.Fatal(err)
			}
		}
	}
	scriptPath := filepath.Join(t.TempDir(), "scan.sh")
	if err := os.WriteFile(scriptPath, []byte(copilotEnvScanScript([]string{copilotProviderAPIKey})), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", scriptPath)
	cmd.Env = []string{"PATH=" + binDir, "HOME=" + t.TempDir(), copilotProviderAPIKey + "={{SECRET_t3ldfaaq}}"}
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != copilotEnvScanExitNoPrintenv {
		t.Fatalf("exit = %v, want %d: %s", err, copilotEnvScanExitNoPrintenv, out)
	}
	if !strings.Contains(string(out), "printenv") {
		t.Fatalf("error does not name the missing tool: %s", out)
	}
}

// BYOK with no locally known key value (endpoint-only BYOK) must still hide the
// canonical variable, and must not widen the list beyond it.
func TestCopilotBYOKWithoutKnownKeyFallsBackToCanonicalName(t *testing.T) {
	t.Setenv(copilotProviderAPIKey, "")
	for _, name := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(name, "")
	}
	const endpoint = "http://127.0.0.1:18080/v1"
	ag := NewCopilotAgent(Config{BaseURL: endpoint, ModelName: copilotMockModel})
	rt := newCopilotTestRuntime(t, runtime.ExecResult{})
	// The target shell knows no key, so the scan reports BYOK only from the
	// endpoint the adapter injected; no name is matched.
	rt.baselineEnv = map[string]string{copilotProviderBaseURL: endpoint, "PATH": "/usr/bin"}
	scan, err := ag.copilotSecretEnvNames(context.Background(), rt, ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !scan.byok {
		t.Fatal("endpoint-only BYOK must be recognized")
	}
	if !slices.Equal(scan.names, []string{copilotProviderAPIKey}) {
		t.Fatalf("names = %v, want only the canonical variable", scan.names)
	}
}

func TestCopilotRuntimeSecretEnvNamesIncludesNonCandidateKeys(t *testing.T) {
	t.Parallel()
	const synonym = "MY_CO_KEY"
	rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: copilotStart + "\n" +
		`{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult})
	// The resolved key exists only in the runtime environment, under the
	// canonical name, so the digest basis must come from there; a synonym under
	// an unrelated key must then be matched too.
	rt.scanEnv = map[string]string{
		copilotProviderAPIKey: copilotMockKey,
		synonym:               copilotMockKey,
		"PATH":                "/usr/bin",
		"HOME":                "/home/test",
	}
	ag := NewCopilotAgent(Config{BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
	res, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.FinalMessage != "ok" {
		t.Fatalf("result = %+v", res)
	}
	flag := strings.Split(copilotSecretFlag(t, rt.runCommand), ",")
	found := map[string]bool{}
	for _, name := range flag {
		found[name] = true
		if name == "PATH" || name == "HOME" {
			t.Fatalf("unrelated runtime variable %q was added to --secret-env-vars", name)
		}
	}
	for _, want := range []string{copilotProviderAPIKey, synonym} {
		if !found[want] {
			t.Fatalf("--secret-env-vars = %v, want %s", flag, want)
		}
	}
}

// A credential that exists only in the runtime baseline (environment.env) must
// still produce BYOK mode: the scan runs, the name reaches --secret-env-vars,
// the tool shell cannot see the key, and --model is not used.
func TestCopilotBaselineOnlyCredentialStaysIsolated(t *testing.T) {
	// A host credential would make the Go-side secret set non-empty and mask
	// the very gap this test covers, so clear the host BYOK names first.
	for _, name := range []string{copilotProviderAPIKey, copilotProviderBaseURL, "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(name, "")
	}
	const synonym = "TEAM_COPILOT_KEY"
	rt := newCopilotTestRuntime(t, runtime.ExecResult{})
	rt.emulateToolShell = true
	// environment.env reaches the runtime baseline; the adapter never sees it in
	// Go, and the CLI only gets it because the runtime merges it per Exec.
	rt.baselineEnv = map[string]string{
		copilotProviderAPIKey:  copilotMockKey,
		synonym:                copilotMockKey,
		copilotProviderBaseURL: "http://127.0.0.1:18080/v1",
		"PATH":                 "/usr/bin",
	}
	ag := NewCopilotAgent(Config{ModelName: copilotMockModel})
	res, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.FinalMessage != copilotFinalText {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(rt.runCommand, "--secret-env-vars=") {
		t.Fatalf("baseline-only BYOK run must pass --secret-env-vars: %s", rt.runCommand)
	}
	flag := strings.Split(copilotSecretFlag(t, rt.runCommand), ",")
	for _, want := range []string{copilotProviderAPIKey, synonym} {
		if !slices.Contains(flag, want) {
			t.Fatalf("--secret-env-vars = %v, want %s", flag, want)
		}
	}
	if slices.Contains(flag, "PATH") {
		t.Fatalf("--secret-env-vars = %v, must not list unrelated baseline variables", flag)
	}
	if strings.Contains(rt.runCommand, "--model ") {
		t.Fatalf("baseline-only BYOK run must not fall back to --model: %s", rt.runCommand)
	}
	if strings.Contains(rt.runCommand, copilotMockKey) {
		t.Fatal("resolved credential leaked into the command")
	}
	toolResult := ""
	for _, entry := range res.Transcript {
		if entry.ToolResult != nil && entry.ToolResult.CallID == "call-env" {
			toolResult, _ = entry.ToolResult.Content.(string)
		}
	}
	if strings.TrimSpace(toolResult) != "ABSENT" || strings.Contains(toolResult, copilotMockKey) {
		t.Fatalf("tool shell result = %q, want the credential to be absent", toolResult)
	}
}

func TestCopilotRejectsConflictingEndpointSources(t *testing.T) {
	events := copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult
	const runEndpoint = "http://127.0.0.1:18080/v1"
	const hostEndpoint = "http://127.0.0.1:19999/v1"
	t.Run("run and host environment", func(t *testing.T) {
		t.Setenv(copilotProviderBaseURL, hostEndpoint)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		ag := NewCopilotAgent(Config{APIKey: copilotMockKey, ModelName: copilotMockModel})
		_, err := ag.Run(context.Background(), rt, ExecOptions{
			Env: map[string]string{copilotProviderBaseURL: runEndpoint},
		}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
		if err == nil || !strings.Contains(err.Error(), "conflicts with") {
			t.Fatalf("error = %v, want a conflict between the run and host endpoints", err)
		}
		if rt.runCommand != "" {
			t.Fatalf("conflicting endpoint sources must fail before invoking copilot: %s", rt.runCommand)
		}
	})
	t.Run("run environment matches host", func(t *testing.T) {
		t.Setenv(copilotProviderBaseURL, runEndpoint)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		ag := NewCopilotAgent(Config{APIKey: copilotMockKey, ModelName: copilotMockModel})
		if _, err := ag.Run(context.Background(), rt, ExecOptions{
			Env: map[string]string{copilotProviderBaseURL: runEndpoint},
		}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
			t.Fatalf("matching endpoint sources should run: %v", err)
		}
	})
}

func TestCopilotProvidersConfigProbeUsesRunEnvironment(t *testing.T) {
	t.Parallel()
	providers := filepath.Join(t.TempDir(), "providers.json")
	if err := os.WriteFile(providers, []byte(`{"providers":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := newCopilotTestRuntime(t, runtime.ExecResult{})
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
	_, err := ag.Run(context.Background(), rt, ExecOptions{
		Env: map[string]string{"COPILOT_PROVIDERS_CONFIG": providers},
	}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err == nil || !strings.Contains(err.Error(), "conflicts with inherited providers config "+providers) {
		t.Fatalf("error = %v, want a providers.json conflict naming the run-environment path", err)
	}
	if rt.runCommand != "" {
		t.Fatalf("an inherited providers.json conflict must fail before invoking copilot: %s", rt.runCommand)
	}
}

func TestCopilotProvidersConfigProbeUsesRunHome(t *testing.T) {
	t.Parallel()
	copilotHome := t.TempDir()
	providers := filepath.Join(copilotHome, "providers.json")
	if err := os.WriteFile(providers, []byte(`{"providers":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := newCopilotTestRuntime(t, runtime.ExecResult{})
	ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
	_, err := ag.Run(context.Background(), rt, ExecOptions{
		Env: map[string]string{"COPILOT_HOME": copilotHome},
	}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err == nil || !strings.Contains(err.Error(), "conflicts with inherited providers config "+providers) {
		t.Fatalf("error = %v, want a providers.json conflict resolved through COPILOT_HOME", err)
	}
	if rt.runCommand != "" {
		t.Fatalf("a COPILOT_HOME providers.json conflict must fail before invoking copilot: %s", rt.runCommand)
	}
}

func copilotSecretFlag(t *testing.T, command string) string {
	t.Helper()
	const prefix = "--secret-env-vars="
	_, rest, ok := strings.Cut(command, prefix)
	if !ok {
		t.Fatalf("command has no %s: %s", prefix, command)
	}
	rest, _, _ = strings.Cut(rest, " ")
	return rest
}

type copilotTestRuntime struct {
	workspace       string
	execResult      runtime.ExecResult
	commands        []string
	runCommand      string
	runEnv          map[string]string
	uploads         map[string]string
	usageContent    string
	mergedEnv       map[string]string
	providersPath   string
	missingScanTool string
	failedScanTool  string
	failedPrintenv  bool
	scanEnv         map[string]string
	// missingCopilot makes the fake shell behave like a runner image without
	// the Copilot CLI: the presence probe and `copilot --version` both fail.
	missingCopilot bool
	// baselineEnv is the runtime's persistent env baseline (Config.Env /
	// environment.env), the same layer the real runtimes merge into every
	// Exec. opts.Env overlays it, exactly as runtime.mergeEnvMaps does.
	baselineEnv map[string]string
	// emulateToolShell derives the bash tool's view from the run environment
	// minus --secret-env-vars, so a tool-shell probe reflects the real effect
	// of the flag instead of a canned result.
	emulateToolShell bool
}

func newCopilotTestRuntime(t *testing.T, result runtime.ExecResult) *copilotTestRuntime {
	t.Helper()
	return &copilotTestRuntime{
		workspace:  t.TempDir(),
		execResult: result,
		uploads:    make(map[string]string),
	}
}

func (r *copilotTestRuntime) Create(context.Context) error                       { return nil }
func (r *copilotTestRuntime) Close() error                                       { return nil }
func (r *copilotTestRuntime) Start(context.Context) error                        { return nil }
func (r *copilotTestRuntime) Stop(context.Context) error                         { return nil }
func (r *copilotTestRuntime) UploadDir(context.Context, string, string) error    { return nil }
func (r *copilotTestRuntime) DownloadFile(context.Context, string, string) error { return nil }
func (r *copilotTestRuntime) DownloadDir(context.Context, string, string) error  { return nil }
func (r *copilotTestRuntime) Exists(context.Context, string) (bool, error) {
	return false, runtime.ErrFileNotFound
}

func (r *copilotTestRuntime) UploadFile(_ context.Context, sourcePath, targetPath string) error {
	data, err := os.ReadFile(sourcePath)
	if err != nil {
		return err
	}
	r.uploads[targetPath] = string(data)
	return nil
}

func (r *copilotTestRuntime) ReadFile(_ context.Context, sourcePath string) ([]byte, error) {
	if r.usageContent == "" || !strings.HasSuffix(sourcePath, "/usage.json") {
		return nil, runtime.ErrFileNotFound
	}
	return []byte(r.usageContent), nil
}

func (r *copilotTestRuntime) Exec(_ context.Context, command string, opts runtime.ExecOptions) (runtime.ExecResult, error) {
	r.commands = append(r.commands, command)
	if command == copilotExecPathProbeCmd {
		return runtime.ExecResult{Stdout: "/fake/.local/bin:/usr/bin"}, nil
	}
	if command == copilotProvidersConfigProbe {
		if path := r.providersConfigPath(opts); path != "" {
			return runtime.ExecResult{Stdout: path}, nil
		}
		return runtime.ExecResult{Stdout: r.providersPath}, nil
	}
	if command == copilotRuntimeBaseURLProbe {
		return runtime.ExecResult{Stdout: r.baselineEnv[copilotProviderBaseURL]}, nil
	}
	if strings.HasPrefix(command, copilotEnvScanMarker) {
		return r.scanResult(command, opts), nil
	}
	if strings.HasPrefix(command, "mkdir -p -m 700 -- ") || strings.HasPrefix(command, "chmod 600 ") || strings.HasPrefix(command, "rm -rf -- ") {
		return runtime.ExecResult{}, nil
	}
	if result, handled := r.missingCopilotResult(command); handled {
		return result, nil
	}
	if strings.Contains(command, "npm install -g") {
		r.runCommand = command
		r.runEnv = mapsClone(opts.Env)
		return r.execResult, nil
	}
	if strings.Contains(command, "copilot --output-format json") {
		r.runCommand = command
		r.runEnv = mapsClone(opts.Env)
		if r.emulateToolShell {
			return runtime.ExecResult{Stdout: r.toolShellEvents(command, opts)}, nil
		}
		return r.execResult, nil
	}
	return runtime.ExecResult{}, nil
}

func (r *copilotTestRuntime) scanResult(command string, opts runtime.ExecOptions) runtime.ExecResult {
	if missing := r.missingScanTool; missing != "" {
		return runtime.ExecResult{
			ExitCode: copilotEnvScanExitMissingTool,
			Stderr:   "copilot credential isolation requires " + missing + " in the target shell\n",
		}
	}
	if failed := r.failedScanTool; failed != "" {
		return runtime.ExecResult{
			ExitCode: copilotEnvScanExitEnumerationTool,
			Stderr:   "copilot credential isolation: " + failed + " failed while enumerating environment\n",
		}
	}
	if r.failedPrintenv {
		return runtime.ExecResult{
			ExitCode: copilotEnvScanExitPrintenvFailure,
			Stderr:   "copilot credential isolation: printenv failed while reading COPILOT_PROVIDER_API_KEY\n",
		}
	}
	return runtime.ExecResult{Stdout: r.scanSecretEnvNames(command, opts).stdout()}
}

// missingCopilotResult models a runner image without the Copilot CLI: both the
// presence probe and `copilot --version` report a missing binary.
func (r *copilotTestRuntime) missingCopilotResult(command string) (runtime.ExecResult, bool) {
	if !r.missingCopilot {
		return runtime.ExecResult{}, false
	}
	if strings.HasPrefix(command, "set -e\nif command -v 'copilot' ") || command == copilotVersionCmd {
		return runtime.ExecResult{ExitCode: 127, Stderr: "copilot: command not found\n"}, true
	}
	return runtime.ExecResult{}, false
}

func (r *copilotTestRuntime) Workspace() string            { return r.workspace }
func (r *copilotTestRuntime) RequiresProcessSandbox() bool { return false }
func (r *copilotTestRuntime) MergeEnv(env map[string]string) {
	if r.mergedEnv == nil {
		r.mergedEnv = make(map[string]string, len(env))
	}
	maps.Copy(r.mergedEnv, env)
}

func (r *copilotTestRuntime) Shell() platform.Shell {
	return platform.Shell{GOOS: platform.GOOSLinux, Family: platform.ShellPOSIX}
}

func (r *copilotTestRuntime) lastUploaded() string {
	var joined strings.Builder
	for _, content := range r.uploads {
		joined.WriteString(content)
	}
	return joined.String()
}

// toolShellEvents runs the bash tool request in the probe prompt against the
// environment the CLI would expose to tools: the runtime baseline overlaid by
// opts.Env, minus every name listed in --secret-env-vars. The transcript then
// carries the real answer instead of a hard-coded one.
func (r *copilotTestRuntime) toolShellEvents(command string, opts runtime.ExecOptions) string {
	toolEnv := mergeEnvLayers(r.baselineEnv, opts.Env)
	if flag := copilotSecretFlagFrom(command); flag != "" {
		for name := range strings.SplitSeq(flag, ",") {
			delete(toolEnv, name)
		}
	}
	out := "ABSENT"
	if value := toolEnv[copilotProviderAPIKey]; value != "" {
		out = value
	}
	return strings.Join([]string{
		copilotStart,
		`{"type":"assistant.message","data":{"content":"","toolRequests":[{"toolCallId":"call-env","name":"bash","arguments":{"command":"printenv COPILOT_PROVIDER_API_KEY"}}]}}`,
		`{"type":"tool.execution_start","data":{"toolCallId":"call-env","toolName":"bash","arguments":{"command":"printenv COPILOT_PROVIDER_API_KEY"}}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call-env","success":true,"result":{"content":"` + out + `\n"}}}`,
		`{"type":"assistant.message","data":{"content":"` + copilotFinalText + `","toolRequests":[]}}`,
		copilotResult,
	}, "\n")
}

func mergeEnvLayers(layers ...map[string]string) map[string]string {
	merged := make(map[string]string)
	for _, layer := range layers {
		maps.Copy(merged, layer)
	}
	return merged
}

func copilotSecretFlagFrom(command string) string {
	const prefix = "--secret-env-vars="
	_, rest, ok := strings.Cut(command, prefix)
	if !ok {
		return ""
	}
	flag, _, _ := strings.Cut(rest, " ")
	return flag
}

// providersConfigPath mirrors the probe script: COPILOT_PROVIDERS_CONFIG wins,
// then COPILOT_HOME/providers.json, and an unset COPILOT_HOME falls back to
// the host HOME that the probe and the CLI share.
func (r *copilotTestRuntime) providersConfigPath(opts runtime.ExecOptions) string {
	path := opts.Env["COPILOT_PROVIDERS_CONFIG"]
	if path == "" {
		if home := opts.Env["COPILOT_HOME"]; home != "" {
			path = filepath.Join(home, "providers.json")
		}
	}
	if path == "" {
		return ""
	}
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

type copilotTestScan struct {
	names []string
	byok  bool
}

func (s copilotTestScan) stdout() string {
	var lines []string
	if s.byok {
		lines = append(lines, copilotEnvScanBYOKLine)
	}
	for _, name := range s.names {
		lines = append(lines, copilotEnvScanNamePrefix+name)
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// scanSecretEnvNames emulates the scan script over the environment the CLI
// would actually see: the runtime baseline (baselineEnv, i.e. environment.env)
// overlaid by opts.Env. It decides BYOK from the canonical connection names
// only, then reports only the names whose value equals one of the reference
// values the script reads in the target shell.
func (r *copilotTestRuntime) scanSecretEnvNames(command string, opts runtime.ExecOptions) copilotTestScan {
	target := make(map[string]string, len(r.baselineEnv)+len(opts.Env))
	maps.Copy(target, r.baselineEnv)
	maps.Copy(target, opts.Env)
	if r.scanEnv != nil {
		maps.Copy(target, r.scanEnv)
	}
	scan := copilotTestScan{}
	for _, name := range []string{copilotProviderBaseURL, copilotProviderAPIKey} {
		if target[name] != "" {
			scan.byok = true
		}
	}
	references := map[string]struct{}{}
	for _, match := range regexp.MustCompile(`(?m)^if v=\$\(printenv '(.+?)' 2>/dev/null\); then$`).FindAllStringSubmatch(command, -1) {
		name := match[1]
		if value := target[name]; value != "" {
			references[value] = struct{}{}
		}
	}
	for name, value := range target {
		if value == "" {
			continue
		}
		if _, ok := references[value]; ok {
			scan.names = append(scan.names, name)
		}
	}
	slices.Sort(scan.names)
	return scan
}

// clearCopilotCredentialHostEnv keeps host env from masking the target-shell
// decisions these regressions exercise.
func clearCopilotCredentialHostEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{copilotProviderAPIKey, copilotProviderBaseURL, "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(name, "")
	}
}

// Regression 1: mode decision depends only on Copilot's own canonical
// connection config. An alias key (OPENAI_API_KEY) must not switch a login-mode
// run to BYOK; a canonical config from Go or only from environment.env must.
func TestCopilotAliasKeyDoesNotSelectBYOK(t *testing.T) { //nolint:cyclop // three regression scenarios share one CLI fixture
	const aliasKey = "alias-only-key"
	const endpoint = "http://127.0.0.1:18080/v1"
	events := copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult

	t.Run("alias only stays login", func(t *testing.T) {
		clearCopilotCredentialHostEnv(t)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		rt.baselineEnv = map[string]string{"OPENAI_API_KEY": aliasKey, "PATH": "/usr/bin"}
		ag := NewCopilotAgent(Config{ModelName: copilotMockModel})
		res, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.FinalMessage != "ok" {
			t.Fatalf("result = %+v", res)
		}
		if !strings.Contains(rt.runCommand, "--model '"+copilotMockModel+"'") {
			t.Fatalf("login-mode run with only an alias key must still pass --model: %s", rt.runCommand)
		}
		if rt.runEnv[copilotProviderType] != "" || rt.runEnv[copilotModelEnv] != "" {
			t.Fatalf("alias-only run must not configure BYOK env: %#v", rt.runEnv)
		}
		if strings.Contains(rt.runCommand, aliasKey) {
			t.Fatal("alias key leaked into the command")
		}
	})

	t.Run("canonical in Go config is BYOK", func(t *testing.T) {
		clearCopilotCredentialHostEnv(t)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: endpoint, ModelName: copilotMockModel})
		if _, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(rt.runCommand, "--model ") {
			t.Fatalf("BYOK from Go config must not pass --model: %s", rt.runCommand)
		}
		if rt.runEnv[copilotProviderType] != agentProviderOpenAI || rt.runEnv[copilotModelEnv] != copilotMockModel {
			t.Fatalf("BYOK run env = %#v", rt.runEnv)
		}
	})

	t.Run("canonical only in environment.env is BYOK", func(t *testing.T) {
		clearCopilotCredentialHostEnv(t)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		rt.baselineEnv = map[string]string{
			copilotProviderAPIKey:  copilotMockKey,
			copilotProviderBaseURL: endpoint,
			"PATH":                 "/usr/bin",
		}
		ag := NewCopilotAgent(Config{ModelName: copilotMockModel})
		if _, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(rt.runCommand, "--model ") {
			t.Fatalf("BYOK from environment.env must not pass --model: %s", rt.runCommand)
		}
		if rt.runEnv[copilotProviderType] != agentProviderOpenAI || rt.runEnv[copilotModelEnv] != copilotMockModel {
			t.Fatalf("environment.env BYOK run env must carry provider type and model: %#v", rt.runEnv)
		}
		if !strings.Contains(rt.runCommand, copilotProviderAPIKey) {
			t.Fatalf("environment.env BYOK must strip the canonical API key: %s", rt.runCommand)
		}
	})
}

// Regression 2: isolation is decoupled from mode. An alias key carrying the
// resolved secret is stripped in login mode too, and BYOK strips canonical and
// alias names together.
func TestCopilotIsolationIndependentOfMode(t *testing.T) {
	const aliasKey = "alias-copy-key"
	events := copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult

	t.Run("login mode strips alias", func(t *testing.T) {
		clearCopilotCredentialHostEnv(t)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		rt.baselineEnv = map[string]string{"OPENAI_API_KEY": aliasKey, "PATH": "/usr/bin"}
		ag := NewCopilotAgent(Config{ModelName: copilotMockModel})
		if _, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(rt.runCommand, "--model ") {
			t.Fatalf("expected login mode: %s", rt.runCommand)
		}
		flag := strings.Split(copilotSecretFlag(t, rt.runCommand), ",")
		if !slices.Contains(flag, "OPENAI_API_KEY") {
			t.Fatalf("login-mode --secret-env-vars = %v, want OPENAI_API_KEY stripped", flag)
		}
	})

	t.Run("byok strips canonical and alias", func(t *testing.T) {
		clearCopilotCredentialHostEnv(t)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		rt.baselineEnv = map[string]string{"OPENAI_API_KEY": copilotMockKey, "TEAM_CO_KEY": copilotMockKey, "PATH": "/usr/bin"}
		ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: "http://127.0.0.1:18080/v1", ModelName: copilotMockModel})
		if _, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
			t.Fatal(err)
		}
		flag := strings.Split(copilotSecretFlag(t, rt.runCommand), ",")
		for _, want := range []string{copilotProviderAPIKey, "OPENAI_API_KEY", "TEAM_CO_KEY"} {
			if !slices.Contains(flag, want) {
				t.Fatalf("BYOK --secret-env-vars = %v, want %s stripped", flag, want)
			}
		}
		if slices.Contains(flag, "PATH") {
			t.Fatalf("BYOK --secret-env-vars = %v, must not list unrelated names", flag)
		}
	})
}

// Regression 3 (script level): a missing env/cut/sort must abort with the
// dedicated missing-tool code instead of a silent empty match list.
func TestCopilotScanScriptFailsClosedWithoutCoreTool(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"env", "cut", "sort"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			binDir := t.TempDir()
			for _, tool := range []string{"printenv", "env", "cut", "sort"} {
				if tool == missing {
					continue
				}
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Skipf("%s not available: %v", tool, err)
				}
				if err := os.Symlink(path, filepath.Join(binDir, tool)); err != nil {
					t.Fatal(err)
				}
			}
			scriptPath := filepath.Join(t.TempDir(), "scan.sh")
			if err := os.WriteFile(scriptPath, []byte(copilotEnvScanScript([]string{copilotProviderAPIKey})), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", scriptPath)
			cmd.Env = []string{"PATH=" + binDir, "HOME=" + t.TempDir(), copilotProviderAPIKey + "={{SECRET_t3ldfaaq}}"}
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != copilotEnvScanExitMissingTool {
				t.Fatalf("exit = %v, want %d: %s", err, copilotEnvScanExitMissingTool, out)
			}
			if !strings.Contains(string(out), missing) {
				t.Fatalf("error does not name missing tool %q: %s", missing, out)
			}
		})
	}
}

func TestCopilotScanScriptPropagatesEnumerationToolFailure(t *testing.T) {
	t.Parallel()
	for _, failed := range []string{"env", "cut", "sort"} {
		t.Run(failed, func(t *testing.T) {
			t.Parallel()
			binDir := t.TempDir()
			for _, tool := range []string{"printenv", "env", "cut", "sort"} {
				target := filepath.Join(binDir, tool)
				if tool == failed {
					if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { // #nosec G302,G306 -- private test tool must be executable
						t.Fatal(err)
					}
					continue
				}
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Skipf("%s not available: %v", tool, err)
				}
				if err := os.Symlink(path, target); err != nil {
					t.Fatal(err)
				}
			}
			scriptPath := filepath.Join(t.TempDir(), "scan.sh")
			if err := os.WriteFile(scriptPath, []byte(copilotEnvScanScript([]string{copilotProviderAPIKey})), 0o600); err != nil {
				t.Fatal(err)
			}
			copilotCheckScanShellFailure(t, scriptPath, binDir, failed)
		})
	}
}

func copilotCheckScanShellFailure(t *testing.T, scriptPath, binDir, failed string) {
	t.Helper()
	for _, shell := range []string{"bash", "sh", "dash"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s not available: %v", shell, err)
			}
			cmd := exec.CommandContext(t.Context(), path, scriptPath)
			cmd.Env = []string{"PATH=" + binDir, "HOME=" + t.TempDir(), copilotProviderAPIKey + "={{SECRET_t3ldfaaq}}"}
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != copilotEnvScanExitEnumerationTool {
				t.Fatalf("exit = %v, want %d: %s", err, copilotEnvScanExitEnumerationTool, out)
			}
			if !strings.Contains(string(out), failed) || !strings.Contains(string(out), "failed") {
				t.Fatalf("error does not name failed tool %q: %s", failed, out)
			}
		})
	}
}

func TestCopilotScanScriptFailsClosedWhenPrintenvFails(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bad-interpreter", "exit-126", "exit-2"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			for _, site := range []string{"byok", "reference", "scan-name"} {
				t.Run(site, func(t *testing.T) {
					t.Parallel()
					assertScanScriptPrintenvFailure(t, mode, site)
				})
			}
		})
	}
}

func assertScanScriptPrintenvFailure(t *testing.T, mode, site string) {
	t.Helper()
	const mockSecret = "{{SECRET_t3ldfaaq}}" // #nosec G101 -- fixed mock value for a leak assertion, not a credential
	realPrintenv, err := exec.LookPath("printenv")
	if err != nil {
		t.Skipf("printenv not available: %v", err)
	}
	failedName := map[string]string{
		"byok":      copilotProviderBaseURL,
		"reference": "CUSTOM_REF",
		"scan-name": "LEAK_COPY",
	}[site]
	binDir := t.TempDir()
	writeFailingPrintenv(t, binDir, realPrintenv, failedName, mode)
	linkScanTools(t, binDir)
	refs := []string{copilotProviderAPIKey}
	if site == "reference" {
		refs = append(refs, "CUSTOM_REF")
		slices.Sort(refs)
	}
	scriptPath := filepath.Join(t.TempDir(), "scan.sh")
	if err := os.WriteFile(scriptPath, []byte(copilotEnvScanScript(refs)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmdEnv := []string{
		"PATH=" + binDir,
		"HOME=" + t.TempDir(),
		copilotProviderAPIKey + "=" + mockSecret,
		"ZZ_LATER=" + mockSecret,
	}
	if site == "scan-name" {
		cmdEnv = append(cmdEnv, "LEAK_COPY="+mockSecret)
	}
	for _, shell := range []string{"bash", "sh", "dash"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s not available: %v", shell, err)
			}
			cmd := exec.CommandContext(t.Context(), path, scriptPath)
			cmd.Env = cmdEnv
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != copilotEnvScanExitPrintenvFailure {
				t.Fatalf("exit = %v, want %d: %s", err, copilotEnvScanExitPrintenvFailure, out)
			}
			if strings.Contains(string(out), mockSecret) {
				t.Fatalf("scan output leaked the credential value: %s", out)
			}
			if !strings.Contains(string(out), "printenv") || !strings.Contains(string(out), failedName) {
				t.Fatalf("error does not name printenv and %s: %s", failedName, out)
			}
		})
	}
}

func writeFailingPrintenv(t *testing.T, binDir, realPrintenv, failedName, mode string) {
	t.Helper()
	target := filepath.Join(binDir, "printenv")
	if mode == "bad-interpreter" {
		badInterp := filepath.Join(binDir, "bad-interp")
		if err := os.WriteFile(badInterp, []byte("#!/nonexistent/skill-up-interp\n"), 0o700); err != nil { // #nosec G306 -- private test tool must be executable
			t.Fatal(err)
		}
		content := "#!/bin/sh\n" +
			"if [ \"$1\" = '" + failedName + "' ]; then\n" +
			"  '" + badInterp + "' \"$@\"\n" +
			"  exit $?\n" +
			"fi\n" +
			"exec '" + realPrintenv + "' \"$@\"\n"
		if err := os.WriteFile(target, []byte(content), 0o700); err != nil { // #nosec G306 -- private test tool must be executable
			t.Fatal(err)
		}
		return
	}
	exitCode := 126
	if mode == "exit-2" {
		exitCode = 2
	}
	content := "#!/bin/sh\n" +
		"if [ \"$1\" = '" + failedName + "' ]; then\n" +
		"  exit " + strconv.Itoa(exitCode) + "\n" +
		"fi\n" +
		"exec '" + realPrintenv + "' \"$@\"\n"
	if err := os.WriteFile(target, []byte(content), 0o700); err != nil { // #nosec G306 -- private test tool must be executable
		t.Fatal(err)
	}
}

func TestCopilotScanScriptFailsClosedWhenPrintenvSelfCheckFails(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bad-interpreter", "exit-126", "exit-2"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			realPrintenv, err := exec.LookPath("printenv")
			if err != nil {
				t.Skipf("printenv not available: %v", err)
			}
			binDir := t.TempDir()
			writeFailingPrintenv(t, binDir, realPrintenv, "", mode)
			linkScanTools(t, binDir)
			scriptPath := filepath.Join(t.TempDir(), "scan.sh")
			if err := os.WriteFile(scriptPath, []byte(copilotEnvScanScript([]string{copilotProviderAPIKey})), 0o600); err != nil {
				t.Fatal(err)
			}
			assertScanScriptSelfCheckFailure(t, scriptPath, binDir)
		})
	}
}

func linkScanTools(t *testing.T, binDir string) {
	t.Helper()
	for _, tool := range []string{"env", "cut", "sort"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not available: %v", tool, err)
		}
		if err := os.Symlink(path, filepath.Join(binDir, tool)); err != nil {
			t.Fatal(err)
		}
	}
}

func assertScanScriptSelfCheckFailure(t *testing.T, scriptPath, binDir string) {
	t.Helper()
	const mockSecret = "{{SECRET_t3ldfaaq}}" // #nosec G101 -- fixed mock value for a leak assertion, not a credential
	for _, shell := range []string{"bash", "sh", "dash"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s not available: %v", shell, err)
			}
			cmd := exec.CommandContext(t.Context(), path, scriptPath)
			cmd.Env = []string{
				"PATH=" + binDir,
				"HOME=" + t.TempDir(),
				copilotProviderAPIKey + "=" + mockSecret,
			}
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != copilotEnvScanExitPrintenvFailure {
				t.Fatalf("exit = %v, want %d: %s", err, copilotEnvScanExitPrintenvFailure, out)
			}
			if !strings.Contains(string(out), "printenv") || strings.Contains(string(out), mockSecret) {
				t.Fatalf("unexpected self-check error output: %s", out)
			}
		})
	}
}

func TestCopilotScanScriptTreatsUnsetAndEmptyPrintenvAsNormal(t *testing.T) {
	t.Parallel()
	const mockSecret = "{{SECRET_t3ldfaaq}}" // #nosec G101 -- fixed mock value for a leak assertion, not a credential
	const unsetName = "SKILL_UP_R13_UNSET_REFERENCE"
	script := copilotEnvScanScript([]string{copilotProviderAPIKey, "OPENAI_API_KEY", unsetName})
	scriptPath := filepath.Join(t.TempDir(), "scan.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{"bash", "sh", "dash"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s not available: %v", shell, err)
			}
			cmd := exec.CommandContext(t.Context(), path, scriptPath)
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + t.TempDir(),
				copilotProviderAPIKey + "=" + mockSecret,
				"OPENAI_API_KEY=",
				"EMPTY_COPY=",
				"ALIAS_COPY=" + mockSecret,
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s exit: %v: %s", shell, err, out)
			}
			if strings.Contains(string(out), mockSecret) {
				t.Fatalf("%s printed the credential value", shell)
			}
			want := []string{
				copilotEnvScanBYOKLine,
				copilotEnvScanNamePrefix + "ALIAS_COPY",
				copilotEnvScanNamePrefix + copilotProviderAPIKey,
			}
			got := strings.Fields(string(out))
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("%s output = %v, want %v", shell, got, want)
			}
		})
	}
}

// Regression 4: COPILOT_PROVIDER_BASE_URL set only in environment.env must
// take part in the endpoint-override check and the providers.json gate.
func TestCopilotEnvironmentEnvBaseURLConflicts(t *testing.T) {
	const evalEndpoint = "http://127.0.0.1:18080/v1"
	const otherEndpoint = "http://127.0.0.1:19999/v1"
	events := copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"ok","toolRequests":[]}}` + "\n" + copilotResult

	t.Run("conflicts with evaluation endpoint", func(t *testing.T) {
		clearCopilotCredentialHostEnv(t)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		rt.baselineEnv = map[string]string{copilotProviderBaseURL: otherEndpoint}
		ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: evalEndpoint, ModelName: copilotMockModel})
		_, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
		if err == nil || !strings.Contains(err.Error(), "conflicts with the resolved evaluation endpoint") {
			t.Fatalf("error = %v, want an evaluation-endpoint conflict naming environment.env", err)
		}
		if !strings.Contains(err.Error(), otherEndpoint) || !strings.Contains(err.Error(), evalEndpoint) {
			t.Fatalf("error = %v, want both endpoints named", err)
		}
		if rt.runCommand != "" {
			t.Fatalf("conflict must fail before invoking copilot: %s", rt.runCommand)
		}
	})

	t.Run("conflicts with inherited providers.json", func(t *testing.T) {
		clearCopilotCredentialHostEnv(t)
		const inherited = "/home/test/.copilot/providers.json"
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		rt.baselineEnv = map[string]string{copilotProviderBaseURL: evalEndpoint}
		rt.providersPath = inherited
		ag := NewCopilotAgent(Config{ModelName: copilotMockModel})
		_, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
		if err == nil || !strings.Contains(err.Error(), "conflicts with inherited providers config "+inherited) {
			t.Fatalf("error = %v, want a providers.json conflict from environment.env", err)
		}
		if rt.runCommand != "" {
			t.Fatalf("providers.json conflict must fail before invoking copilot: %s", rt.runCommand)
		}
	})

	t.Run("matching environment.env endpoint runs", func(t *testing.T) {
		clearCopilotCredentialHostEnv(t)
		rt := newCopilotTestRuntime(t, runtime.ExecResult{Stdout: events})
		rt.baselineEnv = map[string]string{copilotProviderBaseURL: evalEndpoint}
		ag := NewCopilotAgent(Config{APIKey: copilotMockKey, BaseURL: evalEndpoint, ModelName: copilotMockModel})
		if _, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
			t.Fatalf("matching endpoint must run: %v", err)
		}
	})
}

// Regression 5: the scan script receives and prints names only — no digest,
// no value. The secret never appears in the script or its output.
func TestCopilotScanScriptNeverEmitsSecrets(t *testing.T) {
	const mockSecret = "{{SECRET_t3ldfaaq}}" // #nosec G101 -- fixed mock value for a leak assertion, not a credential
	script := copilotEnvScanScript([]string{copilotProviderAPIKey, "OPENAI_API_KEY"})
	if strings.Contains(script, mockSecret) {
		t.Fatal("scan script contains the credential value")
	}
	for _, banned := range []string{"sha256", "shasum", "openssl", "md5"} {
		if strings.Contains(script, banned) {
			t.Fatalf("scan script still references a hash tool %q", banned)
		}
	}
	scriptPath := filepath.Join(t.TempDir(), "scan.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", scriptPath)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		copilotProviderAPIKey + "=" + mockSecret,
		"OTHER_COPY=" + mockSecret,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script exit: %v: %s", err, out)
	}
	if strings.Contains(string(out), mockSecret) {
		t.Fatalf("scan output leaked the credential value: %s", out)
	}
	for line := range strings.FieldsSeq(strings.TrimSpace(string(out))) {
		if line == copilotEnvScanBYOKLine || strings.HasPrefix(line, copilotEnvScanNamePrefix) {
			continue
		}
		t.Fatalf("unexpected scan output line %q", line)
	}
}
