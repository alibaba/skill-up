package report

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/judge"
)

// sampleInput returns a Input fixture used across all reporter tests.
func sampleInput() Input {
	start := time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC)
	end := start.Add(4*time.Minute + 5*time.Second)

	return Input{
		SkillName:     "code-review",
		SchemaVersion: "v1alpha1",
		EngineName:    "codex",
		ModelName:     "openai/gpt-5.4",
		StartTime:     start,
		EndTime:       end,
		TotalTokens:   1200,
		JudgeTokens:   340,
		OverallTokens: 1540,
		CaseResults: []CaseResult{
			{
				CaseID:            "basic-success",
				Title:             "Agent should identify a missing null check",
				Status:            judge.StatusPass,
				DurationMs:        45200,
				Turns:             5,
				InputTokens:       1000,
				OutputTokens:      200,
				JudgeDurationMs:   12000,
				JudgeInputTokens:  300,
				JudgeOutputTokens: 40,
				JudgeSkills: []judge.SkillInfo{
					{
						Source:  "local_path",
						Path:    "evals/fixtures/judge-skill",
						Target:  "~/.claude/skills/judge-skill",
						Include: []string{"SKILL.md", "references/**"},
						Exclude: []string{"references/drafts/**"},
						Name:    "judge-skill",
					},
				},
				Grading: &judge.Result{
					Status:        judge.StatusPass,
					TurnsExecuted: 5,
					TurnsTotal:    5,
					AssertionResults: []judge.AssertionResult{
						{Text: "output_contains", Passed: true, Evidence: "output contains 'null' and 'bug'"},
						{Text: "exit_code: 0", Passed: true, Evidence: "exit_code is 0 as expected"},
					},
					Summary: judge.ResultSummary{Passed: 2, Failed: 0, Total: 2, PassRate: 1.0},
				},
			},
			{
				CaseID:     "edge-case-null",
				Title:      "Handle null input gracefully",
				Status:     judge.StatusFail,
				DurationMs: 62100,
				Turns:      8,
				Grading: &judge.Result{
					Status:        judge.StatusFail,
					TurnsExecuted: 8,
					TurnsTotal:    8,
					AssertionResults: []judge.AssertionResult{
						{Text: "output_contains: 'graceful'", Passed: false, Evidence: "output does not contain 'graceful'"},
					},
					Summary: judge.ResultSummary{Passed: 0, Failed: 1, Total: 1, PassRate: 0.0},
				},
			},
			{
				CaseID:     "skipped-case",
				Title:      "Skipped due to post_condition",
				Status:     judge.StatusSkip,
				DurationMs: 1000,
				Turns:      1,
				Grading:    judge.NewSkipResult("post_condition not met", 1, 3),
			},
			{
				CaseID:     "error-case",
				Title:      "Engine timeout",
				Status:     judge.StatusError,
				DurationMs: 300000,
				Error:      "engine process killed after 300s",
			},
		},
	}
}

// ---------------------------------------------------------------------------
// JSONReporter
// ---------------------------------------------------------------------------

func TestJSONReporter_Write(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.json")
	r := &JSONReporter{OutputPath: path}

	err := r.Write(context.Background(), sampleInput())
	if err != nil {
		t.Fatalf("JSONReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read json file: %v", err)
	}

	// Verify it's valid JSON.
	var parsed Input
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}

	// Verify key fields.
	if parsed.SkillName != "code-review" {
		t.Fatalf("expected skill_name 'code-review', got %q", parsed.SkillName)
	}
	if len(parsed.CaseResults) != 4 {
		t.Fatalf("expected 4 case results, got %d", len(parsed.CaseResults))
	}
	if parsed.CaseResults[0].Status != judge.StatusPass {
		t.Fatalf("expected first case PASS, got %s", parsed.CaseResults[0].Status)
	}
	if parsed.CaseResults[1].Status != judge.StatusFail {
		t.Fatalf("expected second case FAIL, got %s", parsed.CaseResults[1].Status)
	}
	if len(parsed.CaseResults[0].JudgeSkills) != 1 || parsed.CaseResults[0].JudgeSkills[0].Path != "evals/fixtures/judge-skill" {
		t.Fatalf("judge_skills not preserved in JSON: %#v", parsed.CaseResults[0].JudgeSkills)
	}
	parsedSkill := parsed.CaseResults[0].JudgeSkills[0]
	if len(parsedSkill.Include) != 2 || parsedSkill.Include[1] != "references/**" ||
		len(parsedSkill.Exclude) != 1 || parsedSkill.Exclude[0] != "references/drafts/**" {
		t.Fatalf("judge skill filters not preserved in JSON: %#v", parsedSkill)
	}
}

func TestReportFormatsRedactCredentials(t *testing.T) {
	secret := "synthetic-report-key-1234567890"
	t.Setenv("OPENAI_API_KEY", secret)
	input := sampleInput()
	input.CaseResults[3].Error = "provider error " + secret
	input.CaseResults[0].Grading.AssertionResults[0].Evidence = secret
	dir := t.TempDir()
	for _, format := range []string{"json", "html", "xml", "md"} {
		t.Run(format, func(t *testing.T) {
			path := filepath.Join(dir, "report."+format)
			var reporter Reporter
			switch format {
			case "json":
				reporter = &JSONReporter{OutputPath: path}
			case "html":
				reporter = &HTMLReporter{OutputPath: path}
			case "xml":
				reporter = &JUnitReporter{OutputPath: path}
			case "md":
				reporter = &MarkdownReporter{OutputPath: path}
			}
			if err := reporter.Write(context.Background(), input); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil || strings.Contains(string(data), secret) || !strings.Contains(string(data), "REDACTED") {
				t.Fatal("report contains an unredacted credential or lost the diagnostic")
			}
		})
	}
}

func TestJSONAndHTMLReportPreserveNumericMetricsDuringRedaction(t *testing.T) {
	const value = "12345678"
	t.Setenv("PASSWORD", value)
	input := sampleInput()
	input.CaseResults[0].DurationMs = 12345678
	input.CaseResults[0].Error = "provider key " + value
	dir := t.TempDir()
	jsonPath, htmlPath := filepath.Join(dir, "result.json"), filepath.Join(dir, "report.html")
	if err := (&JSONReporter{OutputPath: jsonPath}).Write(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed Input
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.CaseResults[0].DurationMs != 12345678 || parsed.CaseResults[0].Error != "provider key ***REDACTED***" {
		t.Fatal("JSON report numeric fields or redaction changed")
	}
	if err := (&HTMLReporter{OutputPath: htmlPath}).Write(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(data), "var DATA = ")
	if !ok {
		t.Fatal("HTML report lacks embedded data")
	}
	line, _, _ := strings.Cut(rest, "\n")
	var embedded embeddedReportData
	if err := json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimSpace(line), ";")), &embedded); err != nil {
		t.Fatalf("invalid embedded JSON: %v", err)
	}
	if embedded.Cases[0].AgentDurationMs != 12345678 || embedded.Cases[0].Error != "provider key ***REDACTED***" {
		t.Fatal("HTML report numeric fields or redaction changed")
	}
}

func TestJSONReporter_PreservesExecutionMetrics(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.json")
	input := sampleInput()
	input.OverallTokens = 0 // JSONReporter must derive this value, including for older input files.
	if err := (&JSONReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatalf("JSONReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read json file: %v", err)
	}
	var parsed Input
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if parsed.TotalTokens != 1200 || parsed.JudgeTokens != 340 || parsed.OverallTokens != 1540 {
		t.Fatalf("token summary not preserved in JSON: agent=%d judge=%d overall=%d",
			parsed.TotalTokens, parsed.JudgeTokens, parsed.OverallTokens)
	}
	first := parsed.CaseResults[0]
	if first.InputTokens != 1000 || first.OutputTokens != 200 ||
		first.JudgeInputTokens != 300 || first.JudgeOutputTokens != 40 || first.JudgeDurationMs != 12000 {
		t.Fatalf("case metrics not preserved in JSON: %#v", first)
	}
}

func TestJSONReporter_RecordsRecoveredJudgeCall(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.json")
	recovery := &judge.RecoveryMetadata{Recovered: true, Reason: "agent_call_error"}
	input := Input{CaseResults: []CaseResult{{
		CaseID:        "recovered-judge",
		Status:        judge.StatusPass,
		JudgeRecovery: recovery,
		Grading:       &judge.Result{Status: judge.StatusPass, Recovery: recovery},
	}}}

	if err := (&JSONReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatalf("JSONReporter.Write failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read json file: %v", err)
	}
	var parsed Input
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(parsed.CaseResults) != 1 || parsed.CaseResults[0].JudgeRecovery == nil ||
		!parsed.CaseResults[0].JudgeRecovery.Recovered || parsed.CaseResults[0].JudgeRecovery.Reason != "agent_call_error" {
		t.Fatalf("judge_recovery not preserved in JSON: %#v", parsed.CaseResults)
	}
	if strings.Contains(string(data), `"recovery":`) {
		t.Fatalf("grading payload must not gain a recovery field: %s", data)
	}
}

func TestJSONReporter_ContainsAssertions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.json")
	r := &JSONReporter{OutputPath: path}
	_ = r.Write(context.Background(), sampleInput())

	data, _ := os.ReadFile(path)
	content := string(data)

	// Verify assertion details are present.
	if !strings.Contains(content, "output_contains") {
		t.Fatal("json should contain assertion text")
	}
	if !strings.Contains(content, "graceful") {
		t.Fatal("json should contain failure evidence")
	}
}

// ---------------------------------------------------------------------------
// JUnitReporter
// ---------------------------------------------------------------------------

func TestJUnitReporter_Write(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.xml")
	r := &JUnitReporter{OutputPath: path}

	err := r.Write(context.Background(), sampleInput())
	if err != nil {
		t.Fatalf("JUnitReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read junit file: %v", err)
	}
	content := string(data)

	// Verify XML structure.
	if !strings.Contains(content, "<?xml") {
		t.Fatal("missing xml header")
	}
	if !strings.Contains(content, "<testsuites>") {
		t.Fatal("missing testsuites element")
	}
	if !strings.Contains(content, `name="code-review"`) {
		t.Fatal("missing suite name")
	}
	if !strings.Contains(content, `tests="4"`) {
		t.Fatal("expected 4 tests")
	}
	if !strings.Contains(content, `failures="1"`) {
		t.Fatal("expected 1 failure")
	}
	if !strings.Contains(content, `errors="1"`) {
		t.Fatal("expected 1 error")
	}
	if !strings.Contains(content, `name="judge.skills.count" value="1"`) {
		t.Fatal("junit should include judge skill count property")
	}
	if !strings.Contains(content, `name="judge.skills.0.path" value="evals/fixtures/judge-skill"`) {
		t.Fatal("junit should include judge skill path property")
	}
	if !strings.Contains(content, `name="judge.skills.0.include" value="SKILL.md,references/**"`) {
		t.Fatal("junit should include judge skill include property")
	}
	if !strings.Contains(content, `name="judge.skills.0.exclude" value="references/drafts/**"`) {
		t.Fatal("junit should include judge skill exclude property")
	}
}

func TestJUnitFailureEvidence(t *testing.T) {
	cr := CaseResult{CaseID: "example", Status: judge.StatusFail, Gates: &judge.ExpectResult{
		Failures: []judge.ExpectFailure{{Rule: "exit_code", Detail: "expected 0"}},
	}}
	cr.TurnResults = []CaseTurnResult{{TurnNumber: 2, Status: "failed", Reason: "post-condition failed"}}
	reporter := JUnitReporter{}
	body := reporter.buildTestSuite(Input{CaseResults: []CaseResult{cr}}).Suites[0].TestCases[0].Failure.Body
	if !strings.Contains(body, "expected 0") || !strings.Contains(body, "post-condition failed") {
		t.Errorf("missing gate or turn failure in %q", body)
	}
	cr.Grading = judge.NewResult([]judge.AssertionResult{
		{Text: "independent failure", Evidence: "missing output"},
		{Text: "not evaluated", Skipped: true},
	}, 1, 1)
	body = reporter.buildTestSuite(Input{CaseResults: []CaseResult{cr}}).Suites[0].TestCases[0].Failure.Body
	if !strings.Contains(body, "independent failure") || strings.Contains(body, "not evaluated") {
		t.Errorf("unexpected failed assertions in %q", body)
	}
}

func TestJUnitReporter_FailureDetails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.xml")
	r := &JUnitReporter{OutputPath: path}
	_ = r.Write(context.Background(), sampleInput())

	data, _ := os.ReadFile(path)
	content := string(data)

	if !strings.Contains(content, "graceful") {
		t.Fatal("junit should contain failure evidence")
	}
	if !strings.Contains(content, "<failure") {
		t.Fatal("junit should contain failure element")
	}
	if !strings.Contains(content, "<error") {
		t.Fatal("junit should contain error element")
	}
	if !strings.Contains(content, "<skipped") {
		t.Fatal("junit should contain skipped element")
	}
}

// ---------------------------------------------------------------------------
// HTMLReporter
// ---------------------------------------------------------------------------

func TestHTMLReporter_Write(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.html")
	r := &HTMLReporter{OutputPath: path}

	err := r.Write(context.Background(), sampleInput())
	if err != nil {
		t.Fatalf("HTMLReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read html file: %v", err)
	}
	content := string(data)

	// Verify HTML structure.
	if !strings.Contains(content, "<!DOCTYPE html>") {
		t.Fatal("missing doctype")
	}
	if !strings.Contains(content, "code-review") {
		t.Fatal("missing skill name")
	}
	if !strings.Contains(content, "basic-success") {
		t.Fatal("missing case ID")
	}
	if !strings.Contains(content, "edge-case-null") {
		t.Fatal("missing failed case ID")
	}
	if !strings.Contains(content, "evals/fixtures/judge-skill") {
		t.Fatal("missing judge skill path in embedded report data")
	}
	for _, want := range []string{
		"Evaluation wall time",
		"Tested agent tokens",
		"case-header-metrics",
		"renderCompactMetrics",
		"Agent ",
		"Judge ",
		"<strong>Delta</strong>",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("HTML missing metric label %q", want)
		}
	}
	if strings.Contains(content, ">Execution Metrics<") {
		t.Fatal("HTML should keep execution metrics inline instead of rendering a standalone section")
	}
}

func TestHTMLReporter_PrefersPrimaryResultsForSummaryAndDetails(t *testing.T) {
	t.Parallel()
	input := Input{CaseResults: []CaseResult{
		{CaseID: "paired", Configuration: "early", Status: judge.StatusFail},
		{CaseID: "paired", Configuration: withSkillConfiguration, Status: judge.StatusPass, Response: "primary"},
		{CaseID: "paired", Configuration: "custom", Status: judge.StatusFail, Response: "other"},
		{CaseID: "paired", Configuration: "without_skill", Status: judge.StatusFail, Response: "baseline"},
		{CaseID: "fallback", Configuration: "first", Status: judge.StatusPass},
		{CaseID: "fallback", Configuration: "second", Status: judge.StatusError},
	}}
	data, err := (&HTMLReporter{}).buildTemplateData(input)
	if err != nil {
		t.Fatal(err)
	}
	var embedded embeddedReportData
	if err := json.Unmarshal([]byte(data.EmbeddedDataJSON), &embedded); err != nil {
		t.Fatal(err)
	}
	want := embeddedSummary{Total: 2, Passed: 2, PassRate: "100%"}
	if embedded.Summary != want {
		t.Errorf("summary = %+v, want %+v", embedded.Summary, want)
	}
	if len(embedded.Cases) != 2 {
		t.Fatalf("got %d cases, want 2", len(embedded.Cases))
	}
	paired := embedded.Cases[0]
	if paired.Response != "primary" || paired.Baseline == nil || paired.Baseline.Response != "baseline" {
		t.Errorf("wrong primary or baseline response: %+v", paired)
	}
	if got := embedded.Cases[1].Configuration; got != "first" {
		t.Errorf("fallback configuration = %q, want first", got)
	}
}

func TestHTMLReporter_EmbedsPerConfigurationMetrics(t *testing.T) {
	input := sampleInput()
	input.CaseResults = []CaseResult{
		{
			CaseID: "benchmark-case", Configuration: "with_skill", Status: judge.StatusPass,
			DurationMs: 47618, InputTokens: 247863, OutputTokens: 2482,
			JudgeDurationMs: 10000, JudgeInputTokens: 5000, JudgeOutputTokens: 200,
		},
		{
			CaseID: "benchmark-case", Configuration: "without_skill", Status: judge.StatusPass,
			DurationMs: 14911, InputTokens: 59113, OutputTokens: 525,
			JudgeDurationMs: 8000, JudgeInputTokens: 4000, JudgeOutputTokens: 100,
		},
	}

	r := &HTMLReporter{}
	data, err := r.buildTemplateData(input)
	if err != nil {
		t.Fatalf("buildTemplateData failed: %v", err)
	}
	var embedded embeddedReportData
	if err := json.Unmarshal([]byte(data.EmbeddedDataJSON), &embedded); err != nil {
		t.Fatalf("unmarshal embedded report data: %v", err)
	}
	if len(embedded.Cases) != 1 || embedded.Cases[0].Baseline == nil {
		t.Fatalf("expected one case with baseline, got %#v", embedded.Cases)
	}
	withSkill := embedded.Cases[0]
	withoutSkill := *withSkill.Baseline
	if withSkill.AgentDurationMs != 47618 || withSkill.AgentTokens != 250345 {
		t.Fatalf("with-skill metrics = %#v", withSkill)
	}
	if withoutSkill.AgentDurationMs != 14911 || withoutSkill.AgentTokens != 59638 {
		t.Fatalf("without-skill metrics = %#v", withoutSkill)
	}
	if withSkill.JudgeDurationMs != 10000 || withSkill.JudgeTokens != 5200 {
		t.Fatalf("with-skill judge metrics = %#v", withSkill)
	}
}

func TestHTMLReporter_RendersBenchmarkTokenStatistics(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report renderer")
	}
	input := Input{Benchmark: ComputeBenchmark(
		[]CaseMetrics{{InputTokens: 10, OutputTokens: 4}, {InputTokens: 14, OutputTokens: 2}},
		[]CaseMetrics{{InputTokens: 20, OutputTokens: 1}},
	)}
	data, err := (&HTMLReporter{}).buildTemplateData(input)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", `
 const assert = require('node:assert/strict');
 const template = require('node:fs').readFileSync(0, 'utf8');
 const start = template.indexOf('function renderBenchmark()');
 const end = template.indexOf('function showToast(', start);
 const table = {};
 const DATA = JSON.parse(process.argv[1]);
 require('node:vm').runInNewContext(template.slice(start, end) + '\nrenderBenchmark();',
   {DATA, document: {getElementById: () => table}});
 const rows = table.innerHTML.match(/<tr>.*?<\/tr>/g).map(row => row.replace(/<[^>]*>/g, ' ').trim().replace(/\s+/g, ' '));
 assert.ok(rows.includes('Input Tokens 12.0 ± 2.0 20.0 ± 0.0 -8.0'), rows.join('\n'));
 assert.ok(rows.includes('Output Tokens 3.0 ± 1.0 1.0 ± 0.0 +2.0'), rows.join('\n'));
 `, string(data.EmbeddedDataJSON))
	cmd.Stdin = strings.NewReader(htmlTemplate)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("renderer: %v\n%s", err, output)
	}
}

func TestHTMLReporter_ContainsAssertionDetails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.html")
	r := &HTMLReporter{OutputPath: path}
	_ = r.Write(context.Background(), sampleInput())

	data, _ := os.ReadFile(path)
	content := string(data)

	if !strings.Contains(content, "graceful") {
		t.Fatal("html should contain failure evidence")
	}
	if !strings.Contains(content, "25%") {
		t.Fatal("html should contain pass rate (1 of 4 = 25%)")
	}
}

func TestHTMLReporter_SynthesizedTurnFailurePassRateScript(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.html")
	r := &HTMLReporter{OutputPath: path}

	input := Input{
		SkillName: "multi-turn",
		CaseResults: []CaseResult{{
			CaseID: "turn-failure",
			Status: judge.StatusFail,
			Turns:  2,
			TurnResults: []CaseTurnResult{
				{TurnNumber: 1, Status: "completed", Response: "ok"},
				{TurnNumber: 2, Status: "failed", Reason: "missing token"},
			},
		}},
	}
	if err := r.Write(context.Background(), input); err != nil {
		t.Fatalf("HTMLReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read html file: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "Math.round((passed.length / total) * 100)") {
		t.Fatal("HTML should compute synthesized turn-failure pass rate from passed/total")
	}
	if !strings.Contains(content, "total === 0 ? 0") {
		t.Fatal("HTML should guard synthesized turn-failure pass rate when total is zero")
	}
}

func TestHTMLReporter_RendersSimulatorTurnMetadata(t *testing.T) {
	input := Input{CaseResults: []CaseResult{{
		CaseID: "simulated", Status: judge.StatusPass,
		TurnResults: []CaseTurnResult{{TurnNumber: 1, Content: "hello", Source: "simulated", Response: "done", Status: "completed", StopReason: "goal reached"}},
	}}}
	path := filepath.Join(t.TempDir(), "report.html")
	if err := (&HTMLReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	for _, want := range []string{`"source":"simulated"`, `"stop_reason":"goal reached"`} {
		if !strings.Contains(content, want) {
			t.Errorf("HTML report is missing simulator metadata %q", want)
		}
	}
	for _, want := range []string{"esc(tr.source) + ' user</span>'", "Simulator stopped: ' + esc(tr.stop_reason)"} {
		if !strings.Contains(htmlTemplate, want) {
			t.Errorf("HTML conversation renderer is missing %q", want)
		}
	}
}

// ---------------------------------------------------------------------------
// MarkdownReporter
// ---------------------------------------------------------------------------

func TestMarkdownReporter_Write(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.md")
	r := &MarkdownReporter{OutputPath: path}

	err := r.Write(context.Background(), sampleInput())
	if err != nil {
		t.Fatalf("MarkdownReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read markdown file: %v", err)
	}
	content := string(data)

	for _, want := range []string{
		"# Skill Report: code-review",
		"## Summary",
		"| Total Cases | 4 |",
		"| Passed | 1 |",
		"| Failed | 1 |",
		"| Errors | 1 |",
		"| Skipped | 1 |",
		"| Pass Rate | 25.0% |",
		"## Cases",
		"| Evaluation Wall Time | 245.0s |",
		"| Tested Agent Tokens | 1200 |",
		"| Judge Tokens | 340 |",
		"| Overall Tokens | 1540 |",
		"| basic-success | Agent should identify a missing null check | - | PASS | 45.2s | 1000 | 200 | 1200 | 12.0s | 340 | 5 |",
		"## Failure and Error Details",
		"### edge-case-null",
		"output_contains: &#39;graceful&#39;",
		"output does not contain &#39;graceful&#39;",
		"### error-case",
		"engine process killed after 300s",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("markdown missing %q\ncontent:\n%s", want, content)
		}
	}
}

func TestMarkdownReporter_BenchmarkSummary(t *testing.T) {
	const withSkill, withoutSkill = "with_skill", "without_skill"
	input := sampleInput()
	input.StartTime, input.EndTime = time.Time{}, time.Time{}
	for i := range input.CaseResults {
		input.CaseResults[i].Configuration = withSkill
		input.CaseResults[i].DurationMs = 1000
	}
	for _, primary := range input.CaseResults {
		baseline := primary
		baseline.Configuration = withoutSkill
		baseline.Status = judge.StatusPass
		input.CaseResults = append(input.CaseResults, baseline)
	}
	path := filepath.Join(t.TempDir(), "report.md")
	if err := (&MarkdownReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Total Cases | 4 |", "| Passed | 1 |", "| Failed | 1 |", "| Errors | 1 |", "| Skipped | 1 |", "| Pass Rate | 25.0% |", "| Evaluation Wall Time | 8.0s |", withoutSkill} {
		if !strings.Contains(string(data), want) {
			t.Errorf("report missing %q", want)
		}
	}
	if len(input.CaseResults) != 8 {
		t.Fatal("report discarded baseline results")
	}
}

func TestMarkdownReporter_CaseHeadingsNameConfigurationInBenchmark(t *testing.T) {
	t.Parallel()
	failed := func(configuration string) CaseResult {
		return CaseResult{
			CaseID:        "c1",
			Status:        judge.StatusFail,
			Configuration: configuration,
			Grading:       judge.NewResult([]judge.AssertionResult{{Text: "check " + configuration}}, 0, 1),
			JudgeResults:  []judge.Outcome{{ID: "judge " + configuration, Type: "rule_based", Status: judge.StatusFail}},
		}
	}
	tests := []struct {
		name    string
		results []CaseResult
		want    []string
		absent  []string
	}{
		{
			name:    "benchmark",
			results: []CaseResult{failed("with_skill"), failed("without_skill")},
			want: []string{
				"### c1 (with_skill): gates and judges\n\n- judge with_skill (rule_based): FAIL\n",
				"### c1 (without_skill): gates and judges\n\n- judge without_skill (rule_based): FAIL\n",
				"### c1 (with_skill)\n\n- Failed: check with_skill\n",
				"### c1 (without_skill)\n\n- Failed: check without_skill\n",
			},
			absent: []string{"### c1\n", "### c1: gates and judges\n"},
		},
		{
			name:    "single configuration",
			results: []CaseResult{failed("with_skill")},
			want:    []string{"### c1: gates and judges\n", "### c1\n"},
			absent:  []string{"(with_skill)"},
		},
		{
			name:    "no configuration recorded",
			results: []CaseResult{failed("")},
			want:    []string{"### c1: gates and judges\n", "### c1\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "report.md")
			input := Input{SkillName: "test", CaseResults: tt.results}
			if err := (&MarkdownReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(string(data), want) {
					t.Errorf("report missing %q:\n%s", want, data)
				}
			}
			for _, absent := range tt.absent {
				if strings.Contains(string(data), absent) {
					t.Errorf("report contains %q:\n%s", absent, data)
				}
			}
		})
	}
}

func TestMarkdownReporter_EscapesTableCells(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.md")
	input := sampleInput()
	input.CaseResults = []CaseResult{
		{
			CaseID:     "case|pipe",
			Title:      "Title with | pipe\nand newline",
			Status:     judge.StatusPass,
			DurationMs: 1200,
			Turns:      2,
		},
	}

	r := &MarkdownReporter{OutputPath: path}
	if err := r.Write(context.Background(), input); err != nil {
		t.Fatalf("MarkdownReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read markdown file: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, `case\|pipe`) {
		t.Fatalf("case id pipe was not escaped:\n%s", content)
	}
	if !strings.Contains(content, `Title with \| pipe and newline`) {
		t.Fatalf("title was not normalized and escaped:\n%s", content)
	}
}

func TestMarkdownReporter_OmitsEmptyMetadataLines(t *testing.T) {
	tests := []struct {
		name    string
		engine  string
		model   string
		want    string
		notWant string
	}{
		{
			name:    "engine only",
			engine:  "codex",
			want:    "- **Engine**: codex",
			notWant: "- **Model**:",
		},
		{
			name:    "model only",
			model:   "gpt-5",
			want:    "- **Model**: gpt-5",
			notWant: "- **Engine**:",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "report.md")
			input := sampleInput()
			input.EngineName = tc.engine
			input.ModelName = tc.model

			r := &MarkdownReporter{OutputPath: path}
			if err := r.Write(context.Background(), input); err != nil {
				t.Fatalf("MarkdownReporter.Write failed: %v", err)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read markdown file: %v", err)
			}
			content := string(data)
			if !strings.Contains(content, tc.want) {
				t.Fatalf("markdown missing %q:\n%s", tc.want, content)
			}
			if strings.Contains(content, tc.notWant) {
				t.Fatalf("markdown should omit empty metadata line %q:\n%s", tc.notWant, content)
			}
		})
	}
}

func TestMarkdownReporter_DistinguishesRequestedAppliedAndObservedModel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "report.md")
	input := sampleInput()
	input.RequestedConfiguration = &AgentConfiguration{
		Role: "runner", Engine: "qoder-cli", Protocol: "qoder", Provider: "dashscope", Model: "qwen3.6-plus", Version: "1.2.3",
	}
	input.AppliedConfiguration = &AgentConfiguration{
		Role: "runner", Engine: "qoder-cli", Protocol: "qoder",
	}
	input.ObservedConfiguration = &AgentConfiguration{Version: "1.2.4"}
	if err := (&MarkdownReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatalf("MarkdownReporter.Write failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read markdown file: %v", err)
	}
	content := string(data)
	for _, want := range []string{
		"- **Protocol**: qoder",
		"- **Requested Model**: dashscope/qwen3.6-plus",
		"- **Applied Model**: none (delegated to local/default selection)",
		"- **Observed Model**: unknown",
		"- **Requested Version**: 1.2.3",
		"- **Observed Version**: 1.2.4",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("markdown missing %q:\n%s", want, content)
		}
	}
}

func TestMarkdownReporter_EscapesHTML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.md")
	input := sampleInput()
	input.SkillName = "<details>hidden</details>"
	input.CaseResults = []CaseResult{
		{
			CaseID:     "case-html",
			Title:      "<summary>toggle</summary>",
			Status:     judge.StatusFail,
			DurationMs: 1200,
			Turns:      1,
			Grading: &judge.Result{
				Status: judge.StatusFail,
				AssertionResults: []judge.AssertionResult{
					{Text: "<script>alert(1)</script>", Passed: false, Evidence: "<!-- hide report -->"},
				},
			},
		},
	}

	r := &MarkdownReporter{OutputPath: path}
	if err := r.Write(context.Background(), input); err != nil {
		t.Fatalf("MarkdownReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read markdown file: %v", err)
	}
	content := string(data)
	for _, bad := range []string{"<details>", "<summary>", "<script>", "<!--"} {
		if strings.Contains(content, bad) {
			t.Fatalf("markdown should not contain raw HTML marker %q:\n%s", bad, content)
		}
	}
	for _, want := range []string{"&lt;details&gt;hidden&lt;/details&gt;", "&lt;script&gt;alert(1)&lt;/script&gt;", "&lt;!-- hide report --&gt;"} {
		if !strings.Contains(content, want) {
			t.Fatalf("markdown missing escaped HTML %q:\n%s", want, content)
		}
	}
}

func TestMarkdownReporter_OmitsEmptyFailureDetails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.md")
	input := sampleInput()
	input.CaseResults = []CaseResult{
		{
			CaseID:     "pass-only",
			Title:      "Passing case",
			Status:     judge.StatusPass,
			DurationMs: 500,
			Turns:      1,
		},
	}

	r := &MarkdownReporter{OutputPath: path}
	if err := r.Write(context.Background(), input); err != nil {
		t.Fatalf("MarkdownReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read markdown file: %v", err)
	}
	if strings.Contains(string(data), "Failure and Error Details") {
		t.Fatalf("all-pass markdown should omit failure details:\n%s", string(data))
	}
}

// ---------------------------------------------------------------------------
// Input helpers
// ---------------------------------------------------------------------------

func TestInput_OverallPassRate(t *testing.T) {
	in := sampleInput()
	rate := in.OverallPassRate()
	// 1 pass out of 4 total = 0.25
	if rate != 0.25 {
		t.Fatalf("expected 0.25, got %f", rate)
	}
}

func TestInput_OverallPassRate_Empty(t *testing.T) {
	in := Input{}
	if in.OverallPassRate() != 0 {
		t.Fatal("empty input should return 0")
	}
}

// benchmarkModeInput simulates a benchmark run (benchmark.enabled: true)
// where every with_skill case passes but the without_skill baseline fails
// for half of them. Aggregate statistics must reflect only with_skill.
func benchmarkModeInput() Input {
	return Input{
		SkillName: "code-review",
		CaseResults: []CaseResult{
			{CaseID: "case-1", Status: judge.StatusPass, Configuration: "with_skill"},
			{CaseID: "case-1", Status: judge.StatusFail, Configuration: "without_skill"},
			{CaseID: "case-2", Status: judge.StatusPass, Configuration: "with_skill"},
			{CaseID: "case-2", Status: judge.StatusFail, Configuration: "without_skill"},
		},
	}
}

func TestInput_OverallPassRate_IgnoresWithoutSkillBaseline(t *testing.T) {
	in := benchmarkModeInput()
	// Both with_skill cases passed; the without_skill baseline failures must
	// not drag the rate below 100%.
	if rate := in.OverallPassRate(); rate != 1.0 {
		t.Fatalf("expected OverallPassRate to ignore without_skill baseline failures, got %f", rate)
	}
}

func TestInput_PrimaryCaseResults_PrefersWithSkill(t *testing.T) {
	in := benchmarkModeInput()
	primary := in.PrimaryCaseResults()
	if len(primary) != 2 {
		t.Fatalf("expected 2 de-duplicated cases, got %d", len(primary))
	}
	for _, cr := range primary {
		if cr.Configuration != "with_skill" {
			t.Fatalf("expected primary result to be with_skill for case %s, got %q", cr.CaseID, cr.Configuration)
		}
		if cr.Status != judge.StatusPass {
			t.Fatalf("expected primary result PASS for case %s, got %s", cr.CaseID, cr.Status)
		}
	}
}

func TestInput_PrimaryCaseResults_PrefersExactWithSkill(t *testing.T) {
	in := Input{
		CaseResults: []CaseResult{
			{CaseID: "case-1", Status: judge.StatusFail, Configuration: "unexpected"},
			{CaseID: "case-1", Status: judge.StatusPass, Configuration: "with_skill"},
			{CaseID: "case-1", Status: judge.StatusError, Configuration: "another-unexpected"},
		},
	}

	primary := in.PrimaryCaseResults()
	if len(primary) != 1 {
		t.Fatalf("expected 1 de-duplicated case, got %d", len(primary))
	}
	if primary[0].Configuration != "with_skill" {
		t.Fatalf("expected exact with_skill result to take priority, got %q", primary[0].Configuration)
	}
}

func TestInput_PrimaryCaseResults_FallsBackToBaselineWhenNoWithSkill(t *testing.T) {
	in := Input{
		CaseResults: []CaseResult{
			{CaseID: "case-1", Status: judge.StatusFail, Configuration: "without_skill"},
		},
	}
	primary := in.PrimaryCaseResults()
	if len(primary) != 1 || primary[0].Configuration != "without_skill" {
		t.Fatalf("expected fallback to the only available (without_skill) result, got %#v", primary)
	}
}

func TestJUnitReporter_BenchmarkMode_ExcludesBaselineFromFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.xml")
	r := &JUnitReporter{OutputPath: path}

	if err := r.Write(context.Background(), benchmarkModeInput()); err != nil {
		t.Fatalf("JUnitReporter.Write failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read junit file: %v", err)
	}
	var suites junitTestSuites
	if err := xml.Unmarshal(data, &suites); err != nil {
		t.Fatalf("unmarshal junit XML: %v", err)
	}
	if len(suites.Suites) != 1 {
		t.Fatalf("expected 1 test suite, got %d", len(suites.Suites))
	}
	suite := suites.Suites[0]

	// 2 cases, both with_skill passing; without_skill baseline failures must
	// not inflate tests/failures counts.
	if suite.Tests != 2 {
		t.Fatalf("expected tests=2 (de-duplicated per case), got %d", suite.Tests)
	}
	if suite.Failures != 0 {
		t.Fatalf("expected failures=0 (baseline failures excluded), got %d", suite.Failures)
	}
}

func TestInput_TotalDuration(t *testing.T) {
	in := sampleInput()
	d := in.TotalDuration()
	if d != 4*time.Minute+5*time.Second {
		t.Fatalf("expected 4m5s, got %v", d)
	}
}

func TestHTMLReporter_PreservesSkipReason(t *testing.T) {
	t.Parallel()
	const reason = "post-condition not met"
	input := Input{CaseResults: []CaseResult{{
		CaseID: "skipped", Status: judge.StatusSkip, Grading: judge.NewSkipResult(reason, 1, 2),
	}}}
	data, err := (&HTMLReporter{}).buildTemplateData(input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data.EmbeddedDataJSON), `"skip_reason":"`+reason+`"`) {
		t.Fatalf("embedded case grading lost skip reason %q", reason)
	}
}

func TestHTMLReporter_PreservesSkippedAssertions(t *testing.T) {
	t.Parallel()
	grading := judge.NewResult([]judge.AssertionResult{{Text: "gate failed"}, {Text: "judge not run", Skipped: true}}, 1, 1)
	data, err := (&HTMLReporter{}).buildTemplateData(Input{CaseResults: []CaseResult{{CaseID: "gate", Status: judge.StatusFail, Grading: grading}}})
	if err != nil {
		t.Fatal(err)
	}
	var embedded embeddedReportData
	if err := json.Unmarshal([]byte(data.EmbeddedDataJSON), &embedded); err != nil {
		t.Fatal(err)
	}
	assertions := embedded.Cases[0].Grading.Expectations
	if len(assertions) != 2 || assertions[0].Skipped || !assertions[1].Skipped {
		t.Fatalf("assertions=%+v", assertions)
	}
	if embedded.Cases[0].Grading.Summary.Total != 2 {
		t.Fatal("skipped assertion lost from denominator")
	}
}

func TestHTMLReporter_RendersSkippedAssertions(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report renderer")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", `
 const assert = require('node:assert/strict');
 const vm = require('node:vm');
 const template = require('node:fs').readFileSync(0, 'utf8');
 const start = template.indexOf('function renderCaseGrading(c)');
 const end = template.indexOf('function toggleGrades()', start);
 const context = {esc: text => text};
 vm.createContext(context);
 vm.runInContext(template.slice(start, end), context);
 const mixed = context.renderGradingBlock({summary: {passed: 1, failed: 2, total: 3, pass_rate: 1/3}, expectations: [
  {text: 'passed check', passed: true},
  {text: 'failed check', passed: false},
  {text: 'skipped check', passed: false, skipped: true}
 ]});
 assert.match(mixed, /1 passed, 1 failed, 1 skipped of 3/);
 assert.match(mixed, /a-pass[^<]*<[^>]*><span>passed check/);
 assert.match(mixed, /a-fail[^<]*<[^>]*><span>failed check/);
 assert.match(mixed, /a-skip[^<]*SKIP<[^>]*><span>skipped check/);
 const skipped = context.renderGradingBlock({summary: {passed: 0, failed: 1, total: 1, pass_rate: 0}, expectations: [{text: 'unexecuted', passed: false, skipped: true}]});
 assert.match(skipped, /0 passed, 0 failed, 1 skipped of 1/);
 const skippedCase = context.renderCaseGrading({grading: {summary: {passed: 0, failed: 0, total: 0, pass_rate: 0}, expectations: [], skip_reason: 'precondition unmet'}});
 assert.match(skippedCase, /precondition unmet/);
 const legacy = context.renderGradingBlock({summary: {passed: 0, failed: 1, total: 1, pass_rate: 0}, expectations: [{text: 'executed', passed: false}]});
 assert.match(legacy, /0 passed, 1 failed of 1/);
 assert.doesNotMatch(legacy, /a-skip/);
 `)
	cmd.Stdin = strings.NewReader(htmlTemplate)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("renderer: %v\n%s", err, output)
	}
}

func TestMarkdownReporter_DistinguishesSkippedAssertions(t *testing.T) {
	t.Parallel()
	grading := judge.NewResult([]judge.AssertionResult{
		{Text: "satisfied criterion", Passed: true},
		{Text: "evaluated failure", Evidence: "check failed"},
		{Text: "unexecuted criterion", Skipped: true, Evidence: "expect gate failed"},
	}, 1, 1)
	input := Input{SkillName: "test", CaseResults: []CaseResult{
		{CaseID: "legacy", Status: judge.StatusFail, Grading: grading},
		{CaseID: "grouped", Status: judge.StatusFail, JudgeResults: []judge.Outcome{{ID: "quality", Status: judge.StatusFail, Result: grading}}},
	}}
	path := filepath.Join(t.TempDir(), "report.md")
	if err := (&MarkdownReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"- Failed: evaluated failure", "- Skipped: unexecuted criterion", "  - PASS: satisfied criterion", "  - FAIL: evaluated failure", "  - SKIP: unexecuted criterion", "Evidence: expect gate failed"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("report missing %q: %s", want, data)
		}
	}
	if strings.Contains(string(data), "Failed: unexecuted criterion") {
		t.Fatal("skipped assertion mislabeled as failed")
	}
}

func TestHTMLReporter_BenchmarkCaseErrors(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report renderer")
	}
	path := filepath.Join(t.TempDir(), "report.html")
	if err := (&HTMLReporter{OutputPath: path}).Write(t.Context(), sampleInput()); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", `
const assert = require('node:assert/strict');
const page = require('node:fs').readFileSync(process.argv[1], 'utf8');
const elements = {};
const el = id => elements[id] ||= {style: {}, classList: {add() {}}};
const context = {
  document: {getElementById: el, querySelector() {}},
  DATA: {cases: []}, currentIndex: 0, visitedCases: {}, feedbackMap: {},
  esc: text => text, renderCompactMetrics() {}, renderResponse() {}, renderGrades() {}, updateCaseListActive() {}
};
require('node:vm').runInNewContext(page.slice(page.indexOf('function showCase('), page.indexOf('function renderCompactMetrics(')), context);
function show(c) {
  context.DATA.cases = [{id: 'sample', configuration: 'with_skill', status: c.error ? 'ERROR' : 'PASS', ...c}];
  context.showCase(0);
  return el('error-section').style.display === 'none' ? null : el('error-text').textContent;
}
const baseline = {error: 'timeout <30s>'};
assert.equal(show({baseline}), 'Without Skill: timeout <30s>');
assert.equal(show({error: 'offline', baseline}), 'With Skill: offline\nWithout Skill: timeout <30s>');
assert.equal(show({error: 'offline', baseline: {}}), 'With Skill: offline');
assert.equal(show({configuration: 'custom', error: 'offline', baseline: {}}), 'With Skill: offline');
assert.equal(show({baseline: {}}), null);
assert.equal(show({error: 'offline'}), 'offline');
`, path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("renderer: %v\n%s", err, output)
	}
}

func TestHTMLReporter_ComparisonPreservesTurnFailureEvidence(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report renderer")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", `
 const assert = require('node:assert/strict');
 const vm = require('node:vm');
 const template = require('node:fs').readFileSync(0, 'utf8');
 const elements = new Map();
 function element() {
   return {style: {}, innerHTML: '', classList: {remove() {}}, replaceChildren() {}, appendChild() {}};
 }
 const context = {
   esc: text => String(text).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;'),
   pairLabels: ['Reference', 'Compared'],
   renderResponse() {},
   document: {
     getElementById(id) { if (!elements.has(id)) elements.set(id, element()); return elements.get(id); },
     createElement: element,
     createTextNode: text => text
   }
 };
 vm.createContext(context);
 const gradesStart = template.indexOf('function renderGrades(c)');
 vm.runInContext(template.slice(gradesStart, template.indexOf('function toggleGrades()', gradesStart)), context);
 const pairStart = template.indexOf('function renderPairDetails(c)');
 vm.runInContext(template.slice(pairStart, template.indexOf('function selectComparisonRun(', pairStart)), context);
 const failed = {status: 'FAIL', turn_results: [
   {turn_number: 1, status: 'completed'},
   {turn_number: 2, status: 'failed', reason: 'Missing <required> field'}
 ]};
 const errored = {status: 'ERROR', turn_results: [
   {turn_number: 1, status: 'error', reason: 'Agent connection closed'}
 ]};
 context.renderGrades(failed);
 const normal = elements.get('grades-content').innerHTML;
 assert.match(normal, /Missing &lt;required&gt; field/);
 context.renderGrades({...failed, baseline: errored});
 assert.match(elements.get('grades-content').innerHTML, /With Skill.*Missing &lt;required&gt; field.*Without Skill.*Agent connection closed/);
 context.renderGrades({status: 'ERROR', baseline: failed});
 assert.equal(elements.get('grades-section').style.display, 'block');
 assert.match(elements.get('grades-content').innerHTML, /Without Skill.*Missing &lt;required&gt; field/);
 for (const [left, right] of [[failed, errored], [errored, failed]]) {
   context.renderPairDetails({pairLeft: left, pairRight: right});
   const html = elements.get('grades-content').innerHTML;
   const columns = html.split('<div class="config-col">').slice(1);
   assert.equal(columns.length, 2);
   for (const [i, side] of [left, right].entries()) {
     assert.match(columns[i], /post-condition/);
     assert.ok(columns[i].includes(context.renderCaseGrading(side)));
     assert.doesNotMatch(columns[i], /No grading data/);
   }
   assert.match(html, /Turn 2 post-condition/);
   assert.match(html, /Missing &lt;required&gt; field/);
   assert.match(html, /Agent connection closed/);
   assert.match(html, /1 passed, 1 failed of 2/);
 }
 const grading = {summary: {passed: 1, failed: 0, total: 1, pass_rate: 1}, expectations: [{text: 'Judge evidence', passed: true}]};
 for (const scored of [
   {...failed, grading},
   {...failed, judge_results: [{id: 'quality', type: 'rule_based', status: 'PASS', result: {summary: grading.summary, assertion_results: grading.expectations}}]}
 ]) {
   context.renderPairDetails({pairLeft: failed, pairRight: scored});
   const columns = elements.get('grades-content').innerHTML.split('<div class="config-col">').slice(1);
   assert.match(columns[0], /Missing &lt;required&gt; field/);
   assert.match(columns[1], /Judge evidence/);
   assert.doesNotMatch(columns[1], /post-condition/);
 }
 context.renderPairDetails({pairLeft: {status: 'PASS', turn_results: [{turn_number: 1, status: 'completed'}]}});
 const empty = elements.get('grades-content').innerHTML;
 assert.match(empty, /No grading data/);
 assert.match(empty, /Case absent from this run/);
 `)
	cmd.Stdin = strings.NewReader(htmlTemplate)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("renderer: %v\n%s", err, output)
	}
}

func TestHTMLReporter_TurnFailureWithSkippedJudges(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report renderer")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", `
 const assert = require('node:assert/strict');
 const vm = require('node:vm');
 const template = require('node:fs').readFileSync(0, 'utf8');
 const context = {esc: text => text.replaceAll('<', '&lt;').replaceAll('>', '&gt;')};
 const start = template.indexOf('function renderCaseGrading(c)');
 vm.runInNewContext(template.slice(start, template.indexOf('function toggleGrades()', start)), context);
 const stopped = {
   status: 'FAIL',
   turn_results: [{turn_number: 1, status: 'failed', reason: 'Missing <required> field'}],
   judge_results: ['quality', 'style'].map(id => ({
     id, type: 'rule_based', status: 'SKIP', skip_reason: 'post_condition_failed'
   }))
 };
 const html = context.renderCaseGrading(stopped);
 assert.match(html, /Turn 1 post-condition/);
 assert.match(html, /Missing &lt;required&gt; field/);
 assert.match(html, /quality \(rule_based\): SKIP.*post_condition_failed/);
 assert.match(html, /style \(rule_based\): SKIP.*post_condition_failed/);
 stopped.judge_results[0] = {id: 'quality', type: 'rule_based', status: 'PASS'};
 assert.doesNotMatch(context.renderCaseGrading(stopped), /post-condition/);
 `)
	cmd.Stdin = strings.NewReader(htmlTemplate)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("renderer: %v\n%s", err, output)
	}
}
