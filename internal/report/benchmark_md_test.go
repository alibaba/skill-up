package report

import (
	"bytes"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

// renderBenchmarkRows renders benchmark.md with GFM and returns the visible
// text of each body cell, so tests check what a reader sees, not the source.
func renderBenchmarkRows(t *testing.T, expectations ...AnthropicExpectation) [][]string {
	t.Helper()
	var output, rendered bytes.Buffer
	bm := &AnthropicBenchmark{Runs: []BenchmarkRun{{Expectations: expectations}}}
	if err := WriteBenchmarkMarkdown(&output, bm); err != nil {
		t.Fatal(err)
	}
	if err := goldmark.New(goldmark.WithExtensions(extension.GFM)).Convert(output.Bytes(), &rendered); err != nil {
		t.Fatal(err)
	}
	body := rendered.String()
	body = body[strings.LastIndex(body, "<tbody>"):strings.LastIndex(body, "</tbody>")]
	var rows [][]string
	for _, row := range strings.Split(body, "<tr>")[1:] {
		var cells []string
		for _, cell := range strings.Split(row, "<td>")[1:] {
			cell, _, _ = strings.Cut(cell, "</td>")
			cells = append(cells, html.UnescapeString(htmlTag.ReplaceAllString(cell, "")))
		}
		rows = append(rows, cells)
	}
	t.Logf("markdown:\n%s", output.String())
	return rows
}

var htmlTag = regexp.MustCompile(`<[^>]*>`)

func renderBenchmarkHTML(t *testing.T, text string) string {
	t.Helper()
	var output, rendered bytes.Buffer
	bm := &AnthropicBenchmark{Runs: []BenchmarkRun{{Expectations: []AnthropicExpectation{{Text: text, Passed: true}}}}}
	if err := WriteBenchmarkMarkdown(&output, bm); err != nil {
		t.Fatal(err)
	}
	if err := goldmark.New(goldmark.WithExtensions(extension.GFM)).Convert(output.Bytes(), &rendered); err != nil {
		t.Fatal(err)
	}
	return rendered.String()
}

func TestBenchmarkMarkdownCellsShowTheirTextInThreeCells(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, text, evidence   string
		wantText, wantEvidence string
	}{
		{"pipes and newlines", "read | write", "first line\nsecond | part", "read | write", "first line second | part"},
		{"regex escaped pipe", `output matches count \| wc`, `C:\tmp and a\\|b`, `output matches count \| wc`, `C:\tmp and a\\|b`},
		{"code span with backslash and pipe", "check `C:\\tmp\\|tail`", "saw ``x`y\\|z``", `check C:\tmp\|tail`, "saw x`y\\|z"},
		{"code span with HTML characters", "runs `make 2>&1 | tee out`", "`<b>&amp;</b>`", "runs make 2>&1 | tee out", "<b>&amp;</b>"},
		{"existing Markdown escapes", `\*literal asterisks*`, "a \\_b\\_ \\`not code`", "*literal asterisks*", "a _b_ `not code`"},
		{"empty evidence", "-", "", "-", ""},
		{"backtick in a link destination", "[notes](a`b) `C:\\tmp\\|tail`", "see `x|y` and [log](c`d)", "notes C:\\tmp\\|tail", "see x|y and log"},
		{"links", `see [guide](docs.md "setup steps")`, "[notes](<setup notes.md>) [log](a`b) `make 2>&1`", "see guide", "notes log make 2>&1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rows := renderBenchmarkRows(t, AnthropicExpectation{Text: tt.text, Passed: true, Evidence: tt.evidence})
			want := []string{tt.wantText, "✅", tt.wantEvidence}
			if len(rows) != 1 || !slices.Equal(rows[0], want) {
				t.Fatalf("rendered rows = %q, want one row %q", rows, want)
			}
			for _, cell := range []string{tt.text, tt.evidence} {
				if want := strings.Count(cell, "]("); want > 0 {
					if got := strings.Count(renderBenchmarkHTML(t, cell), `href="`); got != want {
						t.Fatalf("%q renders %d links, want %d", cell, got, want)
					}
				}
			}
		})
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

func TestWriteBenchmarkMarkdown_RunErrors(t *testing.T) {
	t.Parallel()
	bm := &AnthropicBenchmark{Runs: []BenchmarkRun{
		{EvalName: "crash", Configuration: "without_skill", Result: BenchmarkRunResult{Errors: 1}},
		{
			EvalName: "partial", Configuration: "with_skill",
			Result:       BenchmarkRunResult{Errors: 1, Passed: 1, Total: 1, PassRate: 1},
			Expectations: []AnthropicExpectation{{Text: "first check", Passed: true}},
		},
		{EvalName: "failed", Configuration: "with_skill", Result: BenchmarkRunResult{Failed: 1, Total: 1}},
	}}
	var buf bytes.Buffer
	if err := WriteBenchmarkMarkdown(&buf, bm); err != nil {
		t.Fatal(err)
	}
	md := buf.String()
	for _, want := range []string{
		"### crash (without_skill)\n\n- **Status**: ERROR\n\n",
		"### partial (with_skill)\n\n- **Status**: ERROR\n- **Pass Rate**: 100% (1/1)",
		"| first check | ✅ |",
		"### failed (with_skill)\n\n- **Pass Rate**: 0% (0/1)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("benchmark missing %q:\n%s", want, md)
		}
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
