package evaluator

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/internal/tokenusage"
	"github.com/alibaba/skill-up/internal/usersimulator"
	"github.com/alibaba/skill-up/pkg/transcript"
)

func TestUsageEntryFromSessionRetainsReportedAndAppliedIdentity(t *testing.T) {
	t.Parallel()

	observed := usageEntryFromSession(tokenusage.RoleEvaluatedAgent, ConfigurationWithSkill, "", "", &agent.SessionResult{
		AppliedProvider: "anthropic",
		AppliedModel:    "applied-model",
		Model:           "observed-model",
	})
	if observed.Provider != "anthropic" || observed.Model != "observed-model" || observed.Configuration != ConfigurationWithSkill {
		t.Fatalf("observed identity = %#v", observed)
	}

	applied := usageEntryFromSession(tokenusage.RoleJudge, ConfigurationWithoutSkill, "semantic", "agent_judge", &agent.SessionResult{
		AppliedModel: "judge-model",
	})
	if applied.Provider != "" || applied.Model != "judge-model" || applied.JudgeID != "semantic" || applied.JudgeType != "agent_judge" {
		t.Fatalf("applied identity = %#v", applied)
	}

	unknown := usageEntryFromSession(tokenusage.RoleUserSimulator, ConfigurationWithSkill, "", "", nil)
	if unknown.Provider != "" || unknown.Model != "" || unknown.Counts.Known() {
		t.Fatalf("missing session must stay unknown: %#v", unknown)
	}
}

func TestExecuteCaseTokenUsageSplitsAgentAndEachJudge(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	ag := &mockAgent{
		name: "test",
		runFunc: func(_ context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ []transcript.Message) (*agent.SessionResult, error) {
			if calls.Add(1) == 1 {
				return &agent.SessionResult{
					FinalMessage:    "agent answer",
					AppliedProvider: "anthropic",
					AppliedModel:    "claude-applied",
					Model:           "claude-observed",
					Usage: &tokenusage.Counts{
						InputTokens:      tokenusage.Ptr(100),
						OutputTokens:     tokenusage.Ptr(20),
						CacheReadTokens:  tokenusage.Ptr(50),
						CacheWriteTokens: tokenusage.Ptr(5),
					},
				}, nil
			}
			return &agent.SessionResult{
				FinalMessage:    `{"results":[{"criterion_id":"criterion-1","passed":true,"evidence":["ok"],"failures":[]}]}`,
				AppliedProvider: "openai",
				AppliedModel:    "gpt-applied",
				Model:           "gpt-observed",
				Usage: &tokenusage.Counts{
					InputTokens:     tokenusage.Ptr(30),
					OutputTokens:    tokenusage.Ptr(4),
					CacheReadTokens: tokenusage.Ptr(10),
				},
			}, nil
		},
	}
	members := []config.JudgeConfig{
		{ID: "functional", Type: "rule_based"},
		{ID: "semantic", Type: "agent_judge", Model: "test", Criteria: []string{"quality"}},
	}
	e := newTestEvaluator(EvalOptions{Agent: ag, EvalCfg: &config.EvalConfig{Judges: &members}})

	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "roles", Input: config.Input{Prompt: "hello"},
	}, ConfigurationWithSkill, &mockRuntime{workspace: t.TempDir()}, nil)
	if result.Error != nil || result.TokenUsage == nil {
		t.Fatalf("result = %+v", result)
	}
	if len(result.TokenUsage.EvaluatedAgent) != 1 {
		t.Fatalf("agent entries = %#v", result.TokenUsage.EvaluatedAgent)
	}
	agentEntry := result.TokenUsage.EvaluatedAgent[0]
	if agentEntry.Configuration != ConfigurationWithSkill || agentEntry.Provider != "anthropic" || agentEntry.Model != "claude-observed" {
		t.Fatalf("agent identity = %#v", agentEntry)
	}
	if agentEntry.InputTokens == nil || *agentEntry.InputTokens != 100 ||
		agentEntry.OutputTokens == nil || *agentEntry.OutputTokens != 20 ||
		agentEntry.CacheReadTokens == nil || *agentEntry.CacheReadTokens != 50 ||
		agentEntry.CacheWriteTokens == nil || *agentEntry.CacheWriteTokens != 5 {
		t.Fatalf("agent counts = %#v", agentEntry.Counts)
	}
	if len(result.TokenUsage.Judges) != 2 {
		t.Fatalf("judge entries = %#v", result.TokenUsage.Judges)
	}
	byID := map[string]tokenusage.Entry{}
	for _, entry := range result.TokenUsage.Judges {
		byID[entry.JudgeID] = entry
	}
	functional := byID["functional"]
	if functional.JudgeType != "rule_based" || functional.Counts.Known() {
		t.Fatalf("deterministic judge usage must be unknown, got %#v", functional)
	}
	semantic := byID["semantic"]
	if semantic.JudgeType != "agent_judge" || semantic.Provider != "openai" || semantic.Model != "gpt-observed" {
		t.Fatalf("semantic judge identity = %#v", semantic)
	}
	if semantic.InputTokens == nil || *semantic.InputTokens != 30 ||
		semantic.OutputTokens == nil || *semantic.OutputTokens != 4 ||
		semantic.CacheReadTokens == nil || *semantic.CacheReadTokens != 10 ||
		semantic.CacheWriteTokens != nil {
		t.Fatalf("semantic judge counts = %#v", semantic.Counts)
	}
}

func TestExecuteCaseRetryAccumulatesAgentAndJudgeUsage(t *testing.T) {
	var calls atomic.Int32
	ag := &mockAgent{
		name: "test",
		runFunc: func(_ context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ []transcript.Message) (*agent.SessionResult, error) {
			switch calls.Add(1) {
			case 1:
				return &agent.SessionResult{
					FinalMessage:    "attempt one",
					AppliedProvider: "anthropic",
					Model:           "claude",
					Usage: &tokenusage.Counts{
						InputTokens:     tokenusage.Ptr(100),
						OutputTokens:    tokenusage.Ptr(10),
						CacheReadTokens: tokenusage.Ptr(40),
					},
				}, nil
			case 2:
				return &agent.SessionResult{
					AppliedProvider: "openai",
					Model:           "gpt-judge",
					Usage: &tokenusage.Counts{
						InputTokens:     tokenusage.Ptr(20),
						OutputTokens:    tokenusage.Ptr(2),
						CacheReadTokens: tokenusage.Ptr(5),
					},
				}, errors.New("judge transient failure")
			case 3:
				return &agent.SessionResult{
					FinalMessage:    "attempt two",
					AppliedProvider: "anthropic",
					Model:           "claude",
					Usage: &tokenusage.Counts{
						InputTokens:     tokenusage.Ptr(50),
						OutputTokens:    tokenusage.Ptr(5),
						CacheReadTokens: tokenusage.Ptr(20),
					},
				}, nil
			default:
				return &agent.SessionResult{
					FinalMessage:    `{"results":[{"criterion_id":"criterion-1","passed":true,"evidence":["ok"],"failures":[]}]}`,
					AppliedProvider: "openai",
					Model:           "gpt-judge",
					Usage: &tokenusage.Counts{
						InputTokens:     tokenusage.Ptr(30),
						OutputTokens:    tokenusage.Ptr(3),
						CacheReadTokens: tokenusage.Ptr(8),
					},
				}, nil
			}
		},
	}
	e := newTestEvaluator(EvalOptions{
		Agent: ag,
		EvalCfg: &config.EvalConfig{
			Cases: config.CasesConfig{
				RetryPolicy: config.RetryPolicy{MaxRetries: 1, RetryOn: []string{"error"}},
			},
			Judge: config.JudgeConfig{Type: "agent_judge", Model: "test", Criteria: []string{"quality"}},
		},
	})

	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "retry-usage", Input: config.Input{Prompt: "hello"},
	}, ConfigurationWithSkill, &mockRuntime{workspace: t.TempDir()}, nil)
	if result.Status != judge.StatusPass || result.Error != nil {
		t.Fatalf("status=%s error=%v", result.Status, result.Error)
	}
	if result.TokenUsage == nil || len(result.TokenUsage.EvaluatedAgent) != 1 || len(result.TokenUsage.Judges) != 1 {
		t.Fatalf("token usage = %#v", result.TokenUsage)
	}
	agentEntry := result.TokenUsage.EvaluatedAgent[0]
	if agentEntry.InputTokens == nil || *agentEntry.InputTokens != 150 ||
		agentEntry.OutputTokens == nil || *agentEntry.OutputTokens != 15 ||
		agentEntry.CacheReadTokens == nil || *agentEntry.CacheReadTokens != 60 {
		t.Fatalf("agent retry usage = %#v", agentEntry.Counts)
	}
	judgeEntry := result.TokenUsage.Judges[0]
	if judgeEntry.JudgeType != "agent_judge" || judgeEntry.Provider != "openai" || judgeEntry.Model != "gpt-judge" {
		t.Fatalf("judge entry identity = %#v", judgeEntry)
	}
	if judgeEntry.InputTokens == nil || *judgeEntry.InputTokens != 50 ||
		judgeEntry.OutputTokens == nil || *judgeEntry.OutputTokens != 5 ||
		judgeEntry.CacheReadTokens == nil || *judgeEntry.CacheReadTokens != 13 {
		t.Fatalf("judge retry usage = %#v", judgeEntry.Counts)
	}
}

func TestExecuteCaseRetryKeepsUnreportedCountersUnknown(t *testing.T) {
	var calls atomic.Int32
	ag := &mockAgent{
		name: "test",
		runFunc: func(_ context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ []transcript.Message) (*agent.SessionResult, error) {
			switch calls.Add(1) {
			case 1:
				return &agent.SessionResult{
					FinalMessage:    "attempt one",
					AppliedProvider: "anthropic",
					Model:           "claude",
					Usage:           &tokenusage.Counts{InputTokens: tokenusage.Ptr(100)},
				}, nil
			case 2:
				return &agent.SessionResult{
					AppliedProvider: "openai",
					Model:           "gpt-judge",
				}, errors.New("judge transient failure")
			case 3:
				return &agent.SessionResult{
					FinalMessage:    "attempt two",
					AppliedProvider: "anthropic",
					Model:           "claude",
					Usage: &tokenusage.Counts{
						InputTokens:  tokenusage.Ptr(50),
						OutputTokens: tokenusage.Ptr(5),
					},
				}, nil
			default:
				return &agent.SessionResult{
					FinalMessage:    `{"results":[{"criterion_id":"criterion-1","passed":true,"evidence":["ok"],"failures":[]}]}`,
					AppliedProvider: "openai",
					Model:           "gpt-judge",
					Usage: &tokenusage.Counts{
						InputTokens:  tokenusage.Ptr(20),
						OutputTokens: tokenusage.Ptr(2),
					},
				}, nil
			}
		},
	}
	e := newTestEvaluator(EvalOptions{
		Agent: ag,
		EvalCfg: &config.EvalConfig{
			Cases: config.CasesConfig{
				RetryPolicy: config.RetryPolicy{MaxRetries: 1, RetryOn: []string{"error"}},
			},
			Judge: config.JudgeConfig{Type: "agent_judge", Model: "test", Criteria: []string{"quality"}},
		},
	})

	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "retry-partial", Input: config.Input{Prompt: "hello"},
	}, ConfigurationWithSkill, &mockRuntime{workspace: t.TempDir()}, nil)
	if result.Status != judge.StatusPass || result.Error != nil {
		t.Fatalf("status=%s error=%v", result.Status, result.Error)
	}
	agentEntry := result.TokenUsage.EvaluatedAgent[0]
	if agentEntry.InputTokens == nil || *agentEntry.InputTokens != 150 ||
		agentEntry.OutputTokens == nil || *agentEntry.OutputTokens != 5 ||
		agentEntry.CacheReadTokens != nil || !agentEntry.Partial {
		t.Fatalf("partial retry agent usage = %#v", agentEntry.Counts)
	}
	judgeEntry := result.TokenUsage.Judges[0]
	if judgeEntry.InputTokens == nil || *judgeEntry.InputTokens != 20 ||
		judgeEntry.OutputTokens == nil || *judgeEntry.OutputTokens != 2 ||
		!judgeEntry.Partial {
		t.Fatalf("partial retry judge usage = %#v", judgeEntry.Counts)
	}
}

func TestExecuteCaseAccumulatesUserSimulatorAndAgentUsageAcrossTurns(t *testing.T) {
	t.Parallel()

	ag := &mockResumerAgent{
		mockAgent: mockAgent{name: "simulated"},
		runTurnFunc: func(_ context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ transcript.Message, _ string) (*agent.SessionResult, error) {
			return &agent.SessionResult{
				FinalMessage:    "ack",
				SessionID:       "session-1",
				AppliedProvider: "anthropic",
				Model:           "claude",
				Usage: &tokenusage.Counts{
					InputTokens:     tokenusage.Ptr(10),
					OutputTokens:    tokenusage.Ptr(5),
					CacheReadTokens: tokenusage.Ptr(2),
				},
			}, nil
		},
	}
	simulator := &scriptedSimulator{
		decisions: []usersimulator.Decision{
			{Action: "reply", Message: "follow up"},
			{Action: "stop", Reason: "done"},
		},
		usage: []*tokenusage.Entry{
			{
				Role:     tokenusage.RoleUserSimulator,
				Provider: "openai",
				Model:    "sim-model",
				Counts:   tokenusage.Counts{InputTokens: tokenusage.Ptr(6), OutputTokens: tokenusage.Ptr(3), CacheReadTokens: tokenusage.Ptr(1)},
			},
			{
				Role:     tokenusage.RoleUserSimulator,
				Provider: "openai",
				Model:    "sim-model",
				Counts:   tokenusage.Counts{InputTokens: tokenusage.Ptr(4), OutputTokens: tokenusage.Ptr(2)},
			},
		},
	}
	e := newTestEvaluator(EvalOptions{
		Agent:     ag,
		Simulator: simulator,
		EvalCfg: &config.EvalConfig{
			Engine: config.EngineConfig{Name: "codex"},
			Cases:  config.CasesConfig{Defaults: config.CaseDefaults{MaxTurns: 3}},
		},
	})
	caseCfg := &config.CaseConfig{
		ID:            "simulated-usage",
		Input:         config.Input{Prompt: "start"},
		UserSimulator: &config.UserSimulatorScenario{Scenario: "follow up"},
	}

	result := e.executeCase(context.Background(), caseCfg, ConfigurationWithSkill, &mockRuntime{workspace: t.TempDir()}, nil)
	if result.Error != nil || result.TokenUsage == nil {
		t.Fatalf("result = %+v", result)
	}
	if len(result.TokenUsage.EvaluatedAgent) != 1 || len(result.TokenUsage.UserSimulator) != 1 {
		t.Fatalf("token usage = %#v", result.TokenUsage)
	}
	agentEntry := result.TokenUsage.EvaluatedAgent[0]
	if agentEntry.InputTokens == nil || *agentEntry.InputTokens != 20 ||
		agentEntry.OutputTokens == nil || *agentEntry.OutputTokens != 10 ||
		agentEntry.CacheReadTokens == nil || *agentEntry.CacheReadTokens != 4 {
		t.Fatalf("agent usage = %#v", agentEntry.Counts)
	}
	simEntry := result.TokenUsage.UserSimulator[0]
	if simEntry.Provider != "openai" || simEntry.Model != "sim-model" {
		t.Fatalf("simulator identity = %#v", simEntry)
	}
	if simEntry.InputTokens == nil || *simEntry.InputTokens != 10 ||
		simEntry.OutputTokens == nil || *simEntry.OutputTokens != 5 ||
		simEntry.CacheReadTokens == nil || *simEntry.CacheReadTokens != 1 {
		t.Fatalf("simulator usage = %#v", simEntry.Counts)
	}
}

type errorUsageSimulator struct {
	entry *tokenusage.Entry
}

func (s errorUsageSimulator) Next(context.Context, string, string, []usersimulator.Exchange, usersimulator.ResponsePolicy) (usersimulator.Decision, *tokenusage.Entry, error) {
	return usersimulator.Decision{}, s.entry, errors.New("simulator failed")
}

func TestExecuteCasePreservesUserSimulatorUsageOnFailure(t *testing.T) {
	t.Parallel()

	ag := &mockResumerAgent{
		mockAgent: mockAgent{name: "simulated"},
		runTurnFunc: func(_ context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ transcript.Message, _ string) (*agent.SessionResult, error) {
			return &agent.SessionResult{
				FinalMessage:    "ack",
				SessionID:       "session-1",
				AppliedProvider: "anthropic",
				Model:           "claude",
				Usage:           &tokenusage.Counts{InputTokens: tokenusage.Ptr(10), OutputTokens: tokenusage.Ptr(2)},
			}, nil
		},
	}
	simUsage := &tokenusage.Entry{
		Role:     tokenusage.RoleUserSimulator,
		Provider: "openai",
		Model:    "sim-model",
		Counts:   tokenusage.Counts{InputTokens: tokenusage.Ptr(7), OutputTokens: tokenusage.Ptr(1)},
	}
	e := newTestEvaluator(EvalOptions{
		Agent:     ag,
		Simulator: errorUsageSimulator{entry: simUsage},
		EvalCfg: &config.EvalConfig{
			Engine: config.EngineConfig{Name: "codex"},
			Cases:  config.CasesConfig{Defaults: config.CaseDefaults{MaxTurns: 3}},
		},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID:            "simulated-failure",
		Input:         config.Input{Prompt: "start"},
		UserSimulator: &config.UserSimulatorScenario{Scenario: "follow up"},
	}, ConfigurationWithSkill, &mockRuntime{workspace: t.TempDir()}, nil)
	if result.Error == nil || result.TokenUsage == nil {
		t.Fatalf("result = %+v", result)
	}
	if len(result.TokenUsage.UserSimulator) != 1 {
		t.Fatalf("simulator entries = %#v", result.TokenUsage.UserSimulator)
	}
	entry := result.TokenUsage.UserSimulator[0]
	if entry.Provider != "openai" || entry.Model != "sim-model" ||
		entry.InputTokens == nil || *entry.InputTokens != 7 ||
		entry.OutputTokens == nil || *entry.OutputTokens != 1 {
		t.Fatalf("failed simulator usage = %#v", entry)
	}
	if len(result.TokenUsage.EvaluatedAgent) != 1 || result.TokenUsage.EvaluatedAgent[0].InputTokens == nil ||
		*result.TokenUsage.EvaluatedAgent[0].InputTokens != 10 {
		t.Fatalf("agent usage = %#v", result.TokenUsage.EvaluatedAgent)
	}
}
