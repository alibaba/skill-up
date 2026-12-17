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

func TestCountsJSONRoundTripPreservesAggregateAndPartialSemantics(t *testing.T) {
	t.Parallel()

	assertAggregateUnknownTotalRoundTrip(t)
	assertExplicitZeroTotalRoundTrip(t)
	assertCompleteAggregateAndPartialContributionDistinct(t)
	assertLegacyJSONStaysDerivable(t)
}

func assertAggregateUnknownTotalRoundTrip(t *testing.T) {
	t.Helper()

	data, err := json.Marshal(Sum(&Counts{InputTokens: Ptr(100)}, &Counts{OutputTokens: Ptr(20)}))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, `"input_tokens":100`) || !strings.Contains(text, `"output_tokens":20`) ||
		!strings.Contains(text, `"partial":true`) || !strings.Contains(text, `"aggregate":true`) ||
		strings.Contains(text, `"total_tokens"`) {
		t.Fatalf("aggregate JSON = %s", text)
	}
	var decoded Counts
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Aggregate || !decoded.Partial || decoded.TotalTokens != nil {
		t.Fatalf("decoded aggregate = %#v", decoded)
	}
	if total := decoded.EffectiveTotal(); total != nil {
		t.Fatalf("round-tripped aggregate effective total = %d, want unknown", *total)
	}
}

func assertExplicitZeroTotalRoundTrip(t *testing.T) {
	t.Helper()

	data, err := json.Marshal(Counts{InputTokens: Ptr(0), OutputTokens: Ptr(0), TotalTokens: Ptr(0)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"total_tokens":0`) || strings.Contains(string(data), `"aggregate"`) {
		t.Fatalf("explicit zero total JSON = %s", data)
	}
	var decoded Counts
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.TotalTokens == nil || *decoded.TotalTokens != 0 || decoded.EffectiveTotal() == nil || *decoded.EffectiveTotal() != 0 {
		t.Fatalf("explicit zero total did not survive round trip: %#v", decoded)
	}
}

func assertCompleteAggregateAndPartialContributionDistinct(t *testing.T) {
	t.Helper()

	assertCompleteAggregateStaysUnknown(t)
	assertPartialContributionStaysDerivable(t)
}

func assertCompleteAggregateStaysUnknown(t *testing.T) {
	t.Helper()

	complete := Counts{InputTokens: Ptr(100), OutputTokens: Ptr(20), Aggregate: true}
	data, err := json.Marshal(complete)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"aggregate":true`) ||
		strings.Contains(string(data), `"partial"`) ||
		strings.Contains(string(data), `"total_tokens"`) {
		t.Fatalf("complete aggregate JSON = %s", data)
	}
	var decoded Counts
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Aggregate || decoded.Partial || decoded.TotalTokens != nil || decoded.EffectiveTotal() != nil {
		t.Fatalf("complete aggregate round trip = %#v", decoded)
	}
	if complete.EffectiveTotal() != nil {
		t.Fatal("in-memory complete aggregate must not derive a total")
	}
}

func assertPartialContributionStaysDerivable(t *testing.T) {
	t.Helper()

	partial := Counts{InputTokens: Ptr(100), OutputTokens: Ptr(20), Partial: true}
	data, err := json.Marshal(partial)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"partial":true`) || strings.Contains(string(data), `"aggregate"`) {
		t.Fatalf("partial contribution must not serialize as aggregate: %s", data)
	}
	if total := partial.EffectiveTotal(); total == nil || *total != 120 {
		t.Fatalf("partial contribution total = %v, want derived 120", total)
	}
}

func assertLegacyJSONStaysDerivable(t *testing.T) {
	t.Helper()

	var legacy Counts
	if err := json.Unmarshal([]byte(`{"input_tokens":100,"output_tokens":20}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Aggregate || legacy.Partial {
		t.Fatalf("legacy JSON without new fields decoded with aggregate/partial set: %#v", legacy)
	}
	if total := legacy.EffectiveTotal(); total == nil || *total != 120 {
		t.Fatalf("legacy result.json behavior changed: effective total = %v, want derived 120", total)
	}
}

func TestMaxKeepsCumulativeSnapshotsDerivableUnlessAnInputIsAggregate(t *testing.T) {
	t.Parallel()

	snapshots := Max(
		&Counts{InputTokens: Ptr(10), OutputTokens: Ptr(2)},
		&Counts{InputTokens: Ptr(20), OutputTokens: Ptr(5)},
	)
	if snapshots.Aggregate || snapshots.EffectiveTotal() == nil || *snapshots.EffectiveTotal() != 25 {
		t.Fatalf("max of cumulative snapshots = %#v, want derivable total 25", snapshots)
	}

	aggregate := &Counts{InputTokens: Ptr(100), OutputTokens: Ptr(20), Aggregate: true}
	fromAggregate := Max(aggregate, &Counts{InputTokens: Ptr(150), OutputTokens: Ptr(30)})
	if !fromAggregate.Aggregate || fromAggregate.EffectiveTotal() != nil {
		t.Fatalf("max with aggregate input = %#v, want aggregate with unknown total", fromAggregate)
	}

	knownTotalAggregate := &Counts{InputTokens: Ptr(100), OutputTokens: Ptr(20), TotalTokens: Ptr(120), Aggregate: true}
	withKnownTotal := Max(knownTotalAggregate, &Counts{InputTokens: Ptr(150), OutputTokens: Ptr(30), TotalTokens: Ptr(180)})
	if total := withKnownTotal.EffectiveTotal(); total == nil || *total != 180 {
		t.Fatalf("max with explicit totals = %#v, want total 180", withKnownTotal)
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
	assertEffectiveTotals(t)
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
		merged.CacheWriteTokens != nil || merged.TotalTokens == nil || *merged.TotalTokens != 14 {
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
		explicitZero.OutputTokens == nil || *explicitZero.OutputTokens != 0 ||
		explicitZero.TotalTokens == nil || *explicitZero.TotalTokens != 0 {
		t.Fatalf("explicit zero sum = %#v", explicitZero)
	}
}

func assertEffectiveTotals(t *testing.T) {
	t.Helper()

	tests := []struct {
		name        string
		first       Counts
		second      Counts
		wantTotal   int
		wantPartial bool
	}{
		{
			name:        "explicit total plus derived total",
			first:       Counts{InputTokens: Ptr(100), OutputTokens: Ptr(20), TotalTokens: Ptr(120)},
			second:      Counts{InputTokens: Ptr(50), OutputTokens: Ptr(10)},
			wantTotal:   180,
			wantPartial: false,
		},
		{
			name:        "both totals derived",
			first:       Counts{InputTokens: Ptr(100), OutputTokens: Ptr(20)},
			second:      Counts{InputTokens: Ptr(50), OutputTokens: Ptr(10)},
			wantTotal:   180,
			wantPartial: false,
		},
		{
			name:        "unknown contribution keeps total partial",
			first:       Counts{InputTokens: Ptr(100), OutputTokens: Ptr(20), TotalTokens: Ptr(120)},
			second:      Counts{InputTokens: Ptr(50)},
			wantTotal:   120,
			wantPartial: true,
		},
	}
	for _, tt := range tests {
		merged := Sum(&tt.first, &tt.second)
		if merged == nil || merged.TotalTokens == nil || *merged.TotalTokens != tt.wantTotal ||
			merged.Partial != tt.wantPartial {
			t.Fatalf("%s: sum = %#v, want total %d partial %t", tt.name, merged, tt.wantTotal, tt.wantPartial)
		}
	}
}

func TestSumTotalIsOrderIndependentAcrossContributions(t *testing.T) {
	t.Parallel()

	inputOnly := &Counts{InputTokens: Ptr(100)}
	outputOnly := &Counts{OutputTokens: Ptr(20)}
	totalOnly := &Counts{TotalTokens: Ptr(75)}

	partialPair := Sum(inputOnly, outputOnly)
	assertPartialCountsShape(t, partialPair, 100, 20, -1)
	if total := partialPair.EffectiveTotal(); total != nil {
		t.Fatalf("aggregate effective total = %d, want unknown", *total)
	}

	contributions := []*Counts{inputOnly, outputOnly, totalOnly}
	for _, order := range [][3]int{
		{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0},
	} {
		a, b, c := contributions[order[0]], contributions[order[1]], contributions[order[2]]
		assertPartialCountsShape(t, Sum(Sum(a, b), c), 100, 20, 75)
		assertPartialCountsShape(t, Sum(a, Sum(b, c)), 100, 20, 75)
	}
}

func assertPartialCountsShape(t *testing.T, got *Counts, wantInput, wantOutput, wantTotal int) {
	t.Helper()
	if got == nil {
		t.Fatal("sum = nil")
	}
	if got.InputTotal() != wantInput || got.OutputTotal() != wantOutput || !got.Partial {
		t.Fatalf("sum = %#v, want input %d output %d partial", got, wantInput, wantOutput)
	}
	if wantTotal < 0 {
		if got.TotalTokens != nil {
			t.Fatalf("sum total = %d, want unknown", *got.TotalTokens)
		}
		return
	}
	if got.TotalTokens == nil || *got.TotalTokens != wantTotal {
		t.Fatalf("sum total = %#v, want %d", got.TotalTokens, wantTotal)
	}
}

func TestMergeReportsKeepsUnknownIdentitySeparateRegardlessOfOrder(t *testing.T) {
	t.Parallel()

	observedA := Entry{
		Role:     RoleEvaluatedAgent,
		Provider: "custom",
		Model:    "model-a",
		Counts:   Counts{InputTokens: Ptr(6)},
	}
	observedB := Entry{
		Role:     RoleEvaluatedAgent,
		Provider: "custom",
		Model:    "model-b",
		Counts:   Counts{InputTokens: Ptr(4)},
	}
	unknown := Entry{
		Role:     RoleEvaluatedAgent,
		Provider: "custom",
		Counts:   Counts{InputTokens: Ptr(30)},
	}

	tests := []struct {
		name   string
		first  *Report
		second *Report
	}{
		{
			name:   "unknown last",
			first:  &Report{EvaluatedAgent: []Entry{observedA, observedB}},
			second: &Report{EvaluatedAgent: []Entry{unknown}},
		},
		{
			name:   "unknown first",
			first:  &Report{EvaluatedAgent: []Entry{unknown}},
			second: &Report{EvaluatedAgent: []Entry{observedA, observedB}},
		},
		{
			name:   "observed models reversed",
			first:  &Report{EvaluatedAgent: []Entry{observedB}},
			second: &Report{EvaluatedAgent: []Entry{unknown, observedA}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			merged := MergeReports(tt.first, tt.second)
			if len(merged.EvaluatedAgent) != 3 {
				t.Fatalf("entries = %#v, want two observed models and one unknown bucket", merged.EvaluatedAgent)
			}
			got := make(map[string]int, len(merged.EvaluatedAgent))
			for _, entry := range merged.EvaluatedAgent {
				got[entry.Model] = entry.InputTotal()
			}
			if got["model-a"] != 6 || got["model-b"] != 4 || got[""] != 30 {
				t.Fatalf("usage by model = %#v", got)
			}
		})
	}
}

func TestMergeReportsKeepsUnknownProviderSeparate(t *testing.T) {
	t.Parallel()

	observed := Entry{
		Role:     RoleEvaluatedAgent,
		Provider: "custom",
		Model:    "model-a",
		Counts:   Counts{InputTokens: Ptr(6)},
	}
	unknown := Entry{
		Role:   RoleEvaluatedAgent,
		Model:  "model-a",
		Counts: Counts{InputTokens: Ptr(30)},
	}
	merged := MergeReports(
		&Report{EvaluatedAgent: []Entry{observed}},
		&Report{EvaluatedAgent: []Entry{unknown}},
	)
	if len(merged.EvaluatedAgent) != 2 {
		t.Fatalf("unknown provider must stay separate: %#v", merged.EvaluatedAgent)
	}
	for _, entry := range merged.EvaluatedAgent {
		if (entry.Provider == "" && entry.InputTotal() != 30) ||
			(entry.Provider == "custom" && entry.InputTotal() != 6) {
			t.Fatalf("unexpected usage bucket: %#v", entry)
		}
	}
}
