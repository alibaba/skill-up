package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/evaluator"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/report"
)

const testObservedVersion = "1.2.3"

func TestNewRunner(t *testing.T) {
	evalCfg := &config.EvalConfig{
		Judge: config.JudgeConfig{Type: "rule_based"},
	}
	r := NewRunner(evalCfg, nil, nil, credential.ResolvedAgentConfig{})
	if r == nil {
		t.Fatal("expected non-nil runner")
	}
}

func TestRunner_InitWorkspace(t *testing.T) {
	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})

	tmpDir := t.TempDir()
	err := r.InitWorkspace(tmpDir, "test-skill", 1)
	if err != nil {
		t.Fatalf("InitWorkspace failed: %v", err)
	}
	if r.workspace == nil {
		t.Fatal("expected non-nil workspace")
	}

	// Verify iteration dir path is set correctly
	iterDir := r.workspace.IterationDir()
	if iterDir == "" {
		t.Error("expected non-empty iteration dir")
	}
}

func TestRunner_SetupWorkspacePreservesArtifactsWhenCancelled(t *testing.T) {
	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})
	tmpDir := t.TempDir()
	artifactPath := filepath.Join(tmpDir, "iteration-1", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(artifactPath), 0o755); err != nil {
		t.Fatalf("create iteration directory: %v", err)
	}
	if err := os.WriteFile(artifactPath, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := r.setupWorkspace(ctx, tmpDir, "test-skill", 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("setupWorkspace error = %v, want context.Canceled", err)
	}
	if data, readErr := os.ReadFile(artifactPath); readErr != nil || string(data) != "keep" {
		t.Fatalf("artifact changed after cancelled setup: data=%q err=%v", data, readErr)
	}
}

func TestEvaluatePlanRejectsReportOverlapBeforeDeletion(t *testing.T) {
	t.Parallel()

	externalWorkspace := t.TempDir()
	reportRoot := filepath.Join(externalWorkspace, "reports")
	keepPath := filepath.Join(reportRoot, "iteration-1", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(keepPath), 0o755); err != nil {
		t.Fatalf("create existing report directory: %v", err)
	}
	if err := os.WriteFile(keepPath, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})
	plan := ExecutionPlan{
		WorkspaceDir: reportRoot,
		TaskPlan: evaluator.BuildPlan([]*config.CaseConfig{{
			ID:    "case-1",
			Title: "Case 1",
		}}, 1, 1, []string{evaluator.ConfigurationWithSkill}),
	}
	_, err := r.EvaluatePlan(context.Background(), plan, &runnerTestAgent{}, EvaluateOptions{WorkspaceDir: externalWorkspace})
	if err == nil || !strings.Contains(err.Error(), "overlaps external workspace") {
		t.Fatalf("EvaluatePlan error = %v, want overlap rejection", err)
	}
	if data, readErr := os.ReadFile(keepPath); readErr != nil || string(data) != "keep" {
		t.Fatalf("sentinel changed after rejected plan: data=%q err=%v", data, readErr)
	}
}

func TestValidateExternalWorkspaceOutputRejectsEitherOverlapDirection(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	iteration := evaluator.IterationPlan{Number: 1}
	tests := []struct {
		name      string
		workspace string
		output    string
		wantError bool
	}{
		{name: "reports inside workspace", workspace: filepath.Join(root, "project"), output: filepath.Join(root, "project", "reports"), wantError: true},
		{name: "workspace is iteration directory", workspace: filepath.Join(root, "reports", "iteration-1"), output: filepath.Join(root, "reports"), wantError: true},
		{name: "disjoint", workspace: filepath.Join(root, "project"), output: filepath.Join(root, "reports")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			plan := ExecutionPlan{WorkspaceDir: tt.output, TaskPlan: evaluator.Plan{Iterations: []evaluator.IterationPlan{iteration}}}
			err := validateExternalWorkspaceOutput(plan, tt.workspace)
			if (err != nil) != tt.wantError {
				t.Fatalf("validateExternalWorkspaceOutput() error = %v, wantError %t", err, tt.wantError)
			}
		})
	}
}

func TestValidateExternalWorkspaceOutputRejectsFilesystemAlias(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	workspace := filepath.Join(root, "project")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	workspaceAlias := filepath.Join(root, "project-alias")
	if err := os.Symlink(workspace, workspaceAlias); err != nil {
		t.Fatal(err)
	}
	plan := ExecutionPlan{
		WorkspaceDir: filepath.Join(workspaceAlias, "reports"),
		TaskPlan:     evaluator.Plan{Iterations: []evaluator.IterationPlan{{Number: 1}}},
	}
	if err := validateExternalWorkspaceOutput(plan, workspace); err == nil {
		t.Fatal("validateExternalWorkspaceOutput() accepted an output path aliased inside the workspace")
	}

	caseAlias := filepath.Join(root, "PROJECT")
	if _, err := os.Stat(caseAlias); err == nil {
		casePlan := ExecutionPlan{
			WorkspaceDir: filepath.Join(caseAlias, "case-reports"),
			TaskPlan:     evaluator.Plan{Iterations: []evaluator.IterationPlan{{Number: 1}}},
		}
		if err := validateExternalWorkspaceOutput(casePlan, workspace); err == nil {
			t.Fatal("validateExternalWorkspaceOutput() accepted a case-insensitive output alias inside the workspace")
		}
	}
}

func TestRunner_WriteResults_WithSkillOnly(t *testing.T) {
	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})

	tmpDir := t.TempDir()
	err := r.InitWorkspace(tmpDir, "test-skill", 1)
	if err != nil {
		t.Fatalf("InitWorkspace failed: %v", err)
	}

	results := []evaluator.EvalResult{
		{
			CaseID:   "case-1",
			CaseName: "Test Case 1",
			Prompt:   "Do something",
			Status:   judge.StatusPass,
			SessionResult: &agent.SessionResult{
				FinalMessage: "Done",
				DurationMs:   1500,
				Turns:        1,
			},
			TurnsTotal:    1,
			Configuration: "with_skill",
			Grading: &judge.Result{
				Status: judge.StatusPass,
				AssertionResults: []judge.AssertionResult{
					{Text: "output correct", Passed: true, Evidence: "matched"},
				},
				Summary: judge.ResultSummary{Passed: 1, Failed: 0, Total: 1, PassRate: 1.0},
			},
		},
	}

	err = r.WriteResults(context.Background(), results, "test-skill", "/path/to/skill", 1, []string{"html"}, time.Time{}, time.Time{})
	if err != nil {
		t.Fatalf("WriteResults failed: %v", err)
	}

	iterDir := r.workspace.IterationDir()

	// Check grading.json
	gradingPath := filepath.Join(iterDir, "case-1", "with_skill", "grading.json")
	if _, err := os.Stat(gradingPath); os.IsNotExist(err) {
		t.Errorf("grading.json not created: %s", gradingPath)
	}

	// Check eval_metadata.json
	metaPath := filepath.Join(iterDir, "case-1", "eval_metadata.json")
	if _, err := os.Stat(metaPath); os.IsNotExist(err) {
		t.Errorf("eval_metadata.json not created: %s", metaPath)
	}

	// Check response.md
	responsePath := filepath.Join(iterDir, "case-1", "with_skill", "outputs", "response.md")
	if _, err := os.Stat(responsePath); os.IsNotExist(err) {
		t.Errorf("response.md not created: %s", responsePath)
	}
	responseData, _ := os.ReadFile(responsePath)
	if string(responseData) != "Done\n" {
		t.Errorf("unexpected response content: %q", string(responseData))
	}

	// Check benchmark.json
	bmPath := filepath.Join(iterDir, "benchmark.json")
	if _, err := os.Stat(bmPath); os.IsNotExist(err) {
		t.Errorf("benchmark.json not created: %s", bmPath)
	}
	bmData, _ := os.ReadFile(bmPath)
	var bm report.AnthropicBenchmark
	if err := json.Unmarshal(bmData, &bm); err != nil {
		t.Errorf("invalid benchmark.json: %v", err)
	}

	// Check benchmark.md
	bmMDPath := filepath.Join(iterDir, "benchmark.md")
	if _, err := os.Stat(bmMDPath); os.IsNotExist(err) {
		t.Errorf("benchmark.md not created: %s", bmMDPath)
	}

	// Check report.html (requested via format)
	reportPath := filepath.Join(iterDir, "report.html")
	if _, err := os.Stat(reportPath); os.IsNotExist(err) {
		t.Errorf("report.html not created: %s", reportPath)
	}
}

func TestRunner_WriteResults_WithBaseline(t *testing.T) {
	r := NewRunner(&config.EvalConfig{Benchmark: config.BenchmarkConfig{Enabled: true}}, nil, nil, credential.ResolvedAgentConfig{})

	tmpDir := t.TempDir()
	err := r.InitWorkspace(tmpDir, "test-skill", 1)
	if err != nil {
		t.Fatalf("InitWorkspace failed: %v", err)
	}

	results := []evaluator.EvalResult{
		{
			CaseID:   "case-1",
			CaseName: "Test Case",
			Prompt:   "Do something",
			Status:   judge.StatusPass,
			SessionResult: &agent.SessionResult{
				FinalMessage: "Done with skill",
				DurationMs:   1200,
				Turns:        1,
			},
			TurnsTotal:    1,
			Configuration: "with_skill",
			Grading: &judge.Result{
				Status:           judge.StatusPass,
				AssertionResults: []judge.AssertionResult{{Text: "c1", Passed: true, Evidence: "ok"}},
				Summary:          judge.ResultSummary{Passed: 1, Total: 1, PassRate: 1.0},
			},
		},
		{
			CaseID:   "case-1",
			CaseName: "Test Case",
			Prompt:   "Do something",
			Status:   judge.StatusFail,
			SessionResult: &agent.SessionResult{
				FinalMessage: "Done without skill",
				DurationMs:   2000,
				Turns:        1,
			},
			TurnsTotal:    1,
			Configuration: "without_skill",
			Grading: &judge.Result{
				Status:           judge.StatusFail,
				AssertionResults: []judge.AssertionResult{{Text: "c1", Passed: false, Evidence: "nope"}},
				Summary:          judge.ResultSummary{Failed: 1, Total: 1, PassRate: 0.0},
			},
		},
	}

	err = r.WriteResults(context.Background(), results, "test-skill", "/path/to/skill", 1, nil, time.Time{}, time.Time{})
	if err != nil {
		t.Fatalf("WriteResults failed: %v", err)
	}

	iterDir := r.workspace.IterationDir()

	// Check both with_skill and without_skill directories exist
	withDir := filepath.Join(iterDir, "case-1", "with_skill")
	withoutDir := filepath.Join(iterDir, "case-1", "without_skill")

	if _, err := os.Stat(filepath.Join(withDir, "grading.json")); os.IsNotExist(err) {
		t.Error("with_skill grading.json not created")
	}
	if _, err := os.Stat(filepath.Join(withoutDir, "grading.json")); os.IsNotExist(err) {
		t.Error("without_skill grading.json not created")
	}
}

func TestRunner_WriteResults_BenchmarkCountsErroredRuns(t *testing.T) {
	r := NewRunner(&config.EvalConfig{Benchmark: config.BenchmarkConfig{Enabled: true}}, nil, nil, credential.ResolvedAgentConfig{})
	if err := r.InitWorkspace(t.TempDir(), "test-skill", 1); err != nil {
		t.Fatalf("InitWorkspace failed: %v", err)
	}

	tests := []struct {
		name          string
		configuration string
		status        judge.Status
		grading       *judge.Result
		wantErrors    int
	}{
		{name: "passed", configuration: "with_skill", status: judge.StatusPass, grading: &judge.Result{Status: judge.StatusPass, Summary: judge.ResultSummary{Passed: 1, Total: 1, PassRate: 1}}},
		{name: "failed", configuration: "with_skill", status: judge.StatusFail, grading: &judge.Result{Status: judge.StatusFail, Summary: judge.ResultSummary{Failed: 1, Total: 1}}},
		{name: "skipped", configuration: "with_skill", status: judge.StatusSkip},
		{name: "judge error", configuration: "with_skill", status: judge.StatusError, grading: &judge.Result{Status: judge.StatusError}, wantErrors: 1},
		{name: "agent crash", configuration: "without_skill", status: judge.StatusError, wantErrors: 1},
	}
	results := make([]evaluator.EvalResult, 0, len(tests))
	for _, tt := range tests {
		results = append(results, evaluator.EvalResult{
			CaseID:        tt.name,
			CaseName:      tt.name,
			Status:        tt.status,
			SessionResult: &agent.SessionResult{},
			Configuration: tt.configuration,
			Grading:       tt.grading,
		})
	}

	if err := r.WriteResults(context.Background(), results, "test-skill", "/path/to/skill", 1, nil, time.Time{}, time.Time{}); err != nil {
		t.Fatalf("WriteResults failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(r.workspace.IterationDir(), "benchmark.json"))
	if err != nil {
		t.Fatalf("read benchmark.json: %v", err)
	}
	var bm report.AnthropicBenchmark
	if err := json.Unmarshal(data, &bm); err != nil {
		t.Fatalf("unmarshal benchmark.json: %v", err)
	}
	got := make(map[string]int, len(bm.Runs))
	for _, run := range bm.Runs {
		got[run.EvalName] = run.Result.Errors
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if errorCount, ok := got[tt.name]; !ok || errorCount != tt.wantErrors {
				t.Errorf("errors = %d (run present: %t), want %d", errorCount, ok, tt.wantErrors)
			}
		})
	}
}

func TestRunner_WriteResults_UsesStderrWhenFinalMessageEmpty(t *testing.T) {
	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})

	tmpDir := t.TempDir()
	err := r.InitWorkspace(tmpDir, "test-skill", 1)
	if err != nil {
		t.Fatalf("InitWorkspace failed: %v", err)
	}

	results := []evaluator.EvalResult{
		{
			CaseID:   "case-error",
			CaseName: "Errored Case",
			Prompt:   "Do something risky",
			Status:   judge.StatusError,
			SessionResult: &agent.SessionResult{
				Stderr:     "agent failed: boom",
				DurationMs: 500,
				Turns:      1,
			},
			TurnsTotal:    1,
			Configuration: "with_skill",
			Error:         os.ErrInvalid,
		},
	}

	err = r.WriteResults(context.Background(), results, "test-skill", "/path/to/skill", 1, nil, time.Time{}, time.Time{})
	if err != nil {
		t.Fatalf("WriteResults failed: %v", err)
	}

	iterDir := r.workspace.IterationDir()
	responsePath := filepath.Join(iterDir, "case-error", "with_skill", "outputs", "response.md")
	responseData, err := os.ReadFile(responsePath)
	if err != nil {
		t.Fatalf("read response.md: %v", err)
	}
	if string(responseData) != "agent failed: boom\n" {
		t.Fatalf("unexpected response content: %q", string(responseData))
	}

	resultPath := filepath.Join(iterDir, "result.json")
	resultData, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read result.json: %v", err)
	}

	var reportResult report.Input
	if err := json.Unmarshal(resultData, &reportResult); err != nil {
		t.Fatalf("unmarshal result.json: %v", err)
	}
	if len(reportResult.CaseResults) != 1 {
		t.Fatalf("expected 1 report result, got %d", len(reportResult.CaseResults))
	}
	if reportResult.CaseResults[0].Response != "agent failed: boom" {
		t.Fatalf("unexpected report response: %q", reportResult.CaseResults[0].Response)
	}
}

func TestRunner_WriteResults_EvalMetadataKeepsAssertionsWhenOneConfigurationErrors(t *testing.T) {
	graded := func(configuration string) evaluator.EvalResult {
		return evaluator.EvalResult{
			CaseID:        "case-1",
			CaseName:      "Test Case",
			Prompt:        "Do something",
			Status:        judge.StatusPass,
			SessionResult: &agent.SessionResult{FinalMessage: "Done"},
			Configuration: configuration,
			Grading: &judge.Result{
				Status:           judge.StatusPass,
				AssertionResults: []judge.AssertionResult{{Text: "output correct", Passed: true, Evidence: "matched"}},
				Summary:          judge.ResultSummary{Passed: 1, Total: 1, PassRate: 1.0},
			},
		}
	}
	errored := func(configuration string) evaluator.EvalResult {
		return evaluator.EvalResult{
			CaseID:        "case-1",
			CaseName:      "Test Case",
			Prompt:        "Do something",
			Status:        judge.StatusError,
			SessionResult: &agent.SessionResult{Stderr: "agent failed"},
			Configuration: configuration,
			Error:         errors.New("agent failed"),
		}
	}
	tests := []struct {
		name    string
		results []evaluator.EvalResult
	}{
		{name: "baseline errors", results: []evaluator.EvalResult{graded("with_skill"), errored("without_skill")}},
		{name: "with_skill errors", results: []evaluator.EvalResult{errored("with_skill"), graded("without_skill")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRunner(&config.EvalConfig{Benchmark: config.BenchmarkConfig{Enabled: true}}, nil, nil, credential.ResolvedAgentConfig{})
			if err := r.InitWorkspace(t.TempDir(), "test-skill", 1); err != nil {
				t.Fatalf("InitWorkspace failed: %v", err)
			}
			if err := r.WriteResults(context.Background(), tt.results, "test-skill", "/path/to/skill", 1, nil, time.Time{}, time.Time{}); err != nil {
				t.Fatalf("WriteResults failed: %v", err)
			}

			data, err := os.ReadFile(filepath.Join(r.workspace.CaseDir("case-1"), "eval_metadata.json"))
			if err != nil {
				t.Fatalf("read eval_metadata.json: %v", err)
			}
			var got report.EvalMetadata
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("unmarshal eval_metadata.json: %v", err)
			}
			want := report.EvalMetadata{EvalName: "Test Case", Prompt: "Do something", Assertions: []string{"output correct"}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("eval_metadata.json = %+v, want %+v", got, want)
			}
		})
	}
}

func TestRunner_WriteResults_DoesNotUseStderrOnSuccessfulEmptyResponse(t *testing.T) {
	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})

	tmpDir := t.TempDir()
	err := r.InitWorkspace(tmpDir, "test-skill", 1)
	if err != nil {
		t.Fatalf("InitWorkspace failed: %v", err)
	}

	results := []evaluator.EvalResult{
		{
			CaseID:   "case-success",
			CaseName: "Successful Empty Response",
			Prompt:   "Do something quiet",
			Status:   judge.StatusPass,
			SessionResult: &agent.SessionResult{
				Stderr:     "warning: harmless progress log",
				DurationMs: 200,
				Turns:      1,
				ExitCode:   0,
			},
			TurnsTotal:    1,
			Configuration: "with_skill",
		},
	}

	err = r.WriteResults(context.Background(), results, "test-skill", "/path/to/skill", 1, nil, time.Time{}, time.Time{})
	if err != nil {
		t.Fatalf("WriteResults failed: %v", err)
	}

	iterDir := r.workspace.IterationDir()
	responsePath := filepath.Join(iterDir, "case-success", "with_skill", "outputs", "response.md")
	responseData, err := os.ReadFile(responsePath)
	if err != nil {
		t.Fatalf("read response.md: %v", err)
	}
	if string(responseData) != "\n" {
		t.Fatalf("unexpected response content: %q", string(responseData))
	}

	resultPath := filepath.Join(iterDir, "result.json")
	resultData, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read result.json: %v", err)
	}

	var reportResult report.Input
	if err := json.Unmarshal(resultData, &reportResult); err != nil {
		t.Fatalf("unmarshal result.json: %v", err)
	}
	if len(reportResult.CaseResults) != 1 {
		t.Fatalf("expected 1 report result, got %d", len(reportResult.CaseResults))
	}
	if reportResult.CaseResults[0].Response != "" {
		t.Fatalf("expected empty report response, got %q", reportResult.CaseResults[0].Response)
	}
}

func TestBuildReportInput_EngineAndModelPopulated(t *testing.T) {
	now := time.Now()
	end := now.Add(30 * time.Second)

	evalCfg := &config.EvalConfig{
		SchemaVersion: "v1alpha1",
		Engine: config.EngineConfig{
			Name: "claude_code",
			Model: config.ModelConfig{
				Provider: "anthropic",
				Name:     "claude-sonnet-4-6",
			},
		},
	}

	grouped := map[string]*caseResults{
		"case-1": {
			withSkill: &evaluator.EvalResult{
				CaseID:   "case-1",
				CaseName: "Test",
				Status:   judge.StatusPass,
				SessionResult: &agent.SessionResult{
					DurationMs:   5000,
					InputTokens:  100,
					OutputTokens: 200,
					Turns:        1,
				},
				Configuration: "with_skill",
			},
		},
	}

	input := buildReportInput("my-skill", grouped, []string{"case-1"}, now, end, evalCfg, credential.ResolvedAgentConfig{})

	if input.SchemaVersion != "v1alpha1" {
		t.Errorf("SchemaVersion = %q, want %q", input.SchemaVersion, "v1alpha1")
	}
	if input.EngineName != "claude_code" {
		t.Errorf("EngineName = %q, want %q", input.EngineName, "claude_code")
	}
	if input.ModelName != "anthropic/claude-sonnet-4-6" {
		t.Errorf("ModelName = %q, want %q", input.ModelName, "anthropic/claude-sonnet-4-6")
	}
	if !input.StartTime.Equal(now) {
		t.Errorf("StartTime = %v, want %v", input.StartTime, now)
	}
	if !input.EndTime.Equal(end) {
		t.Errorf("EndTime = %v, want %v", input.EndTime, end)
	}
	if input.TotalTokens != 300 {
		t.Errorf("TotalTokens = %d, want 300", input.TotalTokens)
	}
	if input.SkillName != "my-skill" {
		t.Errorf("SkillName = %q, want %q", input.SkillName, "my-skill")
	}
}

func TestBuildReportInput_ModelNameVariants(t *testing.T) {
	tests := []struct {
		name     string
		evalCfg  *config.EvalConfig
		wantName string
	}{
		{
			name: "provider and model",
			evalCfg: &config.EvalConfig{
				Engine: config.EngineConfig{
					Name:  "codex",
					Model: config.ModelConfig{Provider: "openai", Name: "gpt-4"},
				},
			},
			wantName: "openai/gpt-4",
		},
		{
			name: "model only",
			evalCfg: &config.EvalConfig{
				Engine: config.EngineConfig{
					Name:  "codex",
					Model: config.ModelConfig{Name: "gpt-4"},
				},
			},
			wantName: "gpt-4",
		},
		{
			name: "provider only",
			evalCfg: &config.EvalConfig{
				Engine: config.EngineConfig{
					Name:  "codex",
					Model: config.ModelConfig{Provider: "openai"},
				},
			},
			wantName: "",
		},
		{
			name:     "empty engine",
			evalCfg:  &config.EvalConfig{},
			wantName: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grouped := map[string]*caseResults{}
			input := buildReportInput("s", grouped, nil, time.Time{}, time.Time{}, tt.evalCfg, credential.ResolvedAgentConfig{})
			if input.ModelName != tt.wantName {
				t.Errorf("ModelName = %q, want %q", input.ModelName, tt.wantName)
			}
		})
	}
}

func TestBuildReportInput_UsesResolvedRunnerIdentity(t *testing.T) {
	evalCfg := &config.EvalConfig{
		Engine: config.EngineConfig{
			Name:  "claude_code",
			Model: config.ModelConfig{Provider: "anthropic", Name: "yaml-model"},
		},
	}
	resolved := credential.ResolvedAgentConfig{
		Engine:   "codex",
		Version:  testObservedVersion,
		Provider: "dashscope",
		Model:    "qwen3.6-plus",
		BaseURL:  "https://dashscope.example.com/v1",
	}

	input := buildReportInput("s", map[string]*caseResults{}, nil, time.Time{}, time.Time{}, evalCfg, resolved)
	if input.EngineName != "codex" || input.ModelName != "dashscope/qwen3.6-plus" {
		t.Fatalf("report identity = %s/%s, want resolved codex/dashscope/qwen3.6-plus", input.EngineName, input.ModelName)
	}
	if input.RequestedConfiguration == nil || input.AppliedConfiguration == nil {
		t.Fatalf("report configurations missing: %+v", input)
	}
	if input.RequestedConfiguration.Model != "qwen3.6-plus" || input.AppliedConfiguration.Model != "qwen3.6-plus" || input.AppliedConfiguration.Protocol != "openai" {
		t.Fatalf("report requested/applied configuration = %+v / %+v", input.RequestedConfiguration, input.AppliedConfiguration)
	}
	if input.RequestedConfiguration.Version != testObservedVersion || input.AppliedConfiguration.Version != testObservedVersion {
		t.Fatalf("report requested/applied versions = %q / %q", input.RequestedConfiguration.Version, input.AppliedConfiguration.Version)
	}
	if input.ObservedConfiguration != nil {
		t.Fatalf("ObservedConfiguration = %+v, want nil without agent-reported model", input.ObservedConfiguration)
	}
}

func TestBuildReportInput_MaterializesQwenModelID(t *testing.T) {
	t.Setenv("ZCODE_API_KEY", "sk-test")

	// The credential layer splits a legacy "provider/model" reference to pick
	// credentials; the shared entry point dispatches materialization to Qwen, so
	// the machine-readable applied_configuration.model records the complete id
	// the command and the session actually use (#383, #399).
	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "qwen_code"}}
	resolved := credential.ResolveRunnerConfig(
		config.EngineConfig{Name: "qwen_code"}, nil,
		credential.CLIOverrides{Model: "zcode/GLM-5.3-Flash"},
	)

	input := buildReportInput("s", map[string]*caseResults{}, nil, time.Time{}, time.Time{}, evalCfg, resolved)
	if input.AppliedConfiguration == nil || input.AppliedConfiguration.Model != "zcode/GLM-5.3-Flash" {
		t.Fatalf("applied configuration model = %+v, want zcode/GLM-5.3-Flash", input.AppliedConfiguration)
	}
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"model":"zcode/GLM-5.3-Flash"`) {
		t.Fatalf("final JSON report missing the materialized model id:\n%s", data)
	}
}

func TestBuildReportInput_DistinguishesRequestedModelFromLocalFallback(t *testing.T) {
	t.Parallel()

	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "codex"}}
	resolved := credential.ResolvedAgentConfig{
		Role:     credential.AgentRoleRunner,
		Engine:   "codex",
		Provider: "dashscope",
		Model:    "qwen3.6-plus",
	}
	input := buildReportInput("s", map[string]*caseResults{}, nil, time.Time{}, time.Time{}, evalCfg, resolved)
	if input.ModelName != "dashscope/qwen3.6-plus" {
		t.Fatalf("ModelName = %q, want legacy requested identity", input.ModelName)
	}
	if input.RequestedConfiguration.Model != "qwen3.6-plus" || input.AppliedConfiguration.Provider != "" || input.AppliedConfiguration.Model != "" {
		t.Fatalf("report requested/applied configuration = %+v / %+v", input.RequestedConfiguration, input.AppliedConfiguration)
	}
	if input.ObservedConfiguration != nil {
		t.Fatalf("ObservedConfiguration = %+v, want nil for unobservable local fallback", input.ObservedConfiguration)
	}
}

func TestBuildReportInput_ObservesModelOnlyWhenEverySessionAgrees(t *testing.T) {
	t.Parallel()

	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "custom"}}
	resolved := credential.ResolvedAgentConfig{Role: credential.AgentRoleRunner, Engine: "custom"}
	grouped := map[string]*caseResults{
		"one": {withSkill: &evaluator.EvalResult{SessionResult: &agent.SessionResult{Model: "reported-model", Version: testObservedVersion}}},
		"two": {withSkill: &evaluator.EvalResult{SessionResult: &agent.SessionResult{Model: "reported-model", Version: testObservedVersion}}},
	}
	input := buildReportInput("s", grouped, []string{"one", "two"}, time.Time{}, time.Time{}, evalCfg, resolved)
	if input.ObservedConfiguration == nil || input.ObservedConfiguration.Model != "reported-model" || input.ObservedConfiguration.Version != testObservedVersion {
		t.Fatalf("ObservedConfiguration = %+v, want unanimous reported model and version", input.ObservedConfiguration)
	}
	if len(input.CaseResults) != 2 || input.CaseResults[0].ObservedModel != "reported-model" || input.CaseResults[0].ObservedVersion != testObservedVersion {
		t.Fatalf("case observations = %+v", input.CaseResults)
	}

	grouped["two"].withSkill.Model = ""
	input = buildReportInput("s", grouped, []string{"one", "two"}, time.Time{}, time.Time{}, evalCfg, resolved)
	if input.ObservedConfiguration == nil || input.ObservedConfiguration.Model != "" || input.ObservedConfiguration.Version != testObservedVersion {
		t.Fatalf("ObservedConfiguration = %+v, want only unanimous version", input.ObservedConfiguration)
	}

	grouped["two"].withSkill.Version = ""
	input = buildReportInput("s", grouped, []string{"one", "two"}, time.Time{}, time.Time{}, evalCfg, resolved)
	if input.ObservedConfiguration != nil {
		t.Fatalf("ObservedConfiguration = %+v, want nil for partial model and version observations", input.ObservedConfiguration)
	}
}

func TestBuildReportInput_DoesNotApplyUnsupportedVersion(t *testing.T) {
	t.Parallel()

	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "qodercli"}}
	resolved := credential.ResolvedAgentConfig{Role: credential.AgentRoleRunner, Engine: "qodercli", Version: testObservedVersion}
	input := buildReportInput("s", map[string]*caseResults{}, nil, time.Time{}, time.Time{}, evalCfg, resolved)
	if input.RequestedConfiguration.Version != testObservedVersion || input.AppliedConfiguration.Version != "" {
		t.Fatalf("report requested/applied versions = %q / %q", input.RequestedConfiguration.Version, input.AppliedConfiguration.Version)
	}
}

func TestBuildReportInput_DoesNotApplyNonExactVersion(t *testing.T) {
	t.Parallel()

	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "codex"}}
	resolved := credential.ResolvedAgentConfig{Role: credential.AgentRoleRunner, Engine: "codex", Version: "latest"}
	input := buildReportInput("s", map[string]*caseResults{}, nil, time.Time{}, time.Time{}, evalCfg, resolved)
	if input.RequestedConfiguration.Version != "latest" || input.AppliedConfiguration.Version != "" {
		t.Fatalf("report requested/applied versions = %q / %q", input.RequestedConfiguration.Version, input.AppliedConfiguration.Version)
	}
}

func TestBuildReportInput_TokenAccumulation(t *testing.T) {
	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "test"}}
	grouped := map[string]*caseResults{
		"c1": {
			withSkill: &evaluator.EvalResult{
				CaseID: "c1", Status: judge.StatusPass, Configuration: "with_skill",
				SessionResult: &agent.SessionResult{InputTokens: 100, OutputTokens: 50},
				Grading: &judge.Result{JudgeSession: &agent.SessionResult{
					DurationMs: 2000, InputTokens: 30, OutputTokens: 10,
				}},
			},
			withoutSkill: &evaluator.EvalResult{
				CaseID: "c1", Status: judge.StatusPass, Configuration: "without_skill",
				SessionResult: &agent.SessionResult{InputTokens: 80, OutputTokens: 40},
				Grading: &judge.Result{JudgeSession: &agent.SessionResult{
					DurationMs: 1500, InputTokens: 20, OutputTokens: 5,
				}},
			},
		},
		"c2": {
			withSkill: &evaluator.EvalResult{
				CaseID: "c2", Status: judge.StatusPass, Configuration: "with_skill",
				SessionResult: &agent.SessionResult{InputTokens: 200, OutputTokens: 100},
			},
		},
	}

	input := buildReportInput("s", grouped, []string{"c1", "c2"}, time.Time{}, time.Time{}, evalCfg, credential.ResolvedAgentConfig{})

	// c1: (100+50) + (80+40) = 270, c2: (200+100) = 300, total = 570
	if input.TotalTokens != 570 {
		t.Errorf("TotalTokens = %d, want 570", input.TotalTokens)
	}
	if input.JudgeTokens != 65 {
		t.Errorf("JudgeTokens = %d, want 65", input.JudgeTokens)
	}
	if input.OverallTokens != 635 {
		t.Errorf("OverallTokens = %d, want 635", input.OverallTokens)
	}
	if len(input.CaseResults) != 3 {
		t.Errorf("CaseResults count = %d, want 3", len(input.CaseResults))
	}
	if got := input.CaseResults[0]; got.JudgeDurationMs != 2000 || got.JudgeInputTokens != 30 || got.JudgeOutputTokens != 10 {
		t.Errorf("with-skill judge metrics = %#v", got)
	}
}

func TestBuildReportInput_IncludesFailedJudgeSessionMetrics(t *testing.T) {
	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "test"}}
	grouped := map[string]*caseResults{
		"judge-error": {
			withSkill: &evaluator.EvalResult{
				CaseID:        "judge-error",
				Status:        judge.StatusError,
				Configuration: "with_skill",
				SessionResult: &agent.SessionResult{
					InputTokens: 100, OutputTokens: 25,
				},
				JudgeSession: &agent.SessionResult{
					DurationMs: 2300, InputTokens: 120, OutputTokens: 30,
				},
				Error: errors.New("judge evaluation failed"),
			},
		},
	}

	input := buildReportInput("s", grouped, []string{"judge-error"}, time.Time{}, time.Time{}, evalCfg, credential.ResolvedAgentConfig{})

	if len(input.CaseResults) != 1 {
		t.Fatalf("CaseResults count = %d, want 1", len(input.CaseResults))
	}
	got := input.CaseResults[0]
	if got.Status != judge.StatusError {
		t.Errorf("Status = %s, want ERROR", got.Status)
	}
	if got.JudgeDurationMs != 2300 || got.JudgeInputTokens != 120 || got.JudgeOutputTokens != 30 {
		t.Errorf("failed judge metrics = %#v", got)
	}
	if input.JudgeTokens != 150 {
		t.Errorf("JudgeTokens = %d, want 150", input.JudgeTokens)
	}
	if input.OverallTokens != 275 {
		t.Errorf("OverallTokens = %d, want 275", input.OverallTokens)
	}
}

func TestBuildReportInput_RecordsRecoveredJudgeCall(t *testing.T) {
	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "test"}}
	recovery := &judge.RecoveryMetadata{Recovered: true, Reason: "agent_call_error"}
	grouped := map[string]*caseResults{
		"recovered-judge": {
			withSkill: &evaluator.EvalResult{
				CaseID:        "recovered-judge",
				Status:        judge.StatusPass,
				Configuration: "with_skill",
				SessionResult: &agent.SessionResult{},
				Grading: &judge.Result{
					Status:   judge.StatusPass,
					Recovery: recovery,
				},
			},
		},
	}

	input := buildReportInput("s", grouped, []string{"recovered-judge"}, time.Time{}, time.Time{}, evalCfg, credential.ResolvedAgentConfig{})
	if len(input.CaseResults) != 1 {
		t.Fatalf("CaseResults count = %d, want 1", len(input.CaseResults))
	}
	if input.CaseResults[0].JudgeRecovery != recovery {
		t.Fatalf("JudgeRecovery = %#v, want %#v", input.CaseResults[0].JudgeRecovery, recovery)
	}
}

func TestRunner_WriteResults_NoWorkspace(t *testing.T) {
	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})
	err := r.WriteResults(context.Background(), nil, "", "", 1, nil, time.Time{}, time.Time{})
	if err == nil {
		t.Error("expected error when workspace not initialized")
	}
}

func TestResultToBenchmarkRun_PreservesSkippedAssertions(t *testing.T) {
	t.Parallel()
	expect := &judge.ExpectResult{ConfiguredRules: []string{"must_contain"}, Failures: []judge.ExpectFailure{{Rule: "must_contain", Detail: "missing"}}}
	grading := judge.NewExpectFailureResult(expect, config.JudgeConfig{Type: "agent_judge", Criteria: []string{"one", "two"}}, judge.Input{})
	run := resultToBenchmarkRun(&evaluator.EvalResult{SessionResult: &agent.SessionResult{}, Grading: grading, Status: judge.StatusFail}, 1)
	if run.Result.Total != 3 || run.Result.PassRate != 0 || len(run.Expectations) != 3 {
		t.Fatalf("run=%+v", run)
	}
	if run.Expectations[0].Skipped || !run.Expectations[1].Skipped || !run.Expectations[2].Skipped {
		t.Fatalf("expectations=%+v", run.Expectations)
	}
}

func TestRunner_WriteResults_RejectsUnknownReportFormat(t *testing.T) {
	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})

	tmpDir := t.TempDir()
	if err := r.InitWorkspace(tmpDir, "test-skill", 1); err != nil {
		t.Fatalf("InitWorkspace failed: %v", err)
	}

	results := []evaluator.EvalResult{
		{
			CaseID:   "case-1",
			CaseName: "Test Case 1",
			Prompt:   "Do something",
			Status:   judge.StatusPass,
			SessionResult: &agent.SessionResult{
				FinalMessage: "Done",
				DurationMs:   1500,
				Turns:        1,
			},
			TurnsTotal:    1,
			Configuration: "with_skill",
			Grading: &judge.Result{
				Status: judge.StatusPass,
				AssertionResults: []judge.AssertionResult{
					{Text: "output correct", Passed: true, Evidence: "matched"},
				},
				Summary: judge.ResultSummary{Passed: 1, Failed: 0, Total: 1, PassRate: 1.0},
			},
		},
	}

	err := r.WriteResults(context.Background(), results, "test-skill", "/path/to/skill", 1, []string{"bogus"}, time.Time{}, time.Time{})
	if err == nil {
		t.Fatal("WriteResults() accepted an unsupported report format")
	}
	if want := `unsupported report format "bogus"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("WriteResults() error = %v, want it to contain %q", err, want)
	}
}
