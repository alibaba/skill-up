package judge

import (
	"context"
	"testing"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

type kiroStreamRuntime struct {
	mockJudgeTestRuntime

	stream string
}

func (rt *kiroStreamRuntime) Exec(context.Context, string, runtime.ExecOptions) (runtime.ExecResult, error) {
	return runtime.ExecResult{Stdout: rt.stream}, nil
}

func TestKiroToolCalledByID(t *testing.T) {
	t.Parallel()
	// Reduced from https://github.com/harbor-framework/harbor/blob/v0.28.0/tests/unit/agents/installed/fixtures/kiro_cli/tool-run.jsonl
	const write = `{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call","toolCallId":"t1","title":"Write File","rawInput":{"path":"/app/hello.txt"}}}}
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"session_info_update","_meta":{"kiro":{"pendingInteraction":{"toolCallId":"t1","_meta":{"kiro":{"toolId":"fs_write"}}},"kind":"pending_interaction","toolCallId":"t1","_meta":{"kiro":{"toolId":"fs_write"}}}}}}}`
	const read = `{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call","toolCallId":"other_tooluse_t2","title":"Read File","_meta":{"kiro":{"toolId":"read_file"}}}}}`
	const noApproval = `{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call","toolCallId":"run_command_tooluse_Nxg7o1VsgbH9i3Rqh2QPkl","title":"Display contents of hello.txt"}}}`
	const end = `{"type":"runFinished","data":{"status":"success","finalText":"ok"}}`
	for _, tc := range []struct{ name, tool, events string }{
		{"pending approval", "fs_write", write},
		{"explicit ID overrides prefix", "read_file", read},
		{"no approval", "run_command", noApproval},
		{"approval update", "run_command", `[INFO] [KRS] <-- GenerateAssistantResponseCommand done totalEvents=5
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call","toolCallId":"t3","title":"Display contents of hello.txt"}}}
{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"session_info_update","_meta":{"kiro":{"kind":"pending_interaction","toolCallId":"t3","_meta":{"kiro":{"toolId":"run_command"}}}}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := &kiroStreamRuntime{stream: tc.events + "\n" + end}
			res, err := agent.NewKiroAgent(agent.Config{}).Run(t.Context(), rt, agent.ExecOptions{ArtifactDir: t.TempDir()}, []transcript.Message{{Role: transcript.RoleUser, Content: "test"}})
			assertNoError(t, err)
			j := NewRuleBasedJudge(config.JudgeConfig{Success: []config.Rule{{ToolCalled: &config.ToolCalledRule{Name: tc.tool}}}})
			r, err := j.Evaluate(t.Context(), Input{Transcript: res.Transcript})
			assertNoError(t, err)
			assertStatus(t, r, StatusPass)
		})
	}
}
