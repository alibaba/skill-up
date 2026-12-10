package evaluator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

func TestExecuteCase_QwenFinalMessageReachesAgentJudge(t *testing.T) {
	t.Parallel()

	const preTool = "Checking before lookup."
	const postTool = "Lookup complete."
	const toolPart = `{"functionCall":{"id":"tool1","name":"lookup"}}`
	const judgeResult = `{"results":[{"criterion_id":"criterion-1","passed":true,"evidence":["ok"],"failures":[]}]}`
	tests := []struct {
		name string
		tail string
		want string
	}{
		{"text_after_tool", `,{"text":"` + postTool + `"}`, postTool},
		{"terminal_tool_call", "", preTool},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			const sessionFile = "qwen-session.jsonl"
			line := `{"type":"assistant","message":{"parts":[{"text":"` + preTool + `"},` + toolPart + tt.tail + `]}}`
			rt := &mockRuntime{workspace: t.TempDir()}
			if err := os.WriteFile(filepath.Join(rt.workspace, sessionFile), []byte(line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			rt.execFunc = func(_ context.Context, _ string, opts runtime.ExecOptions) (runtime.ExecResult, error) {
				if opts.Env["SKILL_UP_SESSION_WS"] != "" {
					return runtime.ExecResult{Stdout: sessionFile}, nil
				}
				// Stub process execution; the real adapter loads the fixture.
				return runtime.ExecResult{}, nil
			}

			qwen := agent.NewQwenCodeAgent(agent.Config{})
			var judgePrompt string
			ag := &mockAgent{name: qwen.Name()}
			ag.runFunc = func(ctx context.Context, rt runtime.Runtime, opts agent.ExecOptions, messages []transcript.Message) (*agent.SessionResult, error) {
				if ag.runCall.Load() == 1 {
					return qwen.Run(ctx, rt, opts, messages)
				}
				if len(messages) != 1 {
					t.Fatalf("judge received %d messages, want one prompt", len(messages))
				}
				judgePrompt = messages[0].Content
				return &agent.SessionResult{FinalMessage: judgeResult}, nil
			}

			e := newTestEvaluator(EvalOptions{Agent: ag})
			caseCfg := &config.CaseConfig{
				ID:    "case-qwen-final",
				Input: config.Input{Prompt: "Look it up"},
				Judge: config.JudgeConfig{Type: "agent_judge", Criteria: []string{"Lookup handled"}},
			}
			result := e.executeCase(context.Background(), caseCfg, "with_skill", rt, nil)
			if result.Status != judge.StatusPass {
				t.Fatalf("status = %s, want PASS; err = %v", result.Status, result.Error)
			}
			const inlineHeading = "### Inline Material: final_message\n"
			wantMaterial := inlineHeading + "```\n" + tt.want + "\n```\n"
			if !strings.Contains(judgePrompt, wantMaterial) {
				t.Fatalf("judge prompt missing exact final-message material %q:\n%s", wantMaterial, judgePrompt)
			}
		})
	}
}
