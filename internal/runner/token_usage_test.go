package runner

import (
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/evaluator"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/tokenusage"
)

func TestBuildReportInputAggregatesTokenUsageByRole(t *testing.T) {
	t.Parallel()

	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "test"}}
	grouped := map[string]*caseResults{
		"c1": {
			withSkill: &evaluator.EvalResult{
				CaseID: "c1", Status: judge.StatusPass, Configuration: "with_skill",
				SessionResult: &agent.SessionResult{InputTokens: 100, OutputTokens: 20},
				TokenUsage: &tokenusage.Report{
					EvaluatedAgent: []tokenusage.Entry{{
						Role: tokenusage.RoleEvaluatedAgent, Configuration: "with_skill",
						Provider: "anthropic", Model: "claude",
						Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(100), OutputTokens: tokenusage.Ptr(20)},
					}},
					Judges: []tokenusage.Entry{{
						Role: tokenusage.RoleJudge, Configuration: "with_skill",
						JudgeID: "semantic", JudgeType: "agent_judge", Provider: "openai", Model: "gpt-5",
						Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(20), OutputTokens: tokenusage.Ptr(2)},
					}},
					UserSimulator: []tokenusage.Entry{{
						Role: tokenusage.RoleUserSimulator, Configuration: "with_skill",
						Provider: "openai", Model: "sim",
						Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(10)},
					}},
				},
			},
			withoutSkill: &evaluator.EvalResult{
				CaseID: "c1", Status: judge.StatusPass, Configuration: "without_skill",
				SessionResult: &agent.SessionResult{InputTokens: 80, OutputTokens: 10},
				TokenUsage: &tokenusage.Report{
					EvaluatedAgent: []tokenusage.Entry{{
						Role: tokenusage.RoleEvaluatedAgent, Configuration: "without_skill",
						Provider: "anthropic", Model: "claude",
						Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(80), OutputTokens: tokenusage.Ptr(10)},
					}},
					Judges: []tokenusage.Entry{{
						Role: tokenusage.RoleJudge, Configuration: "without_skill",
						JudgeID: "semantic", JudgeType: "agent_judge", Provider: "openai", Model: "gpt-5",
						Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(15)},
					}},
					UserSimulator: []tokenusage.Entry{{
						Role: tokenusage.RoleUserSimulator, Configuration: "without_skill",
						Provider: "openai", Model: "sim",
						Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(5)},
					}},
				},
			},
		},
		"c2": {
			withSkill: &evaluator.EvalResult{
				CaseID: "c2", Status: judge.StatusPass, Configuration: "with_skill",
				SessionResult: &agent.SessionResult{InputTokens: 50, OutputTokens: 5},
				TokenUsage: &tokenusage.Report{
					EvaluatedAgent: []tokenusage.Entry{{
						Role: tokenusage.RoleEvaluatedAgent, Configuration: "with_skill",
						Provider: "anthropic", Model: "claude",
						Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(50), OutputTokens: tokenusage.Ptr(5)},
					}},
					Judges: []tokenusage.Entry{
						{
							Role: tokenusage.RoleJudge, Configuration: "with_skill",
							JudgeID: "functional", JudgeType: "rule_based",
						},
						{
							Role: tokenusage.RoleJudge, Configuration: "with_skill",
							JudgeID: "semantic", JudgeType: "agent_judge", Provider: "openai", Model: "gpt-5",
							Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(7), OutputTokens: tokenusage.Ptr(1)},
						},
					},
				},
			},
		},
	}

	input := buildReportInput("s", grouped, []string{"c1", "c2"}, time.Time{}, time.Time{}, evalCfg, credential.ResolvedAgentConfig{})
	if input.TotalTokens != 265 {
		t.Fatalf("legacy TotalTokens = %d, want 265", input.TotalTokens)
	}
	if input.TokenUsage == nil || len(input.CaseResults) != 3 || input.CaseResults[0].TokenUsage == nil {
		t.Fatalf("token usage missing: %#v", input.TokenUsage)
	}
	if len(input.TokenUsage.EvaluatedAgent) != 2 {
		t.Fatalf("agent entries = %#v", input.TokenUsage.EvaluatedAgent)
	}
	withAgent := findEntry(t, input.TokenUsage.EvaluatedAgent, func(e tokenusage.Entry) bool {
		return e.Configuration == "with_skill"
	})
	if withAgent.InputTokens == nil || *withAgent.InputTokens != 150 ||
		withAgent.OutputTokens == nil || *withAgent.OutputTokens != 25 {
		t.Fatalf("with_skill agent usage = %#v", withAgent.Counts)
	}
	if len(input.TokenUsage.Judges) != 3 {
		t.Fatalf("judge entries = %#v", input.TokenUsage.Judges)
	}
	semanticWith := findEntry(t, input.TokenUsage.Judges, func(e tokenusage.Entry) bool {
		return e.JudgeID == "semantic" && e.Configuration == "with_skill"
	})
	if semanticWith.InputTokens == nil || *semanticWith.InputTokens != 27 ||
		semanticWith.OutputTokens == nil || *semanticWith.OutputTokens != 3 {
		t.Fatalf("semantic with_skill usage = %#v", semanticWith.Counts)
	}
	functional := findEntry(t, input.TokenUsage.Judges, func(e tokenusage.Entry) bool {
		return e.JudgeID == "functional"
	})
	if functional.Counts.Known() {
		t.Fatalf("rule_based judge usage must stay unknown: %#v", functional)
	}
	if len(input.TokenUsage.UserSimulator) != 2 {
		t.Fatalf("simulator entries = %#v", input.TokenUsage.UserSimulator)
	}
}

func findEntry(t *testing.T, entries []tokenusage.Entry, match func(tokenusage.Entry) bool) tokenusage.Entry {
	t.Helper()
	for _, entry := range entries {
		if match(entry) {
			return entry
		}
	}
	t.Fatalf("no matching entry in %#v", entries)
	return tokenusage.Entry{}
}
