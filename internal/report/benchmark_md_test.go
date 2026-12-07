package report

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

func TestBenchmarkMarkdownKeepsEvidenceInOneCell(t *testing.T) {
	t.Parallel()
	bm := &AnthropicBenchmark{Runs: []BenchmarkRun{{Expectations: []AnthropicExpectation{
		{Text: "read | write", Passed: true, Evidence: "first line\nsecond | part"},
		{Text: `output matches count \| wc`, Passed: true, Evidence: `C:\tmp`},
	}}}}
	var output bytes.Buffer
	if err := WriteBenchmarkMarkdown(&output, bm); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "| read \\| write | ✅ | first line second \\| part |") {
		t.Fatalf("malformed expectation row in:\n%s", output.String())
	}
	if !strings.Contains(output.String(), `| output matches count \\\| wc | ✅ | C:\\tmp |`) {
		t.Fatalf("backslash before a pipe was lost or split the row in:\n%s", output.String())
	}
}

func TestBenchmarkMarkdownRendersInlineCodeInThreeCells(t *testing.T) {
	t.Parallel()
	bm := &AnthropicBenchmark{Runs: []BenchmarkRun{{Expectations: []AnthropicExpectation{{
		Text:     "check `C:\\tmp\\|tail`",
		Passed:   true,
		Evidence: "saw ``x`y\\|z``",
	}}}}}
	var output, rendered bytes.Buffer
	if err := WriteBenchmarkMarkdown(&output, bm); err != nil {
		t.Fatal(err)
	}
	md := goldmark.New(goldmark.WithExtensions(extension.GFM))
	if err := md.Convert(output.Bytes(), &rendered); err != nil {
		t.Fatal(err)
	}
	const row = "<tr>\n<td>check <code>C:\\tmp\\|tail</code></td>\n<td>✅</td>\n" +
		"<td>saw <code>x`y\\|z</code></td>\n</tr>"
	if !strings.Contains(rendered.String(), row) {
		t.Fatalf("expected a three-cell row with literal code contents, got:\n%s", rendered.String())
	}
}

func TestWriteBenchmarkMarkdown_WithBaseline(t *testing.T) {
	bm := &AnthropicBenchmark{
		Metadata: BenchmarkMetadata{
			SkillName:            "chinese-jokes",
			Timestamp:            "2026-04-08T15:20:00Z",
			RunsPerConfiguration: 1,
		},
		Runs: []BenchmarkRun{
			{
				EvalID: 1, EvalName: "bored-coding", Configuration: "with_skill", RunNumber: 1,
				Result: BenchmarkRunResult{PassRate: 1.0, Passed: 5, Total: 5},
				Expectations: []AnthropicExpectation{
					{Text: "empathy", Passed: true, Evidence: "shows empathy"},
				},
			},
			{
				EvalID: 1, EvalName: "bored-coding", Configuration: "without_skill", RunNumber: 1,
				Result: BenchmarkRunResult{PassRate: 0.4, Passed: 2, Failed: 3, Total: 5},
				Expectations: []AnthropicExpectation{
					{Text: "empathy", Passed: true, Evidence: "shows empathy"},
					{Text: "joke", Passed: false, Evidence: "no joke found"},
				},
			},
		},
		RunSummary: AnthropicRunSummary{
			WithSkill:    AnthropicStatSummary{PassRate: AnthropicStatValue{Mean: 1.0, StdDev: 0}},
			WithoutSkill: &AnthropicStatSummary{PassRate: AnthropicStatValue{Mean: 0.47, StdDev: 0.09}},
			Delta:        &AnthropicDelta{PassRate: "+0.53"},
		},
	}

	var buf bytes.Buffer
	if err := WriteBenchmarkMarkdown(&buf, bm); err != nil {
		t.Fatalf("WriteBenchmarkMarkdown error: %v", err)
	}

	md := buf.String()

	checks := []string{
		"# Skill Benchmark: chinese-jokes",
		"With Skill",
		"Without Skill",
		"Delta",
		"bored-coding",
		"+0.53",
	}
	for _, check := range checks {
		if !strings.Contains(md, check) {
			t.Errorf("markdown missing expected content: %q", check)
		}
	}
}

func TestWriteBenchmarkMarkdown_WithoutBaseline(t *testing.T) {
	bm := &AnthropicBenchmark{
		Metadata: BenchmarkMetadata{
			SkillName:            "test-skill",
			Timestamp:            "2026-01-01",
			RunsPerConfiguration: 1,
		},
		Runs: []BenchmarkRun{
			{
				EvalID: 1, EvalName: "test-case", Configuration: "with_skill", RunNumber: 1,
				Result: BenchmarkRunResult{PassRate: 1.0, Passed: 3, Total: 3},
			},
		},
		RunSummary: AnthropicRunSummary{
			WithSkill: AnthropicStatSummary{PassRate: AnthropicStatValue{Mean: 1.0}},
		},
	}

	var buf bytes.Buffer
	if err := WriteBenchmarkMarkdown(&buf, bm); err != nil {
		t.Fatalf("WriteBenchmarkMarkdown error: %v", err)
	}

	md := buf.String()
	if strings.Contains(md, "Without Skill") {
		t.Error("should not contain 'Without Skill' when no baseline")
	}
	if strings.Contains(md, "Delta") {
		t.Error("should not contain 'Delta' when no baseline")
	}
}

func TestWriteBenchmarkMarkdownFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "benchmark.md")

	bm := &AnthropicBenchmark{
		Metadata: BenchmarkMetadata{SkillName: "test", Timestamp: "2026-01-01", RunsPerConfiguration: 1},
		RunSummary: AnthropicRunSummary{
			WithSkill: AnthropicStatSummary{PassRate: AnthropicStatValue{Mean: 1.0}},
		},
	}

	if err := WriteBenchmarkMarkdownFile(path, bm); err != nil {
		t.Fatalf("WriteBenchmarkMarkdownFile error: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file error: %v", err)
	}
	if !strings.Contains(string(data), "# Skill Benchmark") {
		t.Error("expected markdown header")
	}
}

func TestWriteBenchmarkMarkdown_DistinguishesSkippedAssertions(t *testing.T) {
	t.Parallel()
	benchmark := &AnthropicBenchmark{Runs: []BenchmarkRun{{
		Result: BenchmarkRunResult{Passed: 1, Failed: 2, Total: 3, PassRate: 1.0 / 3},
		Expectations: []AnthropicExpectation{
			{Text: "passed check", Passed: true},
			{Text: "failed check", Evidence: "evaluated"},
			{Text: "skipped check", Skipped: true, Evidence: "expect gate failed"},
		},
	}}}
	var buf bytes.Buffer
	if err := WriteBenchmarkMarkdown(&buf, benchmark); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| passed check | ✅ |", "| failed check | ❌ | evaluated |", "| skipped check | ⏭️ SKIP | expect gate failed |", "1/3"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("benchmark missing %q: %s", want, buf.String())
		}
	}
}
