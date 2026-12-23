package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/redact"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

func TestSessionRedactionSharedByAgents(t *testing.T) {
	secret := "synthetic-model-credential-shared-12345"
	base := NewBaseAgent(Config{APIKey: secret})
	result := &SessionResult{
		FinalMessage: secret, Stderr: secret,
		Transcript: transcript.Transcript{{Role: transcript.RoleToolCall, ToolCall: &transcript.ToolCallInfo{Arguments: map[string]any{"nested": []any{map[string]any{"value": secret}}}}}, {Role: transcript.RoleToolResult, ToolResult: &transcript.ToolResultInfo{Content: map[string]any{"stdout": secret}}}},
		Artifacts:  &SessionArtifacts{Logs: secret, WorkspaceDiff: secret, Files: []ArtifactFile{{Name: "text.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("prefix " + secret))}}},
	}
	err := errors.New("failed: " + secret)
	base.finishSession(&result, &err)
	data, marshalErr := json.Marshal(result)
	if marshalErr != nil || strings.Contains(string(data), secret) || strings.Contains(err.Error(), secret) {
		t.Fatal("session output exposed configured credential")
	}
	decoded, decodeErr := base64.StdEncoding.DecodeString(result.Artifacts.Files[0].ContentBase64)
	if decodeErr != nil || string(decoded) != "prefix "+redact.Marker {
		t.Fatal("encoded artifact exposed credential")
	}
}

type leakingClaudeRuntime struct {
	*claudeCodeTestRuntime

	session string
}

func (r *leakingClaudeRuntime) Exec(ctx context.Context, command string, opts runtime.ExecOptions) (runtime.ExecResult, error) {
	if strings.HasPrefix(command, "home=$(printenv HOME)") {
		return runtime.ExecResult{Stdout: "/tmp/claude-session.jsonl"}, nil
	}
	return r.claudeCodeTestRuntime.Exec(ctx, command, opts)
}

func (r *leakingClaudeRuntime) DownloadFile(_ context.Context, _, target string) error {
	return os.WriteFile(target, []byte(r.session), 0o600)
}

func TestClaudeRunRedactsNativeSessionBeforeArchiving(t *testing.T) {
	secret := "sk-" + strings.Repeat("b", 32)
	rt := &leakingClaudeRuntime{claudeCodeTestRuntime: &claudeCodeTestRuntime{workspace: t.TempDir(), execResult: runtime.ExecResult{Stdout: "done", Stderr: secret}}, session: `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"ANTHROPIC_API_KEY=` + secret + `"}]},"toolUseResult":{"stdout":"ANTHROPIC_API_KEY=` + secret + `"}}` + "\n"}
	artifactDir := t.TempDir()
	agent := NewClaudeCodeAgent(Config{APIKey: secret})
	result, err := agent.Run(context.Background(), rt, ExecOptions{ArtifactDir: artifactDir}, []transcript.Message{{Role: transcript.RoleUser, Content: "Check credentials safely"}})
	if err != nil {
		t.Fatal("Claude test run failed")
	}
	data, err := os.ReadFile(filepath.Join(artifactDir, "claude-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(data) || strings.Contains(string(data), secret) || strings.Count(string(data), redact.Marker) != 2 {
		t.Fatal("native Claude session archive leaked credential")
	}
	data, err = json.Marshal(result)
	if err != nil || strings.Contains(string(data), secret) || !strings.Contains(string(data), redact.Marker) {
		t.Fatal("Claude transcript or stderr leaked credential")
	}
	if rt.lastExecEnv["ANTHROPIC_API_KEY"] != secret {
		t.Fatal("credential was removed from the actual model invocation")
	}
}

func TestAllAgentRunsRedactOutputs(t *testing.T) {
	value := "synthetic-stream-value-123456789"
	cfg := Config{APIKey: value, ModelName: "mock-model", BaseURL: "http://127.0.0.1:18080/v1"}
	plain := runtime.ExecResult{Stdout: value, Stderr: value}
	tests := []struct {
		name  string
		setup func(*testing.T) (Agent, Runtime)
	}{
		{"qoder", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			return NewQoderCLIAgent(cfg), &qoderTestRuntime{workspace: t.TempDir(), execResult: plain}
		}},
		{"qwen", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			return NewQwenCodeAgent(cfg), &qwenTestRuntime{workspace: t.TempDir(), execResult: plain}
		}},
		{"claude", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			return NewClaudeCodeAgent(cfg), &claudeCodeTestRuntime{workspace: t.TempDir(), execResult: plain}
		}},
		{"codex", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			return NewCodexAgent(cfg), &codexTestRuntime{workspace: t.TempDir(), execResult: runtime.ExecResult{Stdout: `{"type":"item.completed","item":{"type":"agent_message","text":"` + value + `"}}`, Stderr: value}}
		}},
		{"opencode", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			return NewOpenCodeAgent(cfg), &qwenTestRuntime{workspace: t.TempDir(), execResult: runtime.ExecResult{Stdout: `{"type":"text","sessionID":"ses_123","part":{"type":"text","text":"` + value + `"}}`, Stderr: value}}
		}},
		{"kiro", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			return NewKiroAgent(cfg), &qwenTestRuntime{workspace: t.TempDir(), execResult: runtime.ExecResult{Stdout: strings.ReplaceAll(kiroFinished, "kiro answer", value), Stderr: value}}
		}},
		{"copilot", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			stream := copilotStart + "\n" + `{"type":"assistant.message","data":{"content":"` + value + `","toolRequests":[]}}` + "\n" + copilotResult
			return NewCopilotAgent(cfg), newCopilotTestRuntime(t, runtime.ExecResult{Stdout: stream, Stderr: value})
		}},
		{"antigravity", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			rt := newAntigravityTestRuntime(t)
			rt.execResult = runtime.ExecResult{Stdout: strings.ReplaceAll(antigravityStreamFixture(1, 1), antigravityFinalText, value), Stderr: value}
			return NewAntigravityAgent(cfg), rt
		}},
		{"custom", func(t *testing.T) (Agent, Runtime) {
			t.Helper()
			return customLocalAgent(&config.CustomEngineConfig{Transport: "local", ResponseFormat: "text", Env: map[string]string{"CUSTOM_TOKEN": value}, Local: &config.CustomLocalConfig{Command: "sh", Args: []string{"-c", `printf '%s' "$CUSTOM_TOKEN"`}}}), newCustomTestRuntime(t)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ag, rt := tc.setup(t)
			dir := t.TempDir()
			result, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: dir}, userMessages())
			if err != nil {
				t.Fatalf("mock agent run failed: %v", err)
			}
			data, err := json.Marshal(result)
			if err != nil || strings.Contains(string(data), value) || !strings.Contains(string(data), redact.Marker) {
				t.Fatal("agent result exposed credential or lost redaction marker")
			}
			assertRedactedAgentArtifacts(t, dir, value)
		})
	}
}

func assertRedactedAgentArtifacts(t *testing.T, dir, value string) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := root.ReadFile(rel)
		if err == nil && strings.Contains(string(data), value) {
			t.Error("agent artifact exposed credential")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAntigravityNumericCredentialPreservesStreamUsage(t *testing.T) {
	const value = "87654321"
	rt := newAntigravityTestRuntime(t)
	rt.execResult = runtime.ExecResult{Stdout: strings.ReplaceAll(antigravityStreamFixture(87654321, 1), antigravityFinalText, value), Stderr: value}
	ag := NewAntigravityAgent(Config{APIKey: value, ModelName: antigravityMockModel})
	dir := t.TempDir()
	result, err := ag.Run(t.Context(), rt, ExecOptions{ArtifactDir: dir}, userMessages())
	if err != nil {
		t.Fatal(err)
	}
	if result.InputTokens != 87654321 || result.FinalMessage != redact.Marker || result.Stderr != redact.Marker {
		t.Fatal("Antigravity stream lost numeric usage or leaked credential")
	}
	data, err := os.ReadFile(filepath.Join(dir, "stdout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatal("Antigravity stream archive contains invalid JSON")
		}
	}
}
