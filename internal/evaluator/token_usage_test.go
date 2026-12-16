package evaluator

import (
	"context"
	"errors"
	"strconv"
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

const testOpenAIProvider = "openai"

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
	if unknown.Provider != "" || unknown.Model != "" || unknown.Known() {
		t.Fatalf("missing session must stay unknown: %#v", unknown)
	}
}

func TestUsageEntriesFromSessionSplitsUsageByModel(t *testing.T) {
	t.Parallel()

	session := &agent.SessionResult{
		AppliedProvider: "dashscope",
		AppliedModel:    "qwen3-max",
		Model:           "qwen3-max",
		Usage: &tokenusage.Counts{
			InputTokens:  tokenusage.Ptr(250),
			OutputTokens: tokenusage.Ptr(35),
			TotalTokens:  tokenusage.Ptr(285),
		},
		UsageByModel: []tokenusage.ModelUsage{
			{
				Model: "qwen3-coder-plus",
				Counts: tokenusage.Counts{
					InputTokens:  tokenusage.Ptr(100),
					OutputTokens: tokenusage.Ptr(10),
					TotalTokens:  tokenusage.Ptr(110),
				},
			},
			{
				Model: "qwen3-max",
				Counts: tokenusage.Counts{
					InputTokens:  tokenusage.Ptr(150),
					OutputTokens: tokenusage.Ptr(25),
					TotalTokens:  tokenusage.Ptr(175),
				},
			},
		},
	}
	entries := usageEntriesFromSession(tokenusage.RoleEvaluatedAgent, ConfigurationWithSkill, "", "", session)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v, want one per model", entries)
	}
	for i, want := range []struct {
		model string
		input int
		total int
	}{
		{model: "qwen3-coder-plus", input: 100, total: 110},
		{model: "qwen3-max", input: 150, total: 175},
	} {
		entry := entries[i]
		if entry.Role != tokenusage.RoleEvaluatedAgent || entry.Configuration != ConfigurationWithSkill ||
			entry.Provider != "dashscope" || entry.Model != want.model ||
			entry.InputTokens == nil || *entry.InputTokens != want.input ||
			entry.TotalTokens == nil || *entry.TotalTokens != want.total {
			t.Fatalf("entry[%d] = %#v, want model %q input %d total %d", i, entry, want.model, want.input, want.total)
		}
	}
}

func TestUsageEntriesFromSessionFallsBackToAppliedModelForSingleBucket(t *testing.T) {
	t.Parallel()

	session := &agent.SessionResult{
		AppliedModel: "qwen-applied",
		UsageByModel: []tokenusage.ModelUsage{{
			Counts: tokenusage.Counts{InputTokens: tokenusage.Ptr(40)},
		}},
	}
	entries := usageEntriesFromSession(tokenusage.RoleEvaluatedAgent, ConfigurationWithSkill, "", "", session)
	if len(entries) != 1 || entries[0].Model != "qwen-applied" || entries[0].InputTokens == nil || *entries[0].InputTokens != 40 {
		t.Fatalf("entries = %#v, want applied model fallback", entries)
	}
}

func TestExecuteCaseTokenUsageSplitsAgentAndEachJudge(t *testing.T) {
	t.Parallel()

	members := []config.JudgeConfig{
		{ID: "functional", Type: "rule_based"},
		{ID: "semantic", Type: "agent_judge", Model: "test", Criteria: []string{"quality"}},
	}
	e := newTestEvaluator(EvalOptions{Agent: splitTokenUsageAgent(), EvalCfg: &config.EvalConfig{Judges: &members}})

	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "roles", Input: config.Input{Prompt: "hello"},
	}, ConfigurationWithSkill, &mockRuntime{workspace: t.TempDir()}, nil)
	if result.Error != nil || result.TokenUsage == nil {
		t.Fatalf("result = %+v", result)
	}
	assertSplitRoleUsage(t, result.TokenUsage)
}

func splitTokenUsageAgent() *mockAgent {
	var calls atomic.Int32
	return &mockAgent{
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
				AppliedProvider: testOpenAIProvider,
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
}

func assertSplitRoleUsage(t *testing.T, report *tokenusage.Report) {
	t.Helper()
	agentEntry := requireSingleEntry(t, report.EvaluatedAgent, "agent")
	if agentEntry.Configuration != ConfigurationWithSkill || agentEntry.Provider != "anthropic" || agentEntry.Model != "claude-observed" {
		t.Fatalf("agent identity = %#v", agentEntry)
	}
	assertTokenCounts(t, agentEntry.Counts, tokenusage.Counts{
		InputTokens:      tokenusage.Ptr(100),
		OutputTokens:     tokenusage.Ptr(20),
		CacheReadTokens:  tokenusage.Ptr(50),
		CacheWriteTokens: tokenusage.Ptr(5),
	})
	assertSplitJudgeUsage(t, report.Judges)
}

func assertSplitJudgeUsage(t *testing.T, judges []tokenusage.Entry) {
	t.Helper()
	if len(judges) != 2 {
		t.Fatalf("judge entries = %#v", judges)
	}
	functional, ok := findJudgeEntry(judges, "functional")
	if !ok || functional.JudgeType != "rule_based" || functional.Known() {
		t.Fatalf("deterministic judge usage must be unknown, got %#v", functional)
	}
	semantic, ok := findJudgeEntry(judges, "semantic")
	if !ok || semantic.JudgeType != "agent_judge" || semantic.Provider != testOpenAIProvider || semantic.Model != "gpt-observed" {
		t.Fatalf("semantic judge identity = %#v", semantic)
	}
	assertTokenCounts(t, semantic.Counts, tokenusage.Counts{
		InputTokens:     tokenusage.Ptr(30),
		OutputTokens:    tokenusage.Ptr(4),
		CacheReadTokens: tokenusage.Ptr(10),
	})
}

func TestExecuteCaseRetryAccumulatesAgentAndJudgeUsage(t *testing.T) {
	assertRetryUsage(t, runRetryTokenUsageCase(t, retryTokenUsageAgent(), "retry-usage"))
}

func runRetryTokenUsageCase(t *testing.T, ag *mockAgent, caseID string) *tokenusage.Report {
	t.Helper()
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
		ID: caseID, Input: config.Input{Prompt: "hello"},
	}, ConfigurationWithSkill, &mockRuntime{workspace: t.TempDir()}, nil)
	if result.Status != judge.StatusPass || result.Error != nil {
		t.Fatalf("status=%s error=%v", result.Status, result.Error)
	}
	if result.TokenUsage == nil {
		t.Fatalf("token usage = %#v", result.TokenUsage)
	}
	return result.TokenUsage
}

func retryTokenUsageAgent() *mockAgent {
	var calls atomic.Int32
	return &mockAgent{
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
					AppliedProvider: testOpenAIProvider,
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
					AppliedProvider: testOpenAIProvider,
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
}

func assertRetryUsage(t *testing.T, report *tokenusage.Report) {
	t.Helper()
	agentEntry := requireSingleEntry(t, report.EvaluatedAgent, "agent")
	assertTokenCounts(t, agentEntry.Counts, tokenusage.Counts{
		InputTokens:     tokenusage.Ptr(150),
		OutputTokens:    tokenusage.Ptr(15),
		CacheReadTokens: tokenusage.Ptr(60),
		TotalTokens:     tokenusage.Ptr(165),
	})
	judgeEntry := requireSingleEntry(t, report.Judges, "judge")
	if judgeEntry.JudgeType != "agent_judge" || judgeEntry.Provider != testOpenAIProvider || judgeEntry.Model != "gpt-judge" {
		t.Fatalf("judge entry identity = %#v", judgeEntry)
	}
	assertTokenCounts(t, judgeEntry.Counts, tokenusage.Counts{
		InputTokens:     tokenusage.Ptr(50),
		OutputTokens:    tokenusage.Ptr(5),
		CacheReadTokens: tokenusage.Ptr(13),
		TotalTokens:     tokenusage.Ptr(55),
	})
}

func TestExecuteCaseRetryKeepsUnreportedCountersUnknown(t *testing.T) {
	assertPartialRetryUsage(t, runRetryTokenUsageCase(t, retryPartialTokenUsageAgent(), "retry-partial"))
}

func retryPartialTokenUsageAgent() *mockAgent {
	var calls atomic.Int32
	return &mockAgent{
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
					AppliedProvider: testOpenAIProvider,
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
					AppliedProvider: testOpenAIProvider,
					Model:           "gpt-judge",
					Usage: &tokenusage.Counts{
						InputTokens:  tokenusage.Ptr(20),
						OutputTokens: tokenusage.Ptr(2),
					},
				}, nil
			}
		},
	}
}

func assertPartialRetryUsage(t *testing.T, report *tokenusage.Report) {
	t.Helper()
	agentEntry := requireSingleEntry(t, report.EvaluatedAgent, "agent")
	assertTokenCounts(t, agentEntry.Counts, tokenusage.Counts{
		InputTokens:  tokenusage.Ptr(150),
		OutputTokens: tokenusage.Ptr(5),
		TotalTokens:  tokenusage.Ptr(55),
		Partial:      true,
	})
	judgeEntry := requireSingleEntry(t, report.Judges, "judge")
	assertTokenCounts(t, judgeEntry.Counts, tokenusage.Counts{
		InputTokens:  tokenusage.Ptr(20),
		OutputTokens: tokenusage.Ptr(2),
		TotalTokens:  tokenusage.Ptr(22),
		Partial:      true,
	})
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
				Provider: testOpenAIProvider,
				Model:    "sim-model",
				Counts:   tokenusage.Counts{InputTokens: tokenusage.Ptr(6), OutputTokens: tokenusage.Ptr(3), CacheReadTokens: tokenusage.Ptr(1)},
			},
			{
				Role:     tokenusage.RoleUserSimulator,
				Provider: testOpenAIProvider,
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
	assertSimulatedTurnsUsage(t, result.TokenUsage)
}

func TestExecuteCaseGroupsUserSimulatorUsageByObservedModel(t *testing.T) {
	t.Parallel()

	ag := &mockResumerAgent{
		mockAgent: mockAgent{name: "simulated"},
		runTurnFunc: func(_ context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ transcript.Message, _ string) (*agent.SessionResult, error) {
			return &agent.SessionResult{FinalMessage: "ack", SessionID: "session-1"}, nil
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
				Provider: testOpenAIProvider,
				Model:    "model-a",
				Counts:   tokenusage.Counts{InputTokens: tokenusage.Ptr(6)},
			},
			{
				Role:     tokenusage.RoleUserSimulator,
				Provider: testOpenAIProvider,
				Model:    "model-b",
				Counts:   tokenusage.Counts{InputTokens: tokenusage.Ptr(4)},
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
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID:            "simulated-models",
		Input:         config.Input{Prompt: "start"},
		UserSimulator: &config.UserSimulatorScenario{Scenario: "follow up"},
	}, ConfigurationWithSkill, &mockRuntime{workspace: t.TempDir()}, nil)
	if result.Error != nil || result.TokenUsage == nil {
		t.Fatalf("result = %+v", result)
	}
	if len(result.TokenUsage.UserSimulator) != 2 {
		t.Fatalf("simulator entries = %#v, want separate observed-model buckets", result.TokenUsage.UserSimulator)
	}
	for _, entry := range result.TokenUsage.UserSimulator {
		switch entry.Model {
		case "model-a":
			assertTokenCounts(t, entry.Counts, tokenusage.Counts{InputTokens: tokenusage.Ptr(6)})
		case "model-b":
			assertTokenCounts(t, entry.Counts, tokenusage.Counts{InputTokens: tokenusage.Ptr(4)})
		default:
			t.Fatalf("unexpected simulator model %q in %#v", entry.Model, result.TokenUsage.UserSimulator)
		}
	}
}

func assertSimulatedTurnsUsage(t *testing.T, report *tokenusage.Report) {
	t.Helper()
	agentEntry := requireSingleEntry(t, report.EvaluatedAgent, "agent")
	assertTokenCounts(t, agentEntry.Counts, tokenusage.Counts{
		InputTokens:     tokenusage.Ptr(20),
		OutputTokens:    tokenusage.Ptr(10),
		CacheReadTokens: tokenusage.Ptr(4),
		TotalTokens:     tokenusage.Ptr(30),
	})
	simEntry := requireSingleEntry(t, report.UserSimulator, "simulator")
	if simEntry.Provider != testOpenAIProvider || simEntry.Model != "sim-model" {
		t.Fatalf("simulator identity = %#v", simEntry)
	}
	assertTokenCounts(t, simEntry.Counts, tokenusage.Counts{
		InputTokens:     tokenusage.Ptr(10),
		OutputTokens:    tokenusage.Ptr(5),
		CacheReadTokens: tokenusage.Ptr(1),
		TotalTokens:     tokenusage.Ptr(15),
		Partial:         true,
	})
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
		Provider: testOpenAIProvider,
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
	if entry.Provider != testOpenAIProvider || entry.Model != "sim-model" ||
		entry.InputTokens == nil || *entry.InputTokens != 7 ||
		entry.OutputTokens == nil || *entry.OutputTokens != 1 {
		t.Fatalf("failed simulator usage = %#v", entry)
	}
	if len(result.TokenUsage.EvaluatedAgent) != 1 || result.TokenUsage.EvaluatedAgent[0].InputTokens == nil ||
		*result.TokenUsage.EvaluatedAgent[0].InputTokens != 10 {
		t.Fatalf("agent usage = %#v", result.TokenUsage.EvaluatedAgent)
	}
}

func requireSingleEntry(t *testing.T, entries []tokenusage.Entry, label string) tokenusage.Entry {
	t.Helper()
	if len(entries) != 1 {
		t.Fatalf("%s entries = %#v, want 1", label, entries)
	}
	return entries[0]
}

func findJudgeEntry(entries []tokenusage.Entry, id string) (tokenusage.Entry, bool) {
	for _, entry := range entries {
		if entry.JudgeID == id {
			return entry, true
		}
	}
	return tokenusage.Entry{}, false
}

func assertTokenCounts(t *testing.T, got, want tokenusage.Counts) {
	t.Helper()
	assertOptionalInt(t, "input_tokens", got.InputTokens, want.InputTokens)
	assertOptionalInt(t, "output_tokens", got.OutputTokens, want.OutputTokens)
	assertOptionalInt(t, "cache_read_input_tokens", got.CacheReadTokens, want.CacheReadTokens)
	assertOptionalInt(t, "cache_write_input_tokens", got.CacheWriteTokens, want.CacheWriteTokens)
	assertOptionalInt(t, "total_tokens", got.TotalTokens, want.TotalTokens)
	if got.Partial != want.Partial {
		t.Fatalf("partial = %t, want %t", got.Partial, want.Partial)
	}
}

func assertOptionalInt(t *testing.T, name string, got, want *int) {
	t.Helper()
	if (got == nil) != (want == nil) || (got != nil && *got != *want) {
		t.Fatalf("%s = %s, want %s", name, optionalIntValue(got), optionalIntValue(want))
	}
}

func optionalIntValue(value *int) string {
	if value == nil {
		return "unknown"
	}
	return strconv.Itoa(*value)
}
