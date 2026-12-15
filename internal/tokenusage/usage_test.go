package tokenusage

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCountsJSONPreservesUnknownVersusZero(t *testing.T) {
	t.Parallel()

	reportedZero := Counts{InputTokens: Ptr(0), OutputTokens: Ptr(0)}
	data, err := json.Marshal(reportedZero)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, `"input_tokens":0`) || !strings.Contains(text, `"output_tokens":0`) {
		t.Fatalf("explicit zeros must be serialized, got %s", text)
	}
	for _, field := range []string{"cache_read_input_tokens", "cache_write_input_tokens", "total_tokens"} {
		if strings.Contains(text, field) {
			t.Fatalf("unreported %s must stay absent, got %s", field, text)
		}
	}

	unknown := Counts{}
	data, err = json.Marshal(unknown)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "{}" {
		t.Fatalf("unknown counters must stay absent, got %s", data)
	}

	totalOnly := Counts{TotalTokens: Ptr(15)}
	data, err = json.Marshal(totalOnly)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"total_tokens":15}` {
		t.Fatalf("total-only usage must keep other counters unknown, got %s", data)
	}
}

func TestMergeReportsSumsMatchingEntriesAndKeepsIdentitiesSeparate(t *testing.T) {
	t.Parallel()

	first := &Report{
		EvaluatedAgent: []Entry{{
			Role:          RoleEvaluatedAgent,
			Configuration: "with_skill",
			Provider:      "anthropic",
			Model:         "claude-sonnet-4-5",
			Counts:        Counts{InputTokens: Ptr(100), OutputTokens: Ptr(10), CacheReadTokens: Ptr(40)},
		}},
		Judges: []Entry{{
			Role:          RoleJudge,
			Configuration: "with_skill",
			JudgeID:       "semantic",
			JudgeType:     "agent_judge",
			Provider:      "openai",
			Model:         "gpt-5",
			Counts:        Counts{InputTokens: Ptr(20)},
		}},
	}
	second := &Report{
		EvaluatedAgent: []Entry{{
			Role:          RoleEvaluatedAgent,
			Configuration: "with_skill",
			Provider:      "anthropic",
			Model:         "claude-sonnet-4-5",
			Counts:        Counts{InputTokens: Ptr(50), OutputTokens: Ptr(5)},
		}},
		Judges: []Entry{
			{
				Role:          RoleJudge,
				Configuration: "with_skill",
				JudgeID:       "semantic",
				JudgeType:     "agent_judge",
				Provider:      "openai",
				Model:         "gpt-5",
				Counts:        Counts{InputTokens: Ptr(30), OutputTokens: Ptr(4)},
			},
			{
				Role:          RoleJudge,
				Configuration: "with_skill",
				JudgeID:       "semantic",
				JudgeType:     "agent_judge",
				Provider:      "anthropic",
				Model:         "claude-haiku-4-5",
				Counts:        Counts{InputTokens: Ptr(5)},
			},
		},
	}

	merged := MergeReports(first, second)
	if len(merged.EvaluatedAgent) != 1 {
		t.Fatalf("agent entries = %d, want 1", len(merged.EvaluatedAgent))
	}
	agent := merged.EvaluatedAgent[0]
	if agent.InputTokens == nil || *agent.InputTokens != 150 ||
		agent.OutputTokens == nil || *agent.OutputTokens != 15 ||
		agent.CacheReadTokens == nil || *agent.CacheReadTokens != 40 {
		t.Fatalf("merged agent usage = %#v", agent)
	}
	if !agent.Partial {
		t.Fatalf("merged agent usage should be marked partial because the second case did not report cache: %#v", agent)
	}
	if len(merged.Judges) != 2 {
		t.Fatalf("judge entries = %d, want 2 distinct models", len(merged.Judges))
	}
	if merged.Judges[0].InputTokens == nil || *merged.Judges[0].InputTokens != 50 {
		t.Fatalf("same-model judge should sum, got %#v", merged.Judges[0])
	}
	if merged.Judges[1].Provider != "anthropic" || *merged.Judges[1].InputTokens != 5 {
		t.Fatalf("different-model judge should stay separate, got %#v", merged.Judges[1])
	}
}

func TestSumPreservesKnownCountersAndMarksPartial(t *testing.T) {
	t.Parallel()

	assertPartialSum(t)
	assertExplicitZeroSum(t)
}

func assertPartialSum(t *testing.T) {
	t.Helper()

	merged := Sum(
		&Counts{InputTokens: Ptr(10), OutputTokens: Ptr(4)},
		&Counts{InputTokens: Ptr(5), CacheReadTokens: Ptr(2)},
	)
	if merged.InputTokens == nil || *merged.InputTokens != 15 ||
		merged.OutputTokens == nil || *merged.OutputTokens != 4 ||
		merged.CacheReadTokens == nil || *merged.CacheReadTokens != 2 ||
		merged.CacheWriteTokens != nil || merged.TotalTokens != nil {
		t.Fatalf("partial sum = %#v", merged)
	}
	if !merged.Partial {
		t.Fatalf("partial sum flag not set: %#v", merged)
	}

	data, err := json.Marshal(merged)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"partial":true`) {
		t.Fatalf("partial flag missing from JSON: %s", data)
	}
}

func assertExplicitZeroSum(t *testing.T) {
	t.Helper()

	explicitZero := Sum(
		&Counts{InputTokens: Ptr(0), OutputTokens: Ptr(0)},
		&Counts{InputTokens: Ptr(0), OutputTokens: Ptr(0)},
	)
	if explicitZero.Partial || explicitZero.InputTokens == nil || *explicitZero.InputTokens != 0 ||
		explicitZero.OutputTokens == nil || *explicitZero.OutputTokens != 0 {
		t.Fatalf("explicit zero sum = %#v", explicitZero)
	}
}
