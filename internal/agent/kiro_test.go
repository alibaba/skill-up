package agent

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/platform"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

const kiroFinished = `{"type":"runFinished","data":{"sessionId":"s1","status":"success","stopReason":"end_turn","finalText":"kiro answer","finalTextTruncated":false}}`

func TestKiroModelSelection(t *testing.T) {
	t.Setenv("ZCODE_MODEL", "unrelated-model")
	for _, name := range []string{agentkind.Kiro, agentkind.KiroCLIAlias} {
		for _, tc := range []struct{ yamlModel, cliModel, want string }{
			{"other", "auto", "auto"},
			{"auto", "", "auto"},
			{"", "", ""},
			{"custom", "", "custom"},
			{"auto", "custom", "custom"},
		} {
			var engine config.EngineConfig
			if err := yaml.Unmarshal([]byte("name: "+name+"\nmodel:\n  provider: zcode\n  name: "+tc.yamlModel+"\n"), &engine); err != nil {
				t.Fatal(err)
			}
			cfg := credential.ResolveRunnerConfig(engine, nil, credential.CLIOverrides{Model: tc.cliModel})
			ag, err := DetectAgentWithResolvedConfig(ResolveAdapterConfig(cfg, nil))
			if err != nil {
				t.Fatal(err)
			}
			k, ok := ag.(*KiroAgent)
			if !ok {
				t.Fatalf("unexpected adapter %T", ag)
			}
			cmd := k.chatCommand("")
			if tc.want == "" && strings.Contains(cmd, "--model ") {
				t.Errorf("%s: expected runtime default, got %s", name, cmd)
			}
			if tc.want != "" && !strings.Contains(cmd, "--model '"+tc.want+"'") {
				t.Errorf("%s YAML=%q CLI=%q: got %s", name, tc.yamlModel, tc.cliModel, cmd)
			}
		}
	}
}

func TestKiroWrapperCannotReachBuiltin(t *testing.T) {
	t.Parallel()
	for _, name := range []string{agentkind.Kiro, agentkind.KiroCLIAlias} {
		engine := config.EngineConfig{Name: name, Custom: &config.CustomEngineConfig{Transport: "local", Local: &config.CustomLocalConfig{Command: "wrapper"}}}
		runner := credential.ResolveRunnerConfig(engine, nil, credential.CLIOverrides{})
		if _, err := DetectAgentWithResolvedConfig(ResolveAdapterConfig(runner, nil)); err == nil || !strings.Contains(err.Error(), "rename") {
			t.Errorf("%s: got %v, want rename instructions", name, err)
		}
	}
}

func TestKiroConfiguration(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"kiro", "kiro-cli"} {
		if !agentkind.IsBuiltin(name) || agentkind.SupportsVersion(name) {
			t.Fatalf("unexpected capabilities for %s", name)
		}
		cfg := credential.ResolveRunnerConfig(config.EngineConfig{Name: name}, nil, credential.CLIOverrides{Model: "openai/example", APIKey: "unused"})
		params := ResolveAdapterConfig(cfg, nil)
		if !strings.Contains(strings.Join(params.Warnings, " "), "KIRO_API_KEY") {
			t.Fatal("missing native authentication warning")
		}
		ag, err := DetectAgentWithResolvedConfig(params)
		if err != nil {
			t.Fatal(err)
		}
		k, ok := ag.(*KiroAgent)
		if !ok || k.SkillPath() != ".kiro/skills" || k.Cfg.CheckCmd != "command -v kiro-cli" || k.Cfg.VersionCmd != "kiro-cli --version" {
			t.Fatalf("unexpected adapter for %s", name)
		}
		if k.Cfg.ModelName != "openai/example" || k.Cfg.APIKey != "" || k.Cfg.ModelProvider != "" || k.Cfg.Protocol != "kiro" {
			t.Fatalf("unexpected model connection for %s", name)
		}
	}
}

func TestKiroRun(t *testing.T) {
	t.Parallel()
	const events = `{"type":"runStarted","data":{"sessionId":"s1"}}
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"progress"}}}}
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call","toolCallId":"t1","title":"read","rawInput":{"path":"file"}}}}
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed","rawOutput":{"text":"ok"}}}}
`
	rt := &qwenTestRuntime{workspace: t.TempDir(), execResult: runtime.ExecResult{Stdout: events + kiroFinished}}
	k := NewKiroAgent(Config{ModelName: "a'b"})
	msg := transcript.Message{Role: transcript.RoleUser, Content: "--help 'quoted'"}
	opts := ExecOptions{ArtifactDir: t.TempDir()}
	r, err := k.Run(context.Background(), rt, opts, []transcript.Message{msg})
	if err != nil {
		t.Fatal(err)
	}
	if r.Turns != 1 {
		t.Fatalf("turns = %d, want 1", r.Turns)
	}
	if r.FinalMessage != "kiro answer" || r.SessionID != "s1" || len(r.Transcript) != 4 || r.Transcript[3].Content != "kiro answer" {
		t.Fatalf("result: %+v", r)
	}
	call, result := r.Transcript[1].ToolCall, r.Transcript[2].ToolResult
	if call == nil || result == nil || call.ID != "t1" || call.Arguments["path"] != "file" || result.CallID != call.ID || result.Status != toolStatusSuccess {
		t.Fatalf("transcript: %+v", r.Transcript)
	}
	if rt.lastCommand != "kiro-cli chat --no-interactive --output-format stream-json --model "+shellQuote("a'b")+" -- "+shellQuote(msg.Content) {
		t.Fatal(rt.lastCommand)
	}
}

func TestKiroResume(t *testing.T) {
	t.Parallel()
	rt := &qwenTestRuntime{workspace: t.TempDir(), execResult: runtime.ExecResult{Stdout: kiroFinished}}
	k := NewKiroAgent(Config{})
	_, err := k.RunTurn(context.Background(), rt, ExecOptions{ArtifactDir: t.TempDir()}, transcript.Message{Content: "continue"}, "s1")
	if err != nil || !strings.Contains(rt.lastCommand, "--resume-id 's1'") {
		t.Fatalf("resume: %s, %v", rt.lastCommand, err)
	}
}

func TestKiroFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stdout, session string
		exit                  int
		want                  string
	}{
		{"missing terminal", `{"type":"runStarted"}`, "", 0, "without runFinished"},
		{"invalid JSON", "{", "", 0, "invalid kiro event"},
		{"error", `{"type":"runError","data":{"message":"unavailable"}}`, "", 0, "unavailable"},
		{"failed", `{"type":"runFinished","data":{"status":"failed","finalText":"partial"}}`, "", 0, "status"},
		{"empty", `{"type":"runFinished","data":{"status":"success","finalText":" "}}`, "", 0, "empty final text"},
		{"truncated", `{"type":"runFinished","data":{"status":"success","finalText":"partial","finalTextTruncated":true}}`, "", 0, "truncated final text"},
		{"changed session", `{"type":"runStarted","data":{"sessionId":"s2"}}` + "\n" + kiroFinished, "", 0, "session changed"},
		{"wrong session", kiroFinished, "other", 0, "did not resume"},
		{"process failed", kiroFinished, "", 3, "exited with code 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := &qwenTestRuntime{workspace: t.TempDir(), execResult: runtime.ExecResult{Stdout: tc.stdout, ExitCode: tc.exit}}
			r, err := NewKiroAgent(Config{}).RunTurn(context.Background(), rt, ExecOptions{ArtifactDir: t.TempDir()}, transcript.Message{Content: "hi"}, tc.session)
			if err == nil || !strings.Contains(err.Error(), tc.want) || r.ExitCode == 0 || tc.exit != 0 && r.ExitCode != tc.exit {
				t.Fatalf("result=%+v err=%v", r, err)
			}
		})
	}
}

func TestKiroWorkspace(t *testing.T) {
	if goruntime.GOOS == platform.GOOSWindows {
		t.Skip("POSIX CLI fixture")
	}
	t.Setenv(envPromptInlineMaxBytes, "1")
	ctx := context.Background()
	rt := &runtime.NoneRuntime{}
	if err := rt.Create(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()
	bin := t.TempDir()
	script := `#!/bin/sh
set -eu
test "$*" = "chat --no-interactive --output-format stream-json"
test "$(cat)" = "long prompt"
test -f .kiro/skills/sample/SKILL.md
echo '` + kiroFinished + `'
`
	launcher := filepath.Join(bin, "kiro-cli")
	if err := os.WriteFile(launcher, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(launcher, 0o700); err != nil { // #nosec G302 -- private test CLI must be executable
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("---\nname: sample\ndescription: fixture\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := NewKiroAgent(Config{})
	if err := k.InstallSkill(ctx, rt, runtime.SkillConfig{Source: src, Name: "sample"}); err != nil {
		t.Fatal(err)
	}
	opts := ExecOptions{Cwd: rt.Workspace(), ArtifactDir: t.TempDir(), Env: map[string]string{"PATH": bin + ":/usr/bin:/bin"}}
	result, err := k.Run(ctx, rt, opts, []transcript.Message{{Role: transcript.RoleUser, Content: "long prompt"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.PromptDelivery.Mode != promptDeliveryModeFile {
		t.Fatal(result.PromptDelivery)
	}
	data, err := os.ReadFile(filepath.Join(opts.ArtifactDir, "stdout.jsonl"))
	if err != nil || strings.TrimSpace(string(data)) != kiroFinished {
		t.Fatalf("stdout artifact: %s, %v", data, err)
	}
}

func TestKiroToolUpdates(t *testing.T) {
	t.Parallel()
	const events = `{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call","toolCallId":"t1","title":"read"}}}
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call","toolCallId":"t2","title":"search"}}}
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","rawInput":{"path":"a"}}}}
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"failed","rawInput":{},"title":"Reading a","content":[{"type":"content"}]}}}
`
	r := &SessionResult{}
	if err := parseKiroEvents(events+kiroFinished, r); err != nil {
		t.Fatal(err)
	}
	first, second := r.Transcript[0].ToolCall, r.Transcript[1].ToolCall
	if first.Arguments["path"] != "a" || first.Name != "read" || second.Arguments != nil {
		t.Fatalf("tool calls: %+v %+v", first, second)
	}
	if got := r.Transcript[2].ToolResult; got.CallID != "t1" || got.Status != toolStatusError {
		t.Fatalf("tool result: %+v", got)
	}
}

func TestKiroScopedTrust(t *testing.T) {
	t.Parallel()
	const tools = "fs_read"
	params := ResolveAdapterConfig(credential.ResolvedAgentConfig{Engine: agentkind.Kiro, Kwargs: map[string]string{"trust_tools": tools}}, nil)
	ag, err := DetectAgentWithResolvedConfig(params)
	if err != nil {
		t.Fatal(err)
	}
	rt := &qwenTestRuntime{workspace: t.TempDir(), execResult: runtime.ExecResult{Stdout: kiroFinished}}
	_, err = ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: t.TempDir()}, []transcript.Message{{Role: transcript.RoleUser, Content: "hi"}})
	if err != nil || !strings.Contains(rt.lastCommand, "--trust-tools='fs_read'") {
		t.Fatalf("command %q: %v", rt.lastCommand, err)
	}
}

func TestKiroLegacyJudgeModel(t *testing.T) {
	t.Parallel()
	for _, name := range []string{agentkind.Kiro, agentkind.KiroCLIAlias} {
		runner := credential.ResolvedAgentConfig{Engine: name}
		cfg := config.JudgeConfig{Type: "agent_judge", Model: "example/org/model"}
		params := ResolveAdapterConfig(credential.ResolveJudgeConfig(cfg, runner, nil), nil)
		if params.AppliedModel != cfg.Model || params.ModelSplit {
			t.Errorf("%s judge model = %q, want %q", name, params.AppliedModel, cfg.Model)
		}
	}
}
