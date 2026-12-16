package report

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/internal/tokenusage"
)

func tokenUsageFixture() Input {
	return Input{
		SkillName:     "usage-report",
		EngineName:    "claude_code",
		ModelName:     "anthropic/claude-sonnet-4-5",
		TotalTokens:   140,
		JudgeTokens:   34,
		OverallTokens: 174,
		TokenUsage: &tokenusage.Report{
			EvaluatedAgent: []tokenusage.Entry{
				{
					Role:          tokenusage.RoleEvaluatedAgent,
					Configuration: "with_skill",
					Provider:      "anthropic",
					Model:         "claude-sonnet-4-5",
					Counts: tokenusage.Counts{
						InputTokens:      tokenusage.Ptr(100),
						OutputTokens:     tokenusage.Ptr(20),
						CacheReadTokens:  tokenusage.Ptr(50),
						CacheWriteTokens: tokenusage.Ptr(5),
					},
				},
				{
					Role:          tokenusage.RoleEvaluatedAgent,
					Configuration: "without_skill",
					Provider:      "anthropic",
					Model:         "claude-sonnet-4-5",
					Counts: tokenusage.Counts{
						InputTokens:  tokenusage.Ptr(0),
						OutputTokens: tokenusage.Ptr(0),
					},
				},
			},
			Judges: []tokenusage.Entry{
				{
					Role:          tokenusage.RoleJudge,
					Configuration: "with_skill",
					JudgeID:       "semantic",
					JudgeType:     "agent_judge",
					Provider:      "openai",
					Model:         "gpt-5",
					Counts:        tokenusage.Counts{InputTokens: tokenusage.Ptr(30), OutputTokens: tokenusage.Ptr(4)},
				},
				{
					Role:          tokenusage.RoleJudge,
					Configuration: "with_skill",
					JudgeID:       "functional",
					JudgeType:     "rule_based",
				},
			},
			UserSimulator: []tokenusage.Entry{
				{
					Role:          tokenusage.RoleUserSimulator,
					Configuration: "with_skill",
					Provider:      "openai",
					Model:         "gpt-4o-mini",
					Counts:        tokenusage.Counts{InputTokens: tokenusage.Ptr(10), OutputTokens: tokenusage.Ptr(5)},
				},
			},
		},
	}
}

type rawTokenUsageJSON struct {
	TotalTokens int `json:"total_tokens"`
	TokenUsage  struct {
		EvaluatedAgent []map[string]any `json:"evaluated_agent"`
		Judges         []map[string]any `json:"judges"`
		UserSimulator  []map[string]any `json:"user_simulator"`
	} `json:"token_usage"`
}

func TestJSONReporterPreservesPerRoleTokenUsage(t *testing.T) {
	t.Parallel()

	data := writeTokenUsageJSON(t)
	raw := decodeTokenUsageJSON(t, data)
	assertJSONAgentUsage(t, raw.TokenUsage.EvaluatedAgent)
	assertJSONJudgeUsage(t, raw.TokenUsage.Judges)
}

func TestResultJSONRoundTripKeepsUnknownAggregateTotalAndKnownZeroTotalDistinct(t *testing.T) {
	t.Parallel()

	rawJSON := writeAggregateResultJSON(t, "result.json")
	assertAggregateResultJSONShape(t, rawJSON)
	assertAggregateResultJSONReload(t, rawJSON)
}

func writeAggregateResultJSON(t *testing.T, name string) []byte {
	t.Helper()

	input := Input{
		SkillName: "aggregate-total",
		TokenUsage: &tokenusage.Report{
			EvaluatedAgent: []tokenusage.Entry{
				{
					Role:          tokenusage.RoleEvaluatedAgent,
					Configuration: "with_skill",
					Counts: tokenusage.Counts{
						InputTokens:  tokenusage.Ptr(100),
						OutputTokens: tokenusage.Ptr(20),
						Partial:      true,
						Aggregate:    true,
					},
				},
				{
					Role:          tokenusage.RoleEvaluatedAgent,
					Configuration: "without_skill",
					Counts: tokenusage.Counts{
						InputTokens:  tokenusage.Ptr(0),
						OutputTokens: tokenusage.Ptr(0),
						TotalTokens:  tokenusage.Ptr(0),
					},
				},
			},
		},
	}
	path := filepath.Join(t.TempDir(), name)
	if err := (&JSONReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertAggregateResultJSONShape(t *testing.T, rawJSON []byte) {
	t.Helper()

	var raw struct {
		TokenUsage struct {
			EvaluatedAgent []map[string]any `json:"evaluated_agent"`
		} `json:"token_usage"`
	}
	if err := json.Unmarshal(rawJSON, &raw); err != nil {
		t.Fatalf("invalid result.json: %v", err)
	}
	unknownRow, zeroRow := raw.TokenUsage.EvaluatedAgent[0], raw.TokenUsage.EvaluatedAgent[1]
	aggregate, _ := unknownRow["aggregate"].(bool)
	partial, _ := unknownRow["partial"].(bool)
	if !aggregate || !partial {
		t.Fatalf("unknown aggregate flags missing from result.json: %#v", unknownRow)
	}
	if _, ok := unknownRow["total_tokens"]; ok {
		t.Fatalf("unknown aggregate total must stay absent: %#v", unknownRow)
	}
	if zeroRow["total_tokens"] != float64(0) {
		t.Fatalf("explicit zero total must be serialized: %#v", zeroRow)
	}
	if _, ok := zeroRow["aggregate"]; ok {
		t.Fatalf("non-aggregate contribution must not claim aggregate: %#v", zeroRow)
	}
}

func assertAggregateResultJSONReload(t *testing.T, rawJSON []byte) {
	t.Helper()

	var reloaded Input
	if err := json.Unmarshal(rawJSON, &reloaded); err != nil {
		t.Fatalf("reload result.json: %v", err)
	}
	unknownCounts := reloaded.TokenUsage.EvaluatedAgent[0].Counts
	if !unknownCounts.Aggregate || !unknownCounts.Partial || unknownCounts.TotalTokens != nil {
		t.Fatalf("reloaded aggregate counts = %#v", unknownCounts)
	}
	if total := unknownCounts.EffectiveTotal(); total != nil {
		t.Fatalf("reloaded aggregate effective total = %d, want nil", *total)
	}
	if resolved := resolveTokenUsageTotals(reloaded.TokenUsage); resolved.EvaluatedAgent[0].TotalTokens != nil {
		t.Fatalf("report resolution re-derived aggregate total: %#v", resolved.EvaluatedAgent[0])
	}
	zeroCounts := reloaded.TokenUsage.EvaluatedAgent[1].Counts
	if zeroCounts.EffectiveTotal() == nil || *zeroCounts.EffectiveTotal() != 0 {
		t.Fatalf("reloaded explicit zero total = %v, want 0", zeroCounts.EffectiveTotal())
	}
}

func writeTokenUsageJSON(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "result.json")
	if err := (&JSONReporter{OutputPath: path}).Write(context.Background(), tokenUsageFixture()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decodeTokenUsageJSON(t *testing.T, data []byte) rawTokenUsageJSON {
	t.Helper()
	var raw rawTokenUsageJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if raw.TotalTokens != 140 || len(raw.TokenUsage.EvaluatedAgent) != 2 ||
		len(raw.TokenUsage.Judges) != 2 || len(raw.TokenUsage.UserSimulator) != 1 {
		t.Fatalf("token usage JSON = %s", data)
	}
	return raw
}

func assertJSONAgentUsage(t *testing.T, agents []map[string]any) {
	t.Helper()
	assertJSONWithSkillAgentUsage(t, agents[0])
	assertJSONWithoutSkillAgentUsage(t, agents[1])
}

func assertJSONWithSkillAgentUsage(t *testing.T, withSkill map[string]any) {
	t.Helper()
	if withSkill["provider"] != "anthropic" || withSkill["model"] != "claude-sonnet-4-5" ||
		withSkill["input_tokens"] != float64(100) || withSkill["output_tokens"] != float64(20) ||
		withSkill["cache_read_input_tokens"] != float64(50) || withSkill["cache_write_input_tokens"] != float64(5) {
		t.Fatalf("with_skill agent usage = %#v", withSkill)
	}
	if _, ok := withSkill["total_tokens"]; ok {
		t.Fatalf("unreported total_tokens must be absent: %#v", withSkill)
	}
}

func assertJSONWithoutSkillAgentUsage(t *testing.T, withoutSkill map[string]any) {
	t.Helper()
	if withoutSkill["input_tokens"] != float64(0) || withoutSkill["output_tokens"] != float64(0) {
		t.Fatalf("explicit zero usage was not preserved: %#v", withoutSkill)
	}
	for _, field := range []string{"cache_read_input_tokens", "cache_write_input_tokens", "total_tokens"} {
		if _, ok := withoutSkill[field]; ok {
			t.Fatalf("unreported %s must stay absent: %#v", field, withoutSkill)
		}
	}
}

func assertJSONJudgeUsage(t *testing.T, judges []map[string]any) {
	t.Helper()
	functional := judges[1]
	for _, field := range []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_write_input_tokens", "total_tokens"} {
		if _, ok := functional[field]; ok {
			t.Fatalf("unknown judge usage must stay absent: %#v", functional)
		}
	}
	if functional["judge_id"] != "functional" || functional["judge_type"] != "rule_based" {
		t.Fatalf("judge identity = %#v", functional)
	}
}

func TestMarkdownReporterShowsTokenUsageSummary(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "report.md")
	if err := (&MarkdownReporter{OutputPath: path}).Write(context.Background(), tokenUsageFixture()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	for _, want := range []string{
		"## Token Usage",
		"| Evaluated agent | with_skill | - | anthropic | claude-sonnet-4-5 | 100 | 20 | 50 | 5 | 120 |",
		"| Evaluated agent | without_skill | - | anthropic | claude-sonnet-4-5 | 0 | 0 | unknown | unknown | 0 |",
		"| Judge | with_skill | functional (rule_based) | unknown | unknown | unknown | unknown | unknown | unknown | unknown |",
		"| User simulator | with_skill | - | openai | gpt-4o-mini | 10 | 5 | unknown | unknown | 15 |",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("markdown report missing %q\n%s", want, content)
		}
	}
}

func TestMarkdownReporterMarksPartialAggregate(t *testing.T) {
	t.Parallel()

	input := Input{
		SkillName: "partial-usage",
		TokenUsage: &tokenusage.Report{
			EvaluatedAgent: []tokenusage.Entry{{
				Role:          tokenusage.RoleEvaluatedAgent,
				Configuration: "with_skill",
				Provider:      "anthropic",
				Model:         "claude",
				Counts: tokenusage.Counts{
					InputTokens:  tokenusage.Ptr(10),
					OutputTokens: tokenusage.Ptr(5),
					Partial:      true,
				},
			}},
		},
	}
	path := filepath.Join(t.TempDir(), "report.md")
	if err := (&MarkdownReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "| Evaluated agent | with_skill | - | anthropic | claude | 10 (partial) | 5 (partial) | unknown | unknown | 15 (partial) |"
	if !strings.Contains(string(data), want) {
		t.Fatalf("partial markdown row missing %q\n%s", want, data)
	}
}

func TestMarkdownAndHTMLUseTheSameEffectiveTotal(t *testing.T) {
	t.Parallel()

	input := Input{
		SkillName: "effective-total",
		TokenUsage: &tokenusage.Report{
			EvaluatedAgent: []tokenusage.Entry{{
				Role:          tokenusage.RoleEvaluatedAgent,
				Configuration: "with_skill",
				Provider:      "anthropic",
				Model:         "claude",
				Counts:        tokenusage.Counts{InputTokens: tokenusage.Ptr(100), OutputTokens: tokenusage.Ptr(20)},
			}},
		},
	}

	markdownPath := filepath.Join(t.TempDir(), "report.md")
	if err := (&MarkdownReporter{OutputPath: markdownPath}).Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	markdownData, err := os.ReadFile(markdownPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(markdownData), "| Evaluated agent | with_skill | - | anthropic | claude | 100 | 20 | unknown | unknown | 120 |") {
		t.Fatalf("markdown total did not use Input + Output\n%s", markdownData)
	}

	templateData, err := (&HTMLReporter{}).buildTemplateData(input)
	if err != nil {
		t.Fatal(err)
	}
	var embedded struct {
		TokenUsage *tokenusage.Report `json:"token_usage"`
	}
	if err := json.Unmarshal([]byte(templateData.EmbeddedDataJSON), &embedded); err != nil {
		t.Fatal(err)
	}
	if embedded.TokenUsage == nil || len(embedded.TokenUsage.EvaluatedAgent) != 1 {
		t.Fatalf("HTML token usage = %#v", embedded.TokenUsage)
	}
	total := embedded.TokenUsage.EvaluatedAgent[0].TotalTokens
	if total == nil || *total != 120 {
		t.Fatalf("HTML total = %#v, want 120", total)
	}
}

func TestHTMLReporterEmbedsTokenUsage(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "report.html")
	if err := (&HTMLReporter{OutputPath: path}).Write(context.Background(), tokenUsageFixture()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, `"token_usage"`) || !strings.Contains(content, `"evaluated_agent"`) {
		t.Fatal("HTML report does not embed token usage data")
	}
	if !strings.Contains(htmlTemplate, "tokenUsageSummary(DATA.token_usage)") {
		t.Fatal("HTML template does not render token usage summary")
	}
}

func TestHTMLTokenUsageSummaryRenderer(t *testing.T) {
	t.Parallel()

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report renderer")
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", `
const assert = require('node:assert/strict');
const template = require('node:fs').readFileSync(0, 'utf8');
const start = template.indexOf('function fmtInteger(');
const end = template.indexOf('function formatIntegerDelta(', start);
const context = {};
require('node:vm').runInNewContext(template.slice(start, end), context);
const summary = context.tokenUsageSummary({
  evaluated_agent: [{configuration: 'with_skill', provider: 'anthropic', model: 'claude', input_tokens: 100, output_tokens: 20, cache_read_input_tokens: 50, total_tokens: 120}],
  judges: [{judge_id: 'functional', judge_type: 'rule_based'}],
  user_simulator: [{provider: 'openai', model: 'sim', input_tokens: 1, output_tokens: 2, total_tokens: 3, partial: true}]
});
assert.equal(summary,
  'agent [with_skill] anthropic/claude: in 100, out 20, cache read 50, cache write unknown, total 120; ' +
  'judge functional (rule_based): in unknown, out unknown, cache read unknown, cache write unknown, total unknown; ' +
  'user simulator openai/sim: in 1 (partial), out 2 (partial), cache read unknown, cache write unknown, total 3 (partial)');
`)
	cmd.Stdin = strings.NewReader(htmlTemplate)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("renderer: %v\n%s", err, output)
	}
}
