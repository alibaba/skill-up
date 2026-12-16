//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/mcp"
	evalruntime "github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

func TestCopilotMockEndpoint(t *testing.T) {
	if os.Getenv("SKILL_UP_COPILOT_E2E") != "1" {
		t.Skip("set SKILL_UP_COPILOT_E2E=1 with the pinned GitHub Copilot CLI installed")
	}
	copilotPath := os.Getenv("COPILOT_BIN")
	if copilotPath == "" {
		var err error
		copilotPath, err = exec.LookPath("copilot")
		if err != nil {
			t.Fatalf("copilot CLI not found: %v", err)
		}
	}

	const mockKey = "mock-copilot-e2e-key"
	// A marker only the first answer carries, so the resume assertion cannot be
	// satisfied by the prompt text alone.
	const firstAnswerMarker = "PRIME_ASSISTANT_MARKER"
	var requests int
	var resumeReplayedPrompt, resumeReplayedAnswer bool
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"mock-model-e2e","object":"model"}]}`)
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+mockKey {
			http.Error(w, "unexpected authorization", http.StatusUnauthorized)
			return
		}
		var request struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if request.Model != "mock-model-e2e" || len(request.Messages) == 0 {
			http.Error(w, "unexpected model or messages", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests++
		current := requests
		mu.Unlock()
		switch current {
		case 1:
			writeCopilotMockText(t, w, firstAnswerMarker+" MOCK_OK")
		case 2:
			replayedPrompt := copilotMessagesContain(request.Messages, "Reply with MOCK_OK")
			replayedAnswer := copilotMessagesContain(request.Messages, firstAnswerMarker)
			mu.Lock()
			resumeReplayedPrompt, resumeReplayedAnswer = replayedPrompt, replayedAnswer
			mu.Unlock()
			if !replayedPrompt {
				t.Errorf("resumed model request did not replay the first prompt: messages=%+v", request.Messages)
			}
			if !replayedAnswer {
				t.Errorf("resumed model request did not replay the first assistant answer: messages=%+v", request.Messages)
			}
			toolName := ""
			for _, tool := range request.Tools {
				if tool.Function.Name == "copilot-e2e-ping" {
					toolName = tool.Function.Name
					break
				}
			}
			if toolName == "" {
				t.Errorf("resumed model request did not expose the configured MCP tool; tools=%v", request.Tools)
				writeCopilotMockText(t, w, "RESUMED_OK")
				return
			}
			writeCopilotMockToolCall(t, w, toolName, `{"text":"from-e2e"}`)
		case 3:
			sawToolResult := false
			for _, message := range request.Messages {
				if message.Role == "tool" && strings.Contains(fmt.Sprint(message.Content), "MOCK_MCP_PONG") {
					sawToolResult = true
					break
				}
			}
			if !sawToolResult {
				t.Errorf("follow-up model request was missing the MCP tool result: messages=%+v", request.Messages)
			}
			writeCopilotMockToolCall(t, w, "bash", `{"command":"printf '%s' \"${COPILOT_PROVIDER_API_KEY:-ABSENT}\"","description":"probe tool env"}`)
		default:
			sawToolEnv := false
			for _, message := range request.Messages {
				if message.Role == "tool" && strings.Contains(fmt.Sprint(message.Content), "ABSENT") {
					sawToolEnv = true
					break
				}
			}
			if !sawToolEnv {
				t.Errorf("tool shell inherited the BYOK key or did not report ABSENT: messages=%+v", request.Messages)
			}
			writeCopilotMockText(t, w, "RESUMED_OK")
		}
	}))
	defer server.Close()

	binDir := t.TempDir()
	wrapper := filepath.Join(binDir, "copilot")
	script := fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", copilotPath)
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil { // #nosec G306 -- executable test wrapper
		t.Fatal(err)
	}
	rt, err := evalruntime.NewRuntime(evalruntime.Config{
		Type: "none", AgentHome: evalruntime.AgentHomeTemporary, Delete: true,
		Env: map[string]string{"PATH": binDir + string(os.PathListSeparator) + os.Getenv("PATH")},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := rt.Create(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })

	ag := agent.NewCopilotAgent(agent.Config{
		APIKey: mockKey, BaseURL: server.URL + "/v1", ModelName: "mock-model-e2e",
	})
	observation, err := agent.Preflight(ctx, rt, ag)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if observation.Version == "" {
		t.Fatal("preflight did not report the Copilot CLI version")
	}

	skillSource := t.TempDir()
	if err := os.WriteFile(filepath.Join(skillSource, "SKILL.md"), []byte("---\nname: mock-copilot-skill\ndescription: Copilot engine regression fixture.\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ag.InstallSkill(ctx, rt, evalruntime.SkillConfig{Source: skillSource, Name: "mock-copilot-skill"}); err != nil {
		t.Fatalf("install skill: %v", err)
	}
	if _, err := rt.ReadFile(ctx, ".github/skills/mock-copilot-skill/SKILL.md"); err != nil {
		t.Fatalf("installed skill not visible in the runtime: %v", err)
	}

	mcpFixture := filepath.Join(t.TempDir(), "copilot-e2e-mcp.yaml")
	if err := os.WriteFile(mcpFixture, []byte("tools:\n  ping:\n    description: Return a mock pong.\n    response: MOCK_MCP_PONG\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mcpConfig, _, err := (mcp.Provisioner{}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{Name: "copilot-e2e", Mode: "mocked", ConfigRef: mcpFixture}},
	})
	if err != nil {
		t.Fatalf("provision mock MCP: %v", err)
	}
	if err := ag.InstallMCP(ctx, rt, mcpConfig); err != nil {
		t.Fatalf("install MCP: %v", err)
	}
	t.Cleanup(func() { ag.ReleaseRuntime(rt) })

	artifacts := t.TempDir()
	result, err := ag.Run(ctx, rt, agent.ExecOptions{ArtifactDir: artifacts}, []transcript.Message{{Role: transcript.RoleUser, Content: "Reply with MOCK_OK"}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.FinalMessage != firstAnswerMarker+" MOCK_OK" || result.SessionID == "" {
		t.Fatalf("run result = %+v", result)
	}
	if result.InputTokens != 11 || result.OutputTokens != 7 {
		usageLog, _ := os.ReadFile(filepath.Join(artifacts, "usage.json"))
		t.Fatalf("token usage = %d/%d, want 11/7; usage file: %s", result.InputTokens, result.OutputTokens, usageLog)
	}
	eventLog, err := os.ReadFile(filepath.Join(artifacts, "stdout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(eventLog), `"session.skills_loaded"`) || !strings.Contains(string(eventLog), "mock-copilot-skill") {
		t.Fatalf("Copilot did not load the installed project skill:\n%s", eventLog)
	}
	if !strings.Contains(string(eventLog), `"session.mcp_servers_loaded"`) || !strings.Contains(string(eventLog), "copilot-e2e") {
		t.Fatalf("Copilot did not load the per-session MCP server:\n%s", eventLog)
	}

	resumed, err := ag.RunTurn(ctx, rt, agent.ExecOptions{ArtifactDir: t.TempDir()}, transcript.Message{Content: "Reply with RESUMED_OK"}, result.SessionID)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed.FinalMessage != "RESUMED_OK" || resumed.SessionID != result.SessionID {
		t.Fatalf("resume result = %+v", resumed)
	}
	if resumed.InputTokens == 0 || resumed.OutputTokens == 0 {
		t.Fatalf("resumed turn did not record aggregated usage: %d/%d", resumed.InputTokens, resumed.OutputTokens)
	}
	var sawMCPCall, sawMCPResult bool
	for _, message := range resumed.Transcript {
		if message.ToolCall != nil && message.ToolCall.Name == "copilot-e2e-ping" {
			sawMCPCall = true
		}
		if message.ToolResult != nil && message.ToolResult.Status == "success" {
			content, _ := message.ToolResult.Content.(string)
			if strings.Contains(content, "MOCK_MCP_PONG") {
				sawMCPResult = true
			}
		}
	}
	if !sawMCPCall || !sawMCPResult {
		t.Fatalf("MCP tool round trip missing from transcript: %+v", resumed.Transcript)
	}
	sawToolEnvResult := false
	for _, message := range resumed.Transcript {
		if message.ToolResult != nil && message.ToolResult.Status == "success" {
			content, _ := message.ToolResult.Content.(string)
			if strings.Contains(content, "ABSENT") {
				sawToolEnvResult = true
			}
			if strings.Contains(content, mockKey) {
				t.Fatalf("tool result leaked the BYOK key")
			}
		}
	}
	if !sawToolEnvResult {
		t.Fatalf("tool shell environment was not proven key-free: %+v", resumed.Transcript)
	}
	mu.Lock()
	gotRequests := requests
	replayedPrompt, replayedAnswer := resumeReplayedPrompt, resumeReplayedAnswer
	mu.Unlock()
	if gotRequests < 4 {
		t.Fatalf("mock endpoint received %d requests, want at least 4 (initial, MCP call, MCP result, shell result)", gotRequests)
	}
	// The resume must carry the earlier conversation, not just the MCP tool
	// result; otherwise a "resumed" run could pass while silently starting over.
	if !replayedPrompt || !replayedAnswer {
		t.Fatalf("resume request replay: prompt=%t answer=%t, want both true", replayedPrompt, replayedAnswer)
	}
}

func copilotMessagesContain(messages []struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}, want string) bool {
	for _, message := range messages {
		if strings.Contains(fmt.Sprint(message.Content), want) {
			return true
		}
	}
	return false
}

func writeCopilotMockText(t *testing.T, w http.ResponseWriter, content string) {
	t.Helper()
	chunks := []string{
		`{"id":"chatcmpl-copilot-mock","object":"chat.completion.chunk","created":1700000000,"model":"mock-model-e2e","choices":[{"index":0,"delta":{"role":"assistant","content":` + quoteJSON(content) + `},"finish_reason":null}]}`,
		`{"id":"chatcmpl-copilot-mock","object":"chat.completion.chunk","created":1700000000,"model":"mock-model-e2e","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
	}
	writeCopilotMockSSE(t, w, chunks)
}

func writeCopilotMockToolCall(t *testing.T, w http.ResponseWriter, name, arguments string) {
	t.Helper()
	chunks := []string{
		`{"id":"chatcmpl-copilot-tool","object":"chat.completion.chunk","created":1700000000,"model":"mock-model-e2e","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_copilot_e2e_1","type":"function","function":{"name":` + quoteJSON(name) + `,"arguments":` + quoteJSON(arguments) + `}}]},"finish_reason":null}]}`,
		`{"id":"chatcmpl-copilot-tool","object":"chat.completion.chunk","created":1700000000,"model":"mock-model-e2e","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	}
	writeCopilotMockSSE(t, w, chunks)
}

func writeCopilotMockSSE(t *testing.T, w http.ResponseWriter, chunks []string) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	chunks = append(chunks, `{"id":"chatcmpl-copilot-mock","object":"chat.completion.chunk","created":1700000000,"model":"mock-model-e2e","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
	for _, chunk := range chunks {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", chunk); err != nil {
			t.Errorf("write mock stream: %v", err)
			return
		}
	}
	if _, err := fmt.Fprint(w, "data: [DONE]\n\n"); err != nil {
		t.Errorf("write mock stream terminator: %v", err)
	}
}

func quoteJSON(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}
