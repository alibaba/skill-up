package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/report"
)

// makeReportInput returns a minimal report.Input suitable for testing.
func makeReportInput(status judge.Status) report.Input {
	return report.Input{
		SkillName:     "test-skill",
		SchemaVersion: "v1alpha1",
		EngineName:    "test-engine",
		ModelName:     "test-model",
		StartTime:     time.Now().Add(-time.Second),
		EndTime:       time.Now(),
		CaseResults: []report.CaseResult{
			{CaseID: "case-1", Title: "Case One", Status: status, DurationMs: 500},
			{CaseID: "case-2", Title: "Case Two", Status: judge.StatusFail, DurationMs: 300},
		},
	}
}

func writeResultJSON(t *testing.T, dir string, input report.Input) string {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal result.json: %v", err)
	}
	path := filepath.Join(dir, "result.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write result.json: %v", err)
	}
	return path
}

// newReportCmd creates an isolated cobra command wired to runReport for testing.
func newReportCmd() *cobra.Command {
	cmd := &cobra.Command{RunE: runReport}
	cmd.Flags().StringArray("format", nil, "")
	cmd.Flags().String("output-dir", "", "")
	return cmd
}

func TestBenchmarkReportSummaries(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	input := makeReportInput(judge.StatusPass)
	for i := range input.CaseResults {
		input.CaseResults[i].Configuration = "with_skill"
	}
	input.CaseResults = append(input.CaseResults,
		report.CaseResult{CaseID: "case-1", Configuration: "without_skill", Status: judge.StatusFail},
		report.CaseResult{CaseID: "case-2", Configuration: "without_skill", Status: judge.StatusPass},
	)
	path := writeResultJSON(t, dir, input)
	cmd := newReportCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	if err := runReport(cmd, []string{path}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Pass rate: 50.0% (1/2 cases)") {
		t.Fatalf("report summary = %q", stdout.String())
	}
	debugCmd := newDebugReportCmd()
	debugCmd.SetErr(&stderr)
	if err := runReportDebug(debugCmd, []string{path}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "2 cases (pass_rate: 50%)") {
		t.Fatalf("debug report summary = %q", stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved report.Input
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.CaseResults) != 4 {
		t.Fatal("JSON output lost baseline results")
	}
}

// ---------------------------------------------------------------------------
// buildReporter
// ---------------------------------------------------------------------------

func TestBuildReporter_JSON(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r, path, err := buildReporter("json", dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := r.(*report.JSONReporter); !ok {
		t.Errorf("expected *report.JSONReporter, got %T", r)
	}
	if want := filepath.Join(dir, "report.json"); path != want {
		t.Errorf("path: want %s, got %s", want, path)
	}
}

func TestBuildReporter_JUnit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r, path, err := buildReporter("junit", dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := r.(*report.JUnitReporter); !ok {
		t.Errorf("expected *report.JUnitReporter, got %T", r)
	}
	if want := filepath.Join(dir, "report.xml"); path != want {
		t.Errorf("path: want %s, got %s", want, path)
	}
}

func TestBuildReporter_HTML(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r, path, err := buildReporter("html", dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := r.(*report.HTMLReporter); !ok {
		t.Errorf("expected *report.HTMLReporter, got %T", r)
	}
	if want := filepath.Join(dir, "report.html"); path != want {
		t.Errorf("path: want %s, got %s", want, path)
	}
}

func TestBuildReportCommandReporter_Markdown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r, path, err := buildReportCommandReporter("markdown", dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := r.(*report.MarkdownReporter); !ok {
		t.Errorf("expected *report.MarkdownReporter, got %T", r)
	}
	if want := filepath.Join(dir, "report.md"); path != want {
		t.Errorf("path: want %s, got %s", want, path)
	}
}

func TestBuildReporter_Unsupported(t *testing.T) {
	t.Parallel()
	_, _, err := buildReporter("csv", t.TempDir())
	if err == nil {
		t.Fatal("expected error for unsupported format, got nil")
	}
	if !strings.Contains(err.Error(), "csv") {
		t.Errorf("error should mention the unsupported format, got: %v", err)
	}
	if strings.Contains(err.Error(), "markdown") {
		t.Errorf("shared reporter error should not mention markdown, got: %v", err)
	}
}

func TestBuildReportCommandReporter_Unsupported(t *testing.T) {
	t.Parallel()
	_, _, err := buildReportCommandReporter("csv", t.TempDir())
	if err == nil {
		t.Fatal("expected error for unsupported format, got nil")
	}
	if !strings.Contains(err.Error(), "csv") {
		t.Errorf("error should mention the unsupported format, got: %v", err)
	}
	if !strings.Contains(err.Error(), "markdown") {
		t.Errorf("report command error should mention markdown as a supported format, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// countByStatus
// ---------------------------------------------------------------------------

func TestCountByStatus(t *testing.T) {
	t.Parallel()

	input := &report.Input{
		CaseResults: []report.CaseResult{
			{Status: judge.StatusPass},
			{Status: judge.StatusPass},
			{Status: judge.StatusFail},
			{Status: judge.StatusError},
		},
	}

	tests := []struct {
		status judge.Status
		want   int
	}{
		{judge.StatusPass, 2},
		{judge.StatusFail, 1},
		{judge.StatusError, 1},
		{judge.StatusSkip, 0},
	}

	for _, tc := range tests {
		got := countByStatus(input, tc.status)
		if got != tc.want {
			t.Errorf("countByStatus(%s): want %d, got %d", tc.status, tc.want, got)
		}
	}
}

func TestCountByStatus_Empty(t *testing.T) {
	t.Parallel()
	input := &report.Input{}
	if got := countByStatus(input, judge.StatusPass); got != 0 {
		t.Errorf("expected 0, got %d", got)
	}
}

// ---------------------------------------------------------------------------
// runReport
// ---------------------------------------------------------------------------

func TestRunReport_DefaultFormat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	resultPath := writeResultJSON(t, dir, makeReportInput(judge.StatusPass))

	cmd := newReportCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)

	if err := runReport(cmd, []string{resultPath}); err != nil {
		t.Fatalf("runReport error: %v", err)
	}

	// Default format is json → report.json should exist.
	if _, err := os.Stat(filepath.Join(dir, "report.json")); err != nil {
		t.Errorf("report.json not created: %v", err)
	}
	if !strings.Contains(out.String(), "report.json") {
		t.Errorf("stdout should mention report.json, got: %s", out.String())
	}
}

func TestRunReport_MultipleFormats(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	resultPath := writeResultJSON(t, dir, makeReportInput(judge.StatusPass))

	cmd := newReportCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Flags().Set("format", "json"); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	if err := cmd.Flags().Set("format", "junit"); err != nil {
		t.Fatalf("set flag: %v", err)
	}

	if err := runReport(cmd, []string{resultPath}); err != nil {
		t.Fatalf("runReport error: %v", err)
	}

	for _, f := range []string{"report.json", "report.xml"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s not created: %v", f, err)
		}
	}
}

func TestRunReport_MarkdownFormat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	resultPath := writeResultJSON(t, dir, makeReportInput(judge.StatusPass))

	cmd := newReportCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Flags().Set("format", "markdown"); err != nil {
		t.Fatalf("set flag: %v", err)
	}

	if err := runReport(cmd, []string{resultPath}); err != nil {
		t.Fatalf("runReport error: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "report.md")); err != nil {
		t.Errorf("report.md not created: %v", err)
	}
	if !strings.Contains(out.String(), "report.md") {
		t.Errorf("stdout should mention report.md, got: %s", out.String())
	}
}

func TestRunReport_MarkdownSkipReasons(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	input := makeReportInput(judge.StatusPass)
	input.CaseResults = []report.CaseResult{
		{CaseID: "paired", Configuration: "with_skill", Status: judge.StatusPass},
		{
			CaseID: "paired", Configuration: "without_skill", Status: judge.StatusSkip,
			Grading: &judge.Result{SkipReason: new("missing <file>\nfor step 2")},
		},
		{CaseID: "unknown", Status: judge.StatusSkip},
		{CaseID: "blank", Status: judge.StatusSkip, Grading: &judge.Result{SkipReason: new(" ")}},
	}
	cmd := newReportCmd()
	cmd.SetOut(&bytes.Buffer{})
	if err := cmd.Flags().Set("format", "markdown"); err != nil {
		t.Fatal(err)
	}
	if err := runReport(cmd, []string{writeResultJSON(t, dir, input)}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := "## Skip Reasons\n\n- paired (without_skill): missing &lt;file&gt; for step 2\n\n"
	if !strings.Contains(string(data), want) || strings.Contains(string(data), "Failure and Error Details") {
		t.Fatalf("expected only the recorded baseline skip reason in its own section:\n%s", data)
	}
}

func TestRunReport_CustomOutputDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outDir := t.TempDir()
	resultPath := writeResultJSON(t, dir, makeReportInput(judge.StatusPass))

	cmd := newReportCmd()
	cmd.SetOut(&bytes.Buffer{})
	if err := cmd.Flags().Set("output-dir", outDir); err != nil {
		t.Fatalf("set flag: %v", err)
	}

	if err := runReport(cmd, []string{resultPath}); err != nil {
		t.Fatalf("runReport error: %v", err)
	}

	if _, err := os.Stat(filepath.Join(outDir, "report.json")); err != nil {
		t.Errorf("report.json not created in output-dir: %v", err)
	}
}

func TestRunReport_OutputDirAutoCreated(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	resultPath := writeResultJSON(t, dir, makeReportInput(judge.StatusPass))

	// Use a non-existent nested directory as output-dir.
	outDir := filepath.Join(t.TempDir(), "nested", "reports")

	cmd := newReportCmd()
	cmd.SetOut(&bytes.Buffer{})
	if err := cmd.Flags().Set("output-dir", outDir); err != nil {
		t.Fatalf("set flag: %v", err)
	}

	if err := runReport(cmd, []string{resultPath}); err != nil {
		t.Fatalf("runReport error: %v", err)
	}

	if _, err := os.Stat(filepath.Join(outDir, "report.json")); err != nil {
		t.Errorf("report.json not created in auto-created output-dir: %v", err)
	}
}

func TestRunReport_MissingFile(t *testing.T) {
	t.Parallel()
	cmd := newReportCmd()
	cmd.SetOut(&bytes.Buffer{})

	err := runReport(cmd, []string{"/nonexistent/result.json"})
	if err == nil {
		t.Fatal("expected error for missing file, got nil")
	}
}

func TestRunReport_InvalidJSON(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	badPath := filepath.Join(dir, "result.json")
	if err := os.WriteFile(badPath, []byte("not-json{"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := newReportCmd()
	cmd.SetOut(&bytes.Buffer{})

	err := runReport(cmd, []string{badPath})
	if err == nil {
		t.Fatal("expected error for invalid JSON, got nil")
	}
}

func TestRunReport_UnsupportedFormat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	resultPath := writeResultJSON(t, dir, makeReportInput(judge.StatusPass))

	cmd := newReportCmd()
	cmd.SetOut(&bytes.Buffer{})
	if err := cmd.Flags().Set("format", "pdf"); err != nil {
		t.Fatalf("set flag: %v", err)
	}

	err := runReport(cmd, []string{resultPath})
	if err == nil {
		t.Fatal("expected error for unsupported format, got nil")
	}
}

func TestReportInvalidFormatLeavesEarlierReportIntact(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	input := writeResultJSON(t, dir, makeReportInput(judge.StatusPass))
	path := filepath.Join(dir, "report.xml")
	if err := os.WriteFile(path, []byte("previous report"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newReportCmd()
	cmd.SetArgs([]string{input, "--format", "junit", "--format", "csv"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "csv") {
		t.Fatalf("report error = %v, want unsupported csv format", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "previous report" {
		t.Fatalf("invalid format list replaced the existing report (read error %v)", err)
	}
}

func TestReportInvalidFormatDoesNotCreateOutputDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	input := writeResultJSON(t, dir, makeReportInput(judge.StatusPass))
	outputDir := filepath.Join(dir, "reports")
	cmd := newReportCmd()
	cmd.SetArgs([]string{input, "--format", "junit", "--format", "csv", "--output-dir", outputDir})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "csv") {
		t.Fatalf("report error = %v, want unsupported csv format", err)
	}
	if _, err := os.Stat(outputDir); !os.IsNotExist(err) {
		t.Fatalf("output directory was created for an invalid format list (stat error %v)", err)
	}
}

func TestRunReport_SummaryOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	input := makeReportInput(judge.StatusPass) // case-1=PASS, case-2=FAIL
	resultPath := writeResultJSON(t, dir, input)

	cmd := newReportCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)

	if err := runReport(cmd, []string{resultPath}); err != nil {
		t.Fatalf("runReport error: %v", err)
	}

	stdout := out.String()
	if !strings.Contains(stdout, "Pass rate") {
		t.Errorf("stdout should contain 'Pass rate', got: %s", stdout)
	}
}
