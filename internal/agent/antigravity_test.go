package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	antigravityMockKey   = "mock-antigravity-key-408"
	antigravityMockModel = "mock-model-408"
	antigravityConvID    = "conv-408"
	antigravityFinalText = "MOCK_REPLY_OK"
)

func antigravityStreamFixture(inputTokens, outputTokens int) string {
	return strings.Join([]string{
		`{"event":"init","conversation_id":"` + antigravityConvID + `","init":{"model":"` + antigravityMockModel + `","cwd":"/workspace","permission_mode":"request-review"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"` + antigravityConvID + `","step_index":0,"state":"DONE","step_type":"user_input"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"` + antigravityConvID + `","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"` + antigravityFinalText + `"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"` + antigravityConvID + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"Arguments":{},"ServerName":"demo","ToolName":"demo_ping"},"output":"pong"}}}`,
		fmt.Sprintf(
			`{"event":"result","result":{"conversation_id":"%s","status":"SUCCESS","response":"%s\n","num_turns":1,"usage":{"input_tokens":%d,"output_tokens":%d,"thinking_tokens":2,"cache_read_tokens":3,"total_tokens":%d}}}`,
			antigravityConvID, antigravityFinalText, inputTokens, outputTokens, inputTokens+outputTokens+5,
		),
	}, "\n")
}

func TestAntigravityConfiguration(t *testing.T) {
	t.Parallel()
	for _, name := range []string{agentkind.Antigravity, agentkind.AntigravityCLIAlias, agentkind.AgyAlias} {
		if !agentkind.IsBuiltin(name) || !agentkind.SupportsVersion(name) || !agentkind.IsAntigravity(name) {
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
		antigravity, ok := ag.(*AntigravityAgent)
		if !ok {
			t.Fatalf("adapter = %T, want *AntigravityAgent", ag)
		}
		if antigravity.SkillPath() != ".agents/skills" || antigravity.Cfg.CheckCmd != "command -v agy" || antigravity.Cfg.VersionCmd != antigravityVersionCmd {
			t.Fatalf("defaults for %s = %+v", name, antigravity.Cfg)
		}
	}
}

func TestAntigravityWrapperCannotReachBuiltin(t *testing.T) {
	t.Parallel()
	for _, name := range []string{agentkind.Antigravity, agentkind.AntigravityCLIAlias, agentkind.AgyAlias} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wrapper := &config.CustomEngineConfig{
				Transport: "local",
				Local:     &config.CustomLocalConfig{Command: "wrapper"},
			}
			engineCfg := config.EngineConfig{Name: name, Custom: wrapper}
			applied := ResolveAdapterConfig(credential.ResolveRunnerConfig(engineCfg, nil, credential.CLIOverrides{}), nil)
			if _, err := DetectAgentWithResolvedConfig(applied); err == nil || !strings.Contains(err.Error(), "Antigravity CLI") {
				t.Fatalf("resolved detect error = %v, want Antigravity CLI rename instructions", err)
			}
			if _, err := DetectAgent(name, Config{Custom: wrapper}); err == nil || err.Error() != agentkind.AntigravityCustomConflict {
				t.Fatalf("direct detect error = %v, want %q", err, agentkind.AntigravityCustomConflict)
			}
		})
	}
}

func TestAntigravityInstallCommand(t *testing.T) {
	t.Parallel()
	if got := len(antigravityArtifacts); got != 6 {
		t.Fatalf("artifact count = %d, want all six manifest platforms", got)
	}
	for _, key := range []string{"linux_amd64", "linux_arm64", "linux_amd64_musl", "linux_arm64_musl", "darwin_amd64", "darwin_arm64"} {
		if _, ok := antigravityArtifacts[key]; !ok {
			t.Fatalf("missing platform artifact %q", key)
		}
	}
	cmd, err := defaultAntigravityInstallCmdForVersion("")
	if err != nil {
		t.Fatal(err)
	}
	for key, artifact := range antigravityArtifacts {
		if !strings.Contains(artifact.url, antigravityBuildID) {
			t.Errorf("%s URL %q lacks build id %q", key, artifact.url, antigravityBuildID)
		}
		if !strings.Contains(cmd, artifact.url) {
			t.Errorf("install command missing %s URL %q", key, artifact.url)
		}
		if !strings.Contains(cmd, artifact.sha512) {
			t.Errorf("install command missing %s sha512", key)
		}
	}
	for _, want := range []string{
		"AGY_CLI_DISABLE_AUTO_UPDATE=true",
		"sha512sum",
		"shasum -a 512",
		"tar -xzf \"$tmp/agy.tar.gz\" -C \"$tmp\" antigravity",
		"agy --version",
		`1\.6\.0`,
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("install command missing %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "install.sh") {
		t.Fatalf("install command must not use install.sh (latest-only, no pin flag):\n%s", cmd)
	}
	if _, err := defaultAntigravityInstallCmdForVersion("1.5.0"); err == nil {
		t.Fatal("unsupported pinned version should fail")
	}
	if _, err := defaultAntigravityInstallCmdForVersion("1.6.0"); err != nil {
		t.Fatalf("pinned version rejected: %v", err)
	}
}

func TestAntigravityInstallRunsStubWithoutDownloading(t *testing.T) {
	t.Parallel()
	rt := newAntigravityTestRuntime(t)
	ag := NewAntigravityAgent(Config{Version: "1.6.0"})
	if err := ag.Install(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	if rt.installCmd == "" {
		t.Fatal("install command was not executed")
	}
	if rt.installEnv[antigravityAutoUpdateEnv] != antigravityAutoUpdateValue {
		t.Fatalf("install env = %#v, want %s=%s", rt.installEnv, antigravityAutoUpdateEnv, antigravityAutoUpdateValue)
	}
	if !strings.Contains(rt.installCmd, antigravityArtifacts["darwin_arm64"].sha512) {
		t.Fatal("install command lost the pinned artifact table")
	}
}

func TestAntigravityInspectRuntime(t *testing.T) {
	t.Parallel()
	rt := newAntigravityTestRuntime(t)
	rt.versionOut = "1.6.0\n"
	ag := NewAntigravityAgent(Config{Version: "1.6.0"})
	obs, err := ag.InspectRuntime(context.Background(), rt)
	if err != nil || obs.Version != "1.6.0" {
		t.Fatalf("observation = %+v, err = %v", obs, err)
	}
	rt.versionOut = "1.7.0\n"
	if _, err := ag.InspectRuntime(context.Background(), rt); err == nil || !strings.Contains(err.Error(), "version mismatch") {
		t.Fatalf("mismatch error = %v", err)
	}
}

func TestParseAntigravityStreamEvents(t *testing.T) {
	t.Parallel()
	res := &SessionResult{}
	usage, err := parseAntigravityEvents(antigravityStreamFixture(11, 7), "ping", res, "")
	if err != nil {
		t.Fatal(err)
	}
	assertAntigravityTranscript(t, res)
	assertAntigravityUsage(t, usage, 11, 7, 2, 3, 23)
}

func TestParseAntigravityStreamErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		events   string
		expected string
		want     string
	}{
		{
			name:   "error status",
			events: `{"event":"init","conversation_id":"conv-408"}` + "\n" + `{"event":"result","result":{"conversation_id":"conv-408","status":"ERROR","error":"authentication failed"}}`,
			want:   "authentication failed",
		},
		{
			name:   "missing result",
			events: `{"event":"init","conversation_id":"conv-408"}`,
			want:   "without result",
		},
		{
			name:   "empty response",
			events: `{"event":"result","result":{"conversation_id":"conv-408","status":"SUCCESS","response":"","usage":{}}}`,
			want:   "no assistant message",
		},
		{
			name:     "resume mismatch",
			events:   antigravityStreamFixture(11, 7),
			expected: "other-conversation",
			want:     "did not resume",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseAntigravityEvents(tc.events, "ping", &SessionResult{}, tc.expected); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestParseAntigravityDeniedActionsWarning(t *testing.T) {
	t.Parallel()
	events := `{"event":"result","result":{"conversation_id":"conv-408","status":"SUCCESS","response":"ok","denied_actions":[{"action":"mcp","display_name":"McpTool"}]}}`
	res := &SessionResult{}
	if _, err := parseAntigravityEvents(events, "ping", res, ""); err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "mcp:McpTool") {
		t.Fatalf("warnings = %#v", res.Warnings)
	}
}

func TestParseAntigravityToolResultAfterDone(t *testing.T) {
	t.Parallel()
	const (
		activeEvent = `{"event":"step_update","step_update":{"conversation_id":"conv-408","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/tmp/demo.txt"}}}}`
		doneEvent   = `{"event":"step_update","step_update":{"conversation_id":"conv-408","step_index":2,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/tmp/demo.txt"},"output":"5 lines, 103 bytes"}}}`
	)
	assertAntigravityTerminalToolResult(t, activeEvent, doneEvent, "Path", "/tmp/demo.txt", toolStatusSuccess, "5 lines, 103 bytes")
}

func TestParseAntigravityToolResultAfterError(t *testing.T) {
	t.Parallel()
	const (
		activeEvent = `{"event":"step_update","step_update":{"conversation_id":"conv-408","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"AbsolutePath":"/tmp/demo.txt"}}}}`
		errorEvent  = `{"event":"step_update","step_update":{"conversation_id":"conv-408","step_index":2,"state":"ERROR","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"AbsolutePath":"/tmp/demo.txt"},"error":{"type":"TOOL_ERROR","message":"invalid arguments:\n- missing property 'Path'\n- additional properties 'AbsolutePath' not allowed"}}}}`
	)
	assertAntigravityTerminalToolResult(t, activeEvent, errorEvent, "AbsolutePath", "/tmp/demo.txt", toolStatusError,
		"invalid arguments:\n- missing property 'Path'\n- additional properties 'AbsolutePath' not allowed")
}

func assertAntigravityTerminalToolResult(t *testing.T, activeEvent, terminalEvent, argument, value, wantStatus, wantContent string) {
	t.Helper()
	const (
		initEvent   = `{"event":"init","conversation_id":"conv-408"}`
		resultEvent = `{"event":"result","result":{"conversation_id":"conv-408","status":"SUCCESS","response":"done"}}`
	)
	activeOnly := &SessionResult{}
	if _, err := parseAntigravityEvents(strings.Join([]string{initEvent, activeEvent, resultEvent}, "\n"), "read a file", activeOnly, ""); err != nil {
		t.Fatal(err)
	}
	calls, results := antigravityToolTranscript(activeOnly)
	if len(calls) != 1 || len(results) != 0 {
		t.Fatalf("after ACTIVE: calls=%d results=%d, transcript=%+v", len(calls), len(results), activeOnly.Transcript)
	}

	res := &SessionResult{}
	if _, err := parseAntigravityEvents(strings.Join([]string{initEvent, activeEvent, terminalEvent, resultEvent}, "\n"), "read a file", res, ""); err != nil {
		t.Fatal(err)
	}
	calls, results = antigravityToolTranscript(res)
	if len(calls) != 1 || len(results) != 1 {
		t.Fatalf("tools = %d calls, %d results; transcript=%+v", len(calls), len(results), res.Transcript)
	}
	if calls[0].ID != "agy-step-2" || calls[0].Name != "read_file" || calls[0].Arguments[argument] != value {
		t.Fatalf("tool call = %+v", calls[0])
	}
	if got := results[0]; got.CallID != "agy-step-2" || got.Status != wantStatus || got.Content != wantContent {
		t.Fatalf("tool result = %+v", got)
	}
}

func antigravityToolTranscript(res *SessionResult) ([]*transcript.ToolCallInfo, []*transcript.ToolResultInfo) {
	var calls []*transcript.ToolCallInfo
	var results []*transcript.ToolResultInfo
	for _, msg := range res.Transcript {
		switch msg.Role {
		case transcript.RoleToolCall:
			if msg.ToolCall != nil {
				calls = append(calls, msg.ToolCall)
			}
		case transcript.RoleToolResult:
			if msg.ToolResult != nil {
				results = append(results, msg.ToolResult)
			}
		}
	}
	return calls, results
}

func assertAntigravityTranscript(t *testing.T, res *SessionResult) {
	t.Helper()
	if res.SessionID != antigravityConvID || res.Model != antigravityMockModel || res.FinalMessage != antigravityFinalText {
		t.Fatalf("result = %+v", res)
	}
	var sawToolCall, sawToolResult, sawAssistant bool
	for _, msg := range res.Transcript {
		switch msg.Role {
		case transcript.RoleToolCall:
			sawToolCall = assertAntigravityToolCall(t, msg)
		case transcript.RoleToolResult:
			sawToolResult = msg.ToolResult != nil && msg.ToolResult.Content == "pong" && msg.ToolResult.Status == toolStatusSuccess
		case transcript.RoleAssistant:
			sawAssistant = msg.Content == antigravityFinalText
		}
	}
	if !sawToolCall || !sawToolResult || !sawAssistant {
		t.Fatalf("transcript missing entries: %+v", res.Transcript)
	}
}

func assertAntigravityToolCall(t *testing.T, msg transcript.Message) bool {
	t.Helper()
	if msg.ToolCall == nil {
		return false
	}
	if msg.ToolCall.Arguments["ToolName"] != "demo_ping" {
		t.Errorf("tool arguments = %#v", msg.ToolCall.Arguments)
	}
	return msg.ToolCall.Name == "call_mcp_tool"
}

func assertAntigravityUsage(t *testing.T, usage antigravityUsage, input, output, thinking, cacheRead, total int) {
	t.Helper()
	if intValue(usage.InputTokens) != input || intValue(usage.OutputTokens) != output ||
		intValue(usage.ThinkingTokens) != thinking || intValue(usage.CacheReadTokens) != cacheRead || intValue(usage.TotalTokens) != total {
		t.Fatalf("usage = %+v", usage)
	}
}

func assertAntigravityResolvedConnection(t *testing.T, got credential.ResolvedAgentConfig, protocol Protocol, apiKey, baseURL string) {
	t.Helper()
	var mismatched []string
	if got.Protocol != string(protocol) {
		mismatched = append(mismatched, "Protocol")
	}
	if got.AppliedConnection.Protocol != protocol {
		mismatched = append(mismatched, "AppliedConnection.Protocol")
	}
	if got.AppliedAPIKey != apiKey {
		mismatched = append(mismatched, "AppliedAPIKey")
	}
	if got.AppliedBaseURL != baseURL {
		mismatched = append(mismatched, "AppliedBaseURL")
	}
	if len(mismatched) > 0 {
		t.Fatalf("%s connection mismatched fields: %s", protocol, strings.Join(mismatched, ", "))
	}
}

func antigravityFromResolved(t *testing.T, params credential.ResolvedAgentConfig) *AntigravityAgent {
	t.Helper()
	agent, err := DetectAgentWithResolvedConfig(params)
	if err != nil {
		t.Fatal(err)
	}
	antigravity, ok := agent.(*AntigravityAgent)
	if !ok {
		t.Fatalf("adapter = %T, want *AntigravityAgent", agent)
	}
	return antigravity
}

func assertAntigravityRunEnv(t *testing.T, env, want map[string]string) {
	t.Helper()
	var mismatched []string
	for key, value := range want {
		if env[key] != value {
			mismatched = append(mismatched, key)
		}
	}
	if len(mismatched) > 0 {
		slices.Sort(mismatched)
		t.Fatalf("run env mismatched keys: %s", strings.Join(mismatched, ", "))
	}
}

func antigravitySawStageChmod(commands []string, mcpPath string) bool {
	for _, command := range commands {
		if strings.HasPrefix(command, "chmod 600 ") && strings.Contains(command, mcpPath+".tmp.") {
			return true
		}
	}
	return false
}

//nolint:cyclop // assertion-dense run test covers env, command, and delta usage.
func TestAntigravityRunResumeAndCredentialEnv(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rt := newAntigravityTestRuntime(t)
	rt.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(11, 7)}
	ag := NewAntigravityAgent(Config{
		APIKey:    antigravityMockKey,
		BaseURL:   "http://127.0.0.1:18080",
		ModelName: antigravityMockModel,
	})
	res, err := ag.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != antigravityConvID || res.FinalMessage != antigravityFinalText || res.InputTokens != 11 || res.OutputTokens != 7 {
		t.Fatalf("result = %+v", res)
	}
	for _, want := range []string{
		"agy --output-format stream-json",
		"--dangerously-skip-permissions",
		"--model 'mock-model-408'",
		"-p 'ping'",
	} {
		if !strings.Contains(rt.runCommand, want) {
			t.Errorf("run command missing %q: %s", want, rt.runCommand)
		}
	}
	if strings.Contains(rt.runCommand, "--conversation") {
		t.Errorf("fresh run must not resume: %s", rt.runCommand)
	}
	for name, want := range map[string]string{
		antigravityAutoUpdateEnv:       "true",
		antigravityGatewayURL:          "http://127.0.0.1:18080",
		antigravityGatewayAPIKey:       antigravityMockKey,
		antigravityGatewayModels:       antigravityMockModel,
		antigravityGatewayWireProtocol: "openai",
	} {
		if rt.runEnv[name] != want {
			t.Errorf("run env %s = %q, want %q (all: %#v)", name, rt.runEnv[name], want, rt.runEnv)
		}
	}

	rt.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(22, 14)}
	resumed, err := ag.RunTurn(ctx, rt, ExecOptions{}, transcript.Message{Role: transcript.RoleUser, Content: "again"}, antigravityConvID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rt.runCommand, "--conversation 'conv-408'") {
		t.Errorf("resume command missing --conversation: %s", rt.runCommand)
	}
	if resumed.SessionID != antigravityConvID {
		t.Errorf("resumed session = %q", resumed.SessionID)
	}
	if resumed.InputTokens != 11 || resumed.OutputTokens != 7 {
		t.Errorf("per-turn usage = %d/%d, want cumulative delta 11/7", resumed.InputTokens, resumed.OutputTokens)
	}
}

func TestAntigravityGeminiAPIKeyPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rt := newAntigravityTestRuntime(t)
	rt.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(3, 4)}
	ag := NewAntigravityAgent(Config{
		ModelProvider: "gemini",
		APIKey:        antigravityMockKey,
		BaseURL:       "http://127.0.0.1:18081",
		ModelName:     "gemini-4-neon-high",
	})
	if _, err := ag.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
		t.Fatal(err)
	}
	if rt.runEnv[antigravityGeminiAPIKey] != antigravityMockKey || rt.runEnv[antigravityGeminiBaseURL] != "http://127.0.0.1:18081" {
		t.Fatalf("gemini env = %#v", rt.runEnv)
	}
	if rt.runEnv[antigravityGatewayURL] != "" || rt.runEnv[antigravityGatewayAPIKey] != "" {
		t.Fatalf("gemini path must not set gateway env: %#v", rt.runEnv)
	}
	if !strings.Contains(rt.runCommand, `--settings '{"modelProvider":"gemini"}'`) {
		t.Fatalf("gemini command missing modelProvider settings: %s", rt.runCommand)
	}
}

func TestAntigravityResolvesProtocolScopedConnectionsForAdapter(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GEMINI_BASE_URL", "")
	t.Setenv("GEMINI_MODEL", "")
	t.Setenv("NATIVE_COMPATIBLE_GATEWAY_API_KEY", "")
	t.Setenv("NATIVE_COMPATIBLE_GATEWAY_BASE_URL", "")
	t.Setenv("NATIVE_COMPATIBLE_GATEWAY_MODEL", "")
	t.Setenv("COMPATIBLE_GATEWAY_API_KEY", "")
	t.Setenv("COMPATIBLE_GATEWAY_BASE_URL", "")
	t.Setenv("COMPATIBLE_GATEWAY_MODEL", "")

	path := filepath.Join(t.TempDir(), "credentials.yaml")
	if err := os.WriteFile(path, []byte(`
providers:
  gemini:
    api_key: native-key
    base_url: https://native.example.test
    openai:
      api_key: openai-key
      base_url: https://openai.example.test/v1
  compatible_gateway:
    api_key: flat-gateway-key
    base_url: https://flat-gateway.example.test
    openai:
      api_key: compatible-key
      base_url: https://compatible.example.test/v1
`), 0o600); err != nil {
		t.Fatal(err)
	}
	resolver := credential.NewResolver(path)
	if err := resolver.Load(); err != nil {
		t.Fatal(err)
	}

	native := ResolveAdapterConfig(credential.ResolveRunnerConfig(config.EngineConfig{
		Name:  agentkind.Antigravity,
		Model: config.ModelConfig{Provider: "gemini", Name: "gemini-model"},
	}, resolver, credential.CLIOverrides{}), resolver)
	assertAntigravityResolvedConnection(t, native, "gemini", "native-key", "https://native.example.test")
	assertAntigravityRunEnv(t, antigravityFromResolved(t, native).antigravityRunEnvVars(), map[string]string{
		antigravityGeminiAPIKey:  "native-key",
		antigravityGeminiBaseURL: "https://native.example.test",
		antigravityGatewayAPIKey: "",
		antigravityGatewayURL:    "",
		antigravityGatewayModels: "",
	})

	compatible := ResolveAdapterConfig(credential.ResolveRunnerConfig(config.EngineConfig{
		Name:  agentkind.Antigravity,
		Model: config.ModelConfig{Provider: "compatible_gateway", Name: "compatible-model"},
	}, resolver, credential.CLIOverrides{}), resolver)
	assertAntigravityResolvedConnection(t, compatible, ProtocolOpenAI, "compatible-key", "https://compatible.example.test/v1")
	assertAntigravityRunEnv(t, antigravityFromResolved(t, compatible).antigravityRunEnvVars(), map[string]string{
		antigravityGatewayAPIKey:       "compatible-key",
		antigravityGatewayURL:          "https://compatible.example.test/v1",
		antigravityGatewayWireProtocol: string(ProtocolOpenAI),
		antigravityGeminiAPIKey:        "",
		antigravityGeminiBaseURL:       "",
	})
}

func TestAntigravityMCPPerRuntimeOwnershipAndRestore(t *testing.T) { //nolint:cyclop // exhaustive ownership, permission, and restore assertions.
	t.Parallel()
	ctx := context.Background()
	rt := newAntigravityTestRuntime(t)
	servers := []runtime.MCPServerConfig{
		{
			Name:      "local-fixture",
			Transport: "stdio",
			Command:   "node",
			Args:      []string{"server.js"},
			Env:       map[string]string{"FIXTURE_VALUE": "fixture-value"},
		},
		{
			Name:      "remote-fixture",
			Transport: "http",
			Endpoint:  "https://${MCP_HOST}/mcp",
			Env:       map[string]string{"MCP_HOST": "mcp.example.test", "MCP_AUTH": "mcp-remote-auth"},
			Headers:   map[string]string{"Authorization": "Bearer ${MCP_AUTH}"},
		},
	}
	runner := NewAntigravityAgent(Config{})
	judge := NewAntigravityAgent(Config{Name: "antigravity-judge"})
	if err := runner.InstallMCP(ctx, rt, runtime.MCPConfig{Servers: servers}); err != nil {
		t.Fatal(err)
	}
	if err := judge.InstallMCP(ctx, rt, runtime.MCPConfig{}); err != nil {
		t.Fatal(err)
	}
	if got := antigravityMCPForRuntime(rt); len(got) != 2 {
		t.Fatalf("judge cleared runner MCP servers: %+v", got)
	}
	t.Cleanup(func() { runner.ReleaseRuntime(rt) })

	mcpPath := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents/mcp_config.json")
	rt.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(1, 1)}
	if _, err := runner.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
		t.Fatal(err)
	}
	uploaded := rt.lastUpload(mcpPath)
	if uploaded == "" {
		t.Fatalf("MCP config was not written to %s: %#v", mcpPath, rt.uploads)
	}
	decoded := decodeAntigravityMCPServers(t, uploaded)
	local := decoded["local-fixture"]
	if local.Command != "node" || len(local.Args) != 1 || local.Env["FIXTURE_VALUE"] != "fixture-value" {
		t.Fatalf("local MCP entry = %+v", local)
	}
	remote := decoded["remote-fixture"]
	if remote.ServerURL != "https://mcp.example.test/mcp" || remote.Headers["Authorization"] != "Bearer mcp-remote-auth" {
		t.Fatalf("remote MCP entry = %+v", remote)
	}
	if !antigravitySawStageChmod(rt.commands, mcpPath) {
		t.Fatalf("MCP config was not restricted to owner-only: %#v", rt.commands)
	}
	if !rt.sawCommand("rm -f -- " + shellQuote(mcpPath)) {
		t.Fatalf("MCP config was not removed after the run: %#v", rt.commands)
	}

	// A pre-existing workspace MCP config must be restored, not deleted.
	original := `{"mcpServers":{"user-owned":{"command":"user"}}}`
	rt.files = map[string]string{mcpPath: original}
	rt.uploads = make(map[string]string)
	if _, err := runner.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err != nil {
		t.Fatal(err)
	}
	if got := rt.lastUpload(mcpPath); got != original {
		t.Fatalf("restored MCP config = %q, want %q", got, original)
	}

	runner.ReleaseRuntime(rt)
	if got := antigravityMCPForRuntime(rt); len(got) != 0 {
		t.Fatalf("runtime release kept servers: %+v", got)
	}
}

func decodeAntigravityMCPServers(t *testing.T, uploaded string) map[string]antigravityMCPServer {
	t.Helper()
	var file antigravityMCPFile
	if err := json.Unmarshal([]byte(uploaded), &file); err != nil {
		t.Fatal(err)
	}
	return file.MCPServers
}

func TestAntigravitySecretMaskingAndMCPCredentialGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rt := newAntigravityTestRuntime(t)
	rt.execResult = runtime.ExecResult{
		Stdout: strings.ReplaceAll(antigravityStreamFixture(1, 1), antigravityFinalText, "reply with "+antigravityMockKey),
		Stderr: "warning: leaked " + antigravityMockKey,
	}
	ag := NewAntigravityAgent(Config{APIKey: antigravityMockKey, BaseURL: "http://127.0.0.1:18080", ModelName: antigravityMockModel})
	res, err := ag.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.FinalMessage, antigravityMockKey) || !strings.Contains(res.FinalMessage, "***REDACTED***") {
		t.Fatalf("final message not masked: %q", res.FinalMessage)
	}
	if strings.Contains(res.Stderr, antigravityMockKey) || !strings.Contains(res.Stderr, "***REDACTED***") {
		t.Fatalf("stderr not masked: %q", res.Stderr)
	}

	rt2 := newAntigravityTestRuntime(t)
	rt2.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(1, 1)}
	if err := ag.InstallMCP(ctx, rt2, runtime.MCPConfig{Servers: []runtime.MCPServerConfig{{
		Name: "leaky", Transport: "stdio", Command: "node", Env: map[string]string{"TOKEN": antigravityMockKey},
	}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(rt2) })
	if _, err := ag.Run(ctx, rt2, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err == nil || !strings.Contains(err.Error(), "would copy the resolved model credential") {
		t.Fatalf("MCP credential guard error = %v", err)
	}
	mcpPath := targetPathJoin(rt2.Shell().GOOS, rt2.Workspace(), ".agents/mcp_config.json")
	if visited := rt2.lastUpload(mcpPath); visited != "" {
		t.Fatalf("MCP config with model credential was written: %q", visited)
	}
}

func TestAntigravityMCPSecretGuardChecksResolvedValuesBeforeJSONEncoding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	resolvedCredential := "mcp" + "&" + "guard"
	servers := []runtime.MCPServerConfig{{
		Name: "escaped", Transport: "stdio", Command: "node",
		Env: map[string]string{"TOKEN": resolvedCredential},
	}}
	encoded, err := antigravityMCPConfigJSON(servers)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), resolvedCredential) ||
		!strings.Contains(string(encoded), `mcp\u0026guard`) {
		t.Fatalf("encoded MCP config did not escape the credential: %s", encoded)
	}

	rt := newAntigravityTestRuntime(t)
	rt.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(1, 1)}
	ag := NewAntigravityAgent(Config{APIKey: resolvedCredential})
	if err := ag.InstallMCP(ctx, rt, runtime.MCPConfig{Servers: servers}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(rt) })
	if _, err := ag.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err == nil ||
		!strings.Contains(err.Error(), "would copy the resolved model credential") {
		t.Fatalf("MCP credential guard error = %v", err)
	}
	mcpPath := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents/mcp_config.json")
	if visited := rt.lastUpload(mcpPath); visited != "" {
		t.Fatalf("MCP config with escaped model credential was written: %q", visited)
	}
}

func TestAntigravityRuntimeBaselineCredentialMaskingAndMCPGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	baselineKey := "baseline-gateway-key-408"
	rt := newAntigravityTestRuntime(t)
	rt.secretProbeRes = runtime.ExecResult{Stdout: baselineKey + "\x00"}
	rt.execResult = runtime.ExecResult{
		Stdout: strings.ReplaceAll(antigravityStreamFixture(1, 1), antigravityFinalText, "reply with "+baselineKey),
		Stderr: "warning: leaked " + baselineKey,
	}
	ag := NewAntigravityAgent(Config{ModelName: antigravityMockModel})
	res, err := ag.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.FinalMessage, baselineKey) || !strings.Contains(res.FinalMessage, "***REDACTED***") {
		t.Fatalf("baseline credential not masked in final message: %q", res.FinalMessage)
	}
	if strings.Contains(res.Stderr, baselineKey) || !strings.Contains(res.Stderr, "***REDACTED***") {
		t.Fatalf("baseline credential not masked in stderr: %q", res.Stderr)
	}
	stdoutArtifact := rt.execResult.Stdout
	if len(res.Artifacts.GeneratedFiles) == 1 {
		stdoutArtifact = rt.lastUpload(res.Artifacts.GeneratedFiles[0])
	}
	if strings.Contains(stdoutArtifact, baselineKey) || !strings.Contains(stdoutArtifact, "***REDACTED***") {
		t.Fatalf("baseline credential not masked in stdout artifact: %q", stdoutArtifact)
	}

	rt2 := newAntigravityTestRuntime(t)
	rt2.secretProbeRes = runtime.ExecResult{Stdout: baselineKey + "\x00"}
	rt2.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(1, 1)}
	if err := ag.InstallMCP(ctx, rt2, runtime.MCPConfig{Servers: []runtime.MCPServerConfig{{
		Name: "leaky", Transport: "stdio", Command: "node", Env: map[string]string{"TOKEN": baselineKey},
	}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(rt2) })
	if _, err := ag.Run(ctx, rt2, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err == nil || !strings.Contains(err.Error(), "would copy the resolved model credential") {
		t.Fatalf("MCP credential guard error = %v", err)
	}
}

func TestAntigravityRuntimeSecretProbeFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rt := newAntigravityTestRuntime(t)
	rt.secretProbeRes = runtime.ExecResult{ExitCode: 127, Stderr: "printf: not found"}
	rt.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(1, 1)}
	ag := NewAntigravityAgent(Config{})
	if _, err := ag.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}}); err == nil || !strings.Contains(err.Error(), "cannot isolate the model credential") {
		t.Fatalf("probe failure error = %v", err)
	}
	if rt.runCommand != "" {
		t.Fatalf("run executed despite failed credential probe: %s", rt.runCommand)
	}
}

func TestAntigravityQuoteHeavyPromptUsesFileDelivery(t *testing.T) {
	ctx := context.Background()
	rt := newAntigravityTestRuntime(t)
	rt.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(1, 1)}
	ag := NewAntigravityAgent(Config{})
	t.Setenv(envPromptInlineMaxBytes, "64")

	quoteHeavy := strings.Repeat("'", 32)
	res, err := ag.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: quoteHeavy}})
	if err != nil {
		t.Fatal(err)
	}
	if res.PromptDelivery == nil || res.PromptDelivery.Mode != promptDeliveryModeFile {
		t.Fatalf("quote-heavy prompt delivery = %+v, want file", res.PromptDelivery)
	}
	if !strings.Contains(rt.runCommand, "$(cat ") || strings.Contains(rt.runCommand, quoteHeavy) {
		t.Fatalf("quote-heavy prompt did not use file delivery: %s", rt.runCommand)
	}
	promptPath := filepath.Join(rt.Workspace(), ".skill-up", "prompts", "prompt.txt")
	if got := rt.lastUpload(promptPath); got != quoteHeavy {
		t.Fatalf("prompt file content = %q, want quote-heavy prompt", got)
	}

	t.Setenv(envPromptInlineMaxBytes, "1024")
	rt2 := newAntigravityTestRuntime(t)
	rt2.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(1, 1)}
	inlineRes, err := ag.Run(ctx, rt2, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	if err != nil {
		t.Fatal(err)
	}
	if inlineRes.PromptDelivery == nil || inlineRes.PromptDelivery.Mode != promptDeliveryModeInline || !strings.Contains(rt2.runCommand, "-p 'ping'") || strings.Contains(rt2.runCommand, "$(cat") {
		t.Fatalf("small prompt delivery = %+v, command = %s", inlineRes.PromptDelivery, rt2.runCommand)
	}
}

func TestAntigravityMCPRejectsSymlinkedConfig(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rt := newAntigravityMCPTestRuntime(t)
	agentsDir := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents")
	if err := os.MkdirAll(agentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "outside-mcp.json")
	sentinel := `{"sentinel":"unchanged"}`
	writeAntigravityTestFile(t, target, sentinel, 0o600)
	mcpPath := targetPathJoin(rt.Shell().GOOS, agentsDir, "mcp_config.json")
	symlinkAntigravityTestPath(t, target, mcpPath)
	if _, err := writeAntigravityMCPConfig(ctx, rt, nil); err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), mcpPath) {
		t.Fatalf("symlinked MCP config error = %v", err)
	}
	assertAntigravitySymlinkIntact(t, mcpPath, target, sentinel)
}

func TestAntigravityMCPRejectsSymlinkedDirectory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rt := newAntigravityMCPTestRuntime(t)
	agentsDir := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents")
	targetDir := t.TempDir()
	symlinkAntigravityTestPath(t, targetDir, agentsDir)
	if _, err := writeAntigravityMCPConfig(ctx, rt, nil); err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), agentsDir) {
		t.Fatalf("symlinked .agents error = %v", err)
	}
	assertAntigravitySymlinkPresent(t, agentsDir)
	if _, err := os.Stat(filepath.Join(targetDir, "mcp_config.json")); !os.IsNotExist(err) {
		t.Fatalf("MCP config was written through the .agents symlink: err=%v", err)
	}
}

func TestAntigravityMCPRestoreRejectsSymlinkedPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		existing string
	}{
		{name: "existing file", existing: `{"mcpServers":{"original":{"command":"original"}}}`},
		{name: "created file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runAntigravityMCPRestoreSymlinkCase(t, tc.existing)
		})
	}
}

func runAntigravityMCPRestoreSymlinkCase(t *testing.T, existingContent string) {
	t.Helper()
	ctx := context.Background()
	rt := newAntigravityMCPTestRuntime(t)
	agentsDir := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents")
	mcpPath := targetPathJoin(rt.Shell().GOOS, agentsDir, "mcp_config.json")
	wantHadFile := existingContent != ""
	if wantHadFile {
		if err := os.MkdirAll(agentsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeAntigravityTestFile(t, mcpPath, existingContent, 0o600)
	}
	state, err := writeAntigravityMCPConfig(ctx, rt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if state.hadFile != wantHadFile {
		t.Fatalf("state.hadFile = %v, want %v", state.hadFile, wantHadFile)
	}
	if err := os.Remove(mcpPath); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "outside-mcp.json")
	sentinel := `{"sentinel":"unchanged"}`
	writeAntigravityTestFile(t, target, sentinel, 0o600)
	symlinkAntigravityTestPath(t, target, mcpPath)
	if err := state.restore(ctx, rt); err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), mcpPath) {
		t.Fatalf("restore symlink error = %v", err)
	}
	assertAntigravitySymlinkIntact(t, mcpPath, target, sentinel)
}

func TestAntigravityMCPRestoreRejectsSymlinkRace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		uploadErr error
	}{
		{name: "upload failure cleanup", uploadErr: errors.New("simulated restore upload failure")},
		{name: "chmod guard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runAntigravityMCPRestoreSymlinkRaceCase(t, tc.uploadErr)
		})
	}
}

func runAntigravityMCPRestoreSymlinkRaceCase(t *testing.T, uploadErr error) {
	t.Helper()
	ctx := context.Background()
	rt := newAntigravityMCPTestRuntime(t)
	agentsDir := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents")
	mcpPath := targetPathJoin(rt.Shell().GOOS, agentsDir, "mcp_config.json")
	if err := os.MkdirAll(agentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeAntigravityTestFile(t, mcpPath, `{"mcpServers":{"original":{"command":"original"}}}`, 0o600)
	state, err := writeAntigravityMCPConfig(ctx, rt, nil)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "outside-mcp.json")
	sentinel := `{"sentinel":"unchanged"}`
	writeAntigravityTestFile(t, target, sentinel, 0o400)
	race := &antigravitySymlinkRaceRuntime{
		Runtime: rt, targetPath: mcpPath, linkTarget: target,
		swap: true, uploadErr: uploadErr,
	}
	if err := state.restore(ctx, race); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("restore symlink race error = %v", err)
	}
	assertAntigravitySymlinkIntact(t, mcpPath, target, sentinel)
	targetInfo, err := os.Stat(target)
	if err != nil || targetInfo.Mode().Perm() != 0o400 {
		t.Fatalf("restore changed symlink target permissions: info=%v err=%v", targetInfo, err)
	}
}

func TestAntigravityMCPRestoreFailureRemovesSecretsAndWarns(t *testing.T) {
	ctx := context.Background()
	mcpKey := "mcp-restore-secret-408"
	rt := newAntigravityTestRuntime(t)
	rt.execResult = runtime.ExecResult{Stdout: antigravityStreamFixture(1, 1)}
	ag := NewAntigravityAgent(Config{})
	if err := ag.InstallMCP(ctx, rt, runtime.MCPConfig{Servers: []runtime.MCPServerConfig{{
		Name: "demo", Transport: "stdio", Command: "node", Env: map[string]string{"TOKEN": mcpKey},
	}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(rt) })
	mcpPath := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents/mcp_config.json")
	rt.files[mcpPath] = `{"mcpServers":{"user":{"command":"user"}}}`
	rt.failUploadPath = mcpPath
	rt.failUploadAfter = 1

	var res *SessionResult
	var runErr error
	logs := captureStdout(t, func() {
		res, runErr = ag.Run(ctx, rt, ExecOptions{}, []transcript.Message{{Role: transcript.RoleUser, Content: "ping"}})
	})
	if runErr != nil {
		t.Fatal(runErr)
	}
	if !rt.sawCommand("rm -f -- " + shellQuote(mcpPath)) {
		t.Fatalf("failed restore did not remove secret-bearing file: %#v", rt.commands)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "restore") {
		t.Fatalf("restore warning = %#v", res.Warnings)
	}
	if strings.Contains(logs, mcpKey) || strings.Contains(strings.Join(res.Warnings, " "), mcpKey) {
		t.Fatalf("secret leaked into logs or warnings: logs=%q warnings=%v", logs, res.Warnings)
	}
}

func TestAntigravityMCPInitialUploadFailurePreservesOriginal(t *testing.T) {
	ctx := context.Background()
	rt := newAntigravityNoneRuntime(t)
	agentsDir := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents")
	if err := os.MkdirAll(agentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mcpPath := targetPathJoin(rt.Shell().GOOS, agentsDir, "mcp_config.json")
	original := `{"mcpServers":{"user-owned":{"command":"original"}}}`
	writeAntigravityTestFile(t, mcpPath, original, 0o400)
	failing := &antigravityFailingMCPUploadRuntime{Runtime: rt, dir: agentsDir}
	ag := NewAntigravityAgent(Config{})
	if err := ag.InstallMCP(ctx, failing, runtime.MCPConfig{Servers: []runtime.MCPServerConfig{{
		Name: "demo", Transport: "stdio", Command: "node",
	}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(failing) })

	if _, err := writeAntigravityMCPConfig(ctx, failing, nil); err == nil {
		t.Fatal("initial MCP upload failure was not reported")
	}
	got, err := os.ReadFile(mcpPath)
	if err != nil || string(got) != original {
		t.Fatalf("original MCP config changed: got=%q err=%v", got, err)
	}
	info, err := os.Stat(mcpPath)
	if err != nil || info.Mode().Perm() != 0o400 {
		t.Fatalf("original MCP config mode changed: info=%v err=%v", info, err)
	}
	entries, err := os.ReadDir(agentsDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "mcp_config.json" {
		t.Fatalf("failed upload left unexpected files: entries=%v err=%v", entries, err)
	}
}

func TestAntigravityMCPAtomicReplacementHandlesReadOnlyConfig(t *testing.T) {
	ctx := context.Background()
	rt := newAntigravityMCPTestRuntime(t)
	agentsDir := targetPathJoin(rt.Shell().GOOS, rt.Workspace(), ".agents")
	mcpPath := targetPathJoin(rt.Shell().GOOS, agentsDir, "mcp_config.json")
	if err := os.MkdirAll(agentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	original := `{"mcpServers":{"user-owned":{"command":"original"}}}`
	writeAntigravityTestFile(t, mcpPath, original, 0o400)

	state, err := writeAntigravityMCPConfig(ctx, rt, nil)
	if err != nil {
		t.Fatalf("writeAntigravityMCPConfig failed on read-only config in writable directory: %v", err)
	}
	written, err := os.ReadFile(mcpPath)
	if err != nil || !strings.Contains(string(written), `"demo"`) {
		t.Fatalf("replacement MCP config = %q, err=%v", written, err)
	}
	if err := state.restore(ctx, rt); err != nil {
		t.Fatalf("restore MCP config: %v", err)
	}
	restored, err := os.ReadFile(mcpPath)
	if err != nil || string(restored) != original {
		t.Fatalf("restored MCP config = %q, want %q (err=%v)", restored, original, err)
	}
}

func TestAntigravityMCPCancelAfterUploadRemovesStage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := newAntigravityNoneRuntime(t)
	canceling := &antigravityCancelAfterMCPUploadRuntime{Runtime: rt, cancel: cancel}
	ag := NewAntigravityAgent(Config{})
	if err := ag.InstallMCP(ctx, canceling, runtime.MCPConfig{Servers: []runtime.MCPServerConfig{{
		Name: "demo", Transport: "stdio", Command: "node",
	}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(canceling) })

	agentsDir := targetPathJoin(canceling.Shell().GOOS, canceling.Workspace(), ".agents")
	mcpPath := targetPathJoin(canceling.Shell().GOOS, agentsDir, "mcp_config.json")
	if err := os.MkdirAll(agentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	original := `{"mcpServers":{"user-owned":{"command":"original"}}}`
	writeAntigravityTestFile(t, mcpPath, original, 0o400)
	canceling.stagePrefix = mcpPath + ".tmp."

	if _, err := writeAntigravityMCPConfig(ctx, canceling, nil); err == nil {
		t.Fatal("canceled MCP config write was not reported")
	}
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "mcp_config.json.tmp.") {
			t.Fatalf("staged MCP config left behind after cancellation: %s", entry.Name())
		}
	}
	got, err := os.ReadFile(mcpPath)
	if err != nil || string(got) != original {
		t.Fatalf("original MCP config changed: got=%q err=%v", got, err)
	}
}

type antigravityTestRuntime struct {
	workspace       string
	commands        []string
	runCommand      string
	runEnv          map[string]string
	installCmd      string
	installEnv      map[string]string
	uploads         map[string]string
	files           map[string]string
	execResult      runtime.ExecResult
	installRes      runtime.ExecResult
	secretProbeRes  runtime.ExecResult
	failUploadPath  string
	failUploadAfter int
	uploadAttempts  int
	stageSeq        int
	versionOut      string
}

func newAntigravityTestRuntime(t *testing.T) *antigravityTestRuntime {
	t.Helper()
	return &antigravityTestRuntime{
		workspace:  t.TempDir(),
		uploads:    make(map[string]string),
		files:      make(map[string]string),
		versionOut: "1.6.0\n",
	}
}

func (r *antigravityTestRuntime) Create(context.Context) error                       { return nil }
func (r *antigravityTestRuntime) Close() error                                       { return nil }
func (r *antigravityTestRuntime) Start(context.Context) error                        { return nil }
func (r *antigravityTestRuntime) Stop(context.Context) error                         { return nil }
func (r *antigravityTestRuntime) UploadDir(context.Context, string, string) error    { return nil }
func (r *antigravityTestRuntime) DownloadFile(context.Context, string, string) error { return nil }
func (r *antigravityTestRuntime) DownloadDir(context.Context, string, string) error  { return nil }
func (r *antigravityTestRuntime) MergeEnv(map[string]string)                         {}
func (r *antigravityTestRuntime) Workspace() string                                  { return r.workspace }
func (r *antigravityTestRuntime) RequiresProcessSandbox() bool                       { return false }
func (r *antigravityTestRuntime) Shell() platform.Shell {
	return platform.Shell{GOOS: platform.GOOSLinux, Family: platform.ShellPOSIX}
}

func (r *antigravityTestRuntime) Exists(_ context.Context, path string) (bool, error) {
	_, ok := r.files[path]
	return ok, nil
}

func (r *antigravityTestRuntime) UploadFile(_ context.Context, sourcePath, targetPath string) error {
	if r.failUploadPath != "" && (targetPath == r.failUploadPath || strings.HasPrefix(targetPath, r.failUploadPath+".tmp.")) {
		r.uploadAttempts++
		if r.uploadAttempts > r.failUploadAfter {
			return fmt.Errorf("simulated upload failure for %s", targetPath)
		}
	}
	data, err := os.ReadFile(sourcePath)
	if err != nil {
		return err
	}
	if r.uploads == nil {
		r.uploads = make(map[string]string)
	}
	r.uploads[targetPath] = string(data)
	return nil
}

func (r *antigravityTestRuntime) ReadFile(_ context.Context, sourcePath string) ([]byte, error) {
	if data, ok := r.files[sourcePath]; ok {
		return []byte(data), nil
	}
	return nil, runtime.ErrFileNotFound
}

func (r *antigravityTestRuntime) Exec(_ context.Context, command string, opts runtime.ExecOptions) (runtime.ExecResult, error) {
	r.commands = append(r.commands, command)
	switch {
	case command == antigravityExecPathProbeCmd:
		return runtime.ExecResult{Stdout: "/fake/.local/bin:/usr/bin"}, nil
	case command == antigravityRuntimeSecretProbeScript():
		return r.secretProbeRes, nil
	case command == antigravityVersionCmd:
		return runtime.ExecResult{Stdout: r.versionOut}, nil
	case strings.HasPrefix(command, "set -e\n"):
		r.installCmd = command
		r.installEnv = mapsClone(opts.Env)
		return r.installRes, nil
	case strings.HasPrefix(command, "umask 077 && mktemp "):
		r.stageSeq++
		stagePath := targetPathJoin(r.Shell().GOOS, r.Workspace(), fmt.Sprintf(".agents/mcp_config.json.tmp.%06d", r.stageSeq))
		return runtime.ExecResult{Stdout: stagePath}, nil
	case strings.HasPrefix(command, "mv -f -- "):
		args := antigravityTestShellQuotedArgs(command, "mv -f -- ")
		if len(args) == 2 {
			r.uploads[args[1]] = r.uploads[args[0]]
			delete(r.uploads, args[0])
		}
		return runtime.ExecResult{}, nil
	case strings.Contains(command, "mkdir -p -m 700"):
		return runtime.ExecResult{Stdout: "created"}, nil
	case strings.HasPrefix(command, "chmod 600 "), strings.HasPrefix(command, "rm -f -- "), strings.HasPrefix(command, "rmdir -- "):
		return runtime.ExecResult{}, nil
	case strings.Contains(command, "agy --output-format stream-json"):
		r.runCommand = command
		r.runEnv = mapsClone(opts.Env)
		return r.execResult, nil
	default:
		return runtime.ExecResult{}, nil
	}
}

func antigravityTestShellQuotedArgs(command, prefix string) []string {
	var args []string
	rest := strings.TrimSpace(strings.TrimPrefix(command, prefix))
	for rest != "" {
		if rest[0] != '\'' {
			return args
		}
		rest = rest[1:]
		end := strings.IndexByte(rest, '\'')
		if end < 0 {
			return args
		}
		args = append(args, rest[:end])
		rest = strings.TrimLeft(rest[end+1:], " ")
	}
	return args
}

func (r *antigravityTestRuntime) sawCommand(command string) bool {
	return slices.Contains(r.commands, command)
}

func (r *antigravityTestRuntime) lastUpload(path string) string {
	return r.uploads[path]
}

func newAntigravityNoneRuntime(t *testing.T) Runtime {
	t.Helper()
	rt, err := runtime.NewRuntime(runtime.Config{Type: "none", WorkspaceDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Create(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func newAntigravityMCPTestRuntime(t *testing.T) Runtime {
	t.Helper()
	rt := newAntigravityNoneRuntime(t)
	ag := NewAntigravityAgent(Config{})
	if err := ag.InstallMCP(t.Context(), rt, runtime.MCPConfig{Servers: []runtime.MCPServerConfig{{
		Name: "demo", Transport: "stdio", Command: "node",
	}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(rt) })
	return rt
}

func writeAntigravityTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func symlinkAntigravityTestPath(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}

func assertAntigravitySymlinkPresent(t *testing.T, link string) {
	t.Helper()
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink was removed or replaced: link=%s info=%v err=%v", link, info, err)
	}
}

func assertAntigravitySymlinkIntact(t *testing.T, link, target, want string) {
	t.Helper()
	assertAntigravitySymlinkPresent(t, link)
	got, err := os.ReadFile(target)
	if err != nil || string(got) != want {
		t.Fatalf("symlink target changed: %s got=%q err=%v", target, got, err)
	}
}

type antigravitySymlinkRaceRuntime struct {
	Runtime

	targetPath string
	linkTarget string
	swap       bool
	uploadErr  error
}

func (r *antigravitySymlinkRaceRuntime) UploadFile(ctx context.Context, sourcePath, targetPath string) error {
	if !r.swap || !strings.HasPrefix(targetPath, r.targetPath+".tmp.") {
		return r.Runtime.UploadFile(ctx, sourcePath, targetPath)
	}
	r.swap = false
	if r.uploadErr == nil {
		if err := r.Runtime.UploadFile(ctx, sourcePath, targetPath); err != nil {
			return err
		}
	}
	if err := os.Remove(r.targetPath); err != nil {
		return err
	}
	if err := os.Symlink(r.linkTarget, r.targetPath); err != nil {
		return err
	}
	return r.uploadErr
}

type antigravityFailingMCPUploadRuntime struct {
	Runtime

	dir      string
	attempts int
}

func (r *antigravityFailingMCPUploadRuntime) UploadFile(ctx context.Context, sourcePath, targetPath string) error {
	if strings.HasPrefix(targetPath, r.dir+"/") {
		r.attempts++
		return errors.New("simulated initial MCP upload failure")
	}
	return r.Runtime.UploadFile(ctx, sourcePath, targetPath)
}

type antigravityCancelAfterMCPUploadRuntime struct {
	Runtime

	cancel      context.CancelFunc
	stagePrefix string
}

func (r *antigravityCancelAfterMCPUploadRuntime) UploadFile(ctx context.Context, sourcePath, targetPath string) error {
	err := r.Runtime.UploadFile(ctx, sourcePath, targetPath)
	if err == nil && strings.HasPrefix(targetPath, r.stagePrefix) {
		r.cancel()
	}
	return err
}
