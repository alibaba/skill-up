package evaluator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/report"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

// Integration tests for the named-metrics path through the real evaluator: a
// script judge is executed as a child process by executeCase, its
// invocation-bound result file is collected, and the resulting envelope reaches
// the grouped outcome and the derived group state.

func TestRegradeAvailabilityReportsStoredRunInputs(t *testing.T) {
	stored := report.Input{CaseResults: []report.CaseResult{
		{CaseID: "c1", Configuration: "with_skill", Response: "final message", Execution: &judge.ExecutionMetadata{}},
		{CaseID: "c1", Configuration: "without_skill", TurnResults: []report.CaseTurnResult{{TurnNumber: 1, Response: "turn output"}}},
		{CaseID: "c2", Configuration: "with_skill"},
	}}
	got := stored.RegradeAvailability()
	if len(got) != 3 {
		t.Fatalf("availability entries = %d, want 3", len(got))
	}
	if got[0].CaseID != "c1" || got[0].Configuration != "with_skill" || !got[0].TranscriptAvailable || !got[0].ExitCodeAvailable {
		t.Fatalf("stored entry with response and execution = %+v", got[0])
	}
	if got[1].CaseID != "c1" || got[1].Configuration != "without_skill" || !got[1].TranscriptAvailable || got[1].ExitCodeAvailable {
		t.Fatalf("turn-only entry = %+v", got[1])
	}
	if got[2].CaseID != "c2" || got[2].TranscriptAvailable || got[2].ExitCodeAvailable {
		t.Fatalf("empty entry = %+v", got[2])
	}
}

func metricsScript(t *testing.T, dir string, body string) string {
	t.Helper()
	name := "score.sh"
	if goruntime.GOOS == windowsGOOS {
		name = "score.ps1"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}

const (
	posixScore = `#!/bin/sh
cat > "$EVAL_METRICS_RESULT_PATH" <<JSON
{"schema_version":1,"invocation_id":"$EVAL_METRICS_INVOCATION_ID","metrics":[{"metric_id":"correctness","availability":"AVAILABLE","value":0,"evidence":["zero is valid"]},{"metric_id":"completeness","availability":"AVAILABLE","value":0.75,"evidence":["ok"]}]}
JSON
echo "scored"
exit 0
`
	powershellScore = "$body = '{\"schema_version\":1,\"invocation_id\":\"' + $env:EVAL_METRICS_INVOCATION_ID + '\",\"metrics\":[{\"metric_id\":\"correctness\",\"availability\":\"AVAILABLE\",\"value\":0,\"evidence\":[\"zero is valid\"]},{\"metric_id\":\"completeness\",\"availability\":\"AVAILABLE\",\"value\":0.75,\"evidence\":[\"ok\"]}]}'\n" +
		"Set-Content -LiteralPath $env:EVAL_METRICS_RESULT_PATH -Value $body\nWrite-Output scored\nexit 0\n"
)

// longWaitPosix and longWaitWindows outlive the judge timeout so a later cancellation
// or deadline lands while the member is still running.
const (
	longWaitPosix   = "#!/bin/sh\nsleep 5\nexit 0\n"
	longWaitWindows = "Start-Sleep -Seconds 5\nexit 0\n"
)

// scoreThenWaitBody emits valid scores and then outlives the judge deadline, so
// a collected result must survive the stop.
func scoreThenWaitBody() string {
	if goruntime.GOOS == windowsGOOS {
		return strings.Replace(powershellScore, "Write-Output scored\nexit 0", "Write-Output scored\nStart-Sleep -Seconds 6\nexit 0", 1)
	}
	return strings.Replace(posixScore, "echo \"scored\"\nexit 0", "echo \"scored\"\nsleep 6\nexit 0", 1)
}

func scoreRegistry() []config.MetricConfig {
	return []config.MetricConfig{{ID: "correctness", Required: true}, {ID: "completeness"}}
}

// newScratchRuntime builds a none runtime on a path the test removes best-effort,
// so a lingering Windows grandchild cannot block harness cleanup.
func newScratchRuntime(t *testing.T, dir string) runtime.Runtime {
	t.Helper()
	rt, err := runtime.NewRuntime(runtime.Config{Type: "none", WorkspaceDir: dir})
	if err != nil {
		t.Fatalf("new runtime: %v", err)
	}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func newScriptRuntime(t *testing.T) runtime.Runtime {
	t.Helper()
	rt, err := runtime.NewRuntime(runtime.Config{Type: "none", WorkspaceDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new runtime: %v", err)
	}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

// metricsScratchDir allocates a workspace outside the directory tree the test
// harness removes itself. On Windows the runtime kills only the direct child, so
// the timed-out script's own wait keeps this directory as its working directory
// until it exits long after the test finished; POSIX process-group kill removes
// it right away, where cleanup succeeds. Leaving it is a harness cost, not a
// verdict: harness cleanup of that path would otherwise fail the test after
// every assertion passed.
func metricsScratchDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "skill-up-metrics-scratch-*") //nolint:usetesting // t.TempDir() cannot own a workspace a killed child still holds
	if err != nil {
		t.Fatalf("scratch dir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Logf("scratch workspace %s still held by the timed-out script, left for the OS temp cleaner: %v", dir, err)
		}
	})
	return dir
}

func TestExecuteCaseSingleScriptJudgePersistsMetrics(t *testing.T) {
	dir := t.TempDir()
	script := metricsScript(t, dir, pick(posixScore, powershellScore))
	limit := 30
	member := config.JudgeConfig{
		ID: "scorer", Type: "script", ScriptPath: script,
		TimeoutSeconds: &limit, Metrics: scoreRegistry(),
	}
	ag := &mockAgent{name: "test", output: "done"}
	outputDir := t.TempDir()
	e := newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: outputDir,
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	rt := newScriptRuntime(t)
	result := e.executeCase(context.Background(), &config.CaseConfig{ID: "m1", Input: config.Input{Prompt: "hello"}}, "with_skill", rt, nil)
	assertSingleScriptMetricPersistence(t, result)
}

func assertSingleScriptMetricPersistence(t *testing.T, result EvalResult) {
	t.Helper()
	if result.Status != judge.StatusPass {
		t.Fatalf("status = %s, want PASS (%v)", result.Status, result.Error)
	}
	env := singleScriptMetricEnvelope(t, result)
	assertMetricEnvelopeIdentityAndCoverage(t, env, result.Metrics)
	assertMetricValues(t, env.Metrics)
}

func singleScriptMetricEnvelope(t *testing.T, result EvalResult) *judge.MetricsEnvelope {
	t.Helper()
	if result.Grading == nil {
		t.Fatal("grading result is nil")
	}
	if result.Grading.Metrics == nil {
		t.Fatalf("expected a collected envelope, got %+v", result.Grading)
	}
	return result.Grading.Metrics
}

func assertMetricEnvelopeIdentityAndCoverage(t *testing.T, env, caseEnv *judge.MetricsEnvelope) {
	t.Helper()
	if env.JudgeID != "scorer" || caseEnv == nil || caseEnv.JudgeID != "scorer" {
		t.Fatalf("configured judge identity not retained: grading=%+v case=%+v", env, caseEnv)
	}
	if env.Coverage.Planned != 2 || env.Coverage.Available != 2 {
		t.Fatalf("coverage = %+v", env.Coverage)
	}
	if env.Quality != judge.QualityNotConfigured {
		t.Fatalf("quality = %s, want NOT_CONFIGURED (valid scores, no threshold decision)", env.Quality)
	}
}

func assertMetricValues(t *testing.T, metrics []judge.MetricResult) {
	t.Helper()
	var zero, partial bool
	for _, metric := range metrics {
		if metric.Value == nil {
			t.Fatalf("slot %s has no value", metric.MetricID)
		}
		if metric.MetricID == "correctness" && *metric.Value == 0 {
			zero = true
		}
		if metric.MetricID == "completeness" && *metric.Value == 0.75 {
			partial = true
		}
	}
	if !zero || !partial {
		t.Fatalf("collected values wrong: %+v", metrics)
	}
}

func TestExecuteCaseSingleScriptMetricContractControlsVerdict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		payload  string
		registry []config.MetricConfig
		want     judge.Status
		quality  judge.Quality
		complete judge.Completion
		coverage judge.Coverage
	}{
		{
			name:     "threshold miss fails",
			payload:  `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"correctness","availability":"AVAILABLE","value":0.4}]}`,
			registry: []config.MetricConfig{{ID: "correctness", Required: true, MinScore: new(0.7)}},
			want:     judge.StatusFail, quality: judge.QualityNotMet, complete: judge.CompletionFinished,
			coverage: judge.Coverage{Planned: 1, Available: 1},
		},
		{
			name:     "required missing is error",
			payload:  `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"optional","availability":"AVAILABLE","value":0.8}]}`,
			registry: []config.MetricConfig{{ID: "correctness", Required: true}, {ID: "optional"}},
			want:     judge.StatusError, quality: judge.QualityNotConfigured, complete: judge.CompletionIncomplete,
			coverage: judge.Coverage{Planned: 2, Available: 1, Missing: 1},
		},
		{
			name:     "malformed payload is error",
			payload:  `not-json`,
			registry: []config.MetricConfig{{ID: "correctness", Required: true}},
			want:     judge.StatusError, quality: judge.QualityNotAssessed, complete: judge.CompletionFailed,
			coverage: judge.Coverage{Planned: 1, Errored: 1},
		},
		{
			name:     "optional-only empty output remains completed",
			payload:  `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[]}`,
			registry: []config.MetricConfig{{ID: "optional"}},
			want:     judge.StatusPass, quality: judge.QualityNotAssessed, complete: judge.CompletionFinished,
			coverage: judge.Coverage{Planned: 1, Missing: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := metricsPayloadScript(t, dir, tc.payload)
			limit := 30
			member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: script, TimeoutSeconds: &limit, Metrics: tc.registry}
			e := newTestEvaluator(EvalOptions{
				Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
				EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
			})
			result := e.executeCase(context.Background(), &config.CaseConfig{ID: "metric-policy", Input: config.Input{Prompt: "hello"}}, "with_skill", newScriptRuntime(t), nil)
			if result.Status != tc.want {
				t.Fatalf("status=%s error=%v, want %s", result.Status, result.Error, tc.want)
			}
			if result.Metrics == nil || result.Metrics.Quality != tc.quality {
				t.Fatalf("metrics=%+v, want quality %s", result.Metrics, tc.quality)
			}
			if got := result.Metrics.Coverage; got.Planned != tc.coverage.Planned || got.Available != tc.coverage.Available ||
				got.Missing != tc.coverage.Missing || got.Errored != tc.coverage.Errored ||
				got.Skipped != tc.coverage.Skipped || got.NotProduced != tc.coverage.NotProduced {
				t.Fatalf("coverage = %+v, want %+v", got, tc.coverage)
			}
			if result.Execution == nil || result.Execution.Completion != tc.complete {
				t.Fatalf("execution=%+v, want completion %s", result.Execution, tc.complete)
			}
		})
	}
}

func metricsPayloadScript(t *testing.T, dir, payload string) string {
	t.Helper()
	return metricsScriptWithTail(t, dir, payload, "exit 0\n")
}

// metricsScriptWithTail writes an invocation-bound result file, then runs tail,
// which carries the script's own wait and exit status.
func metricsScriptWithTail(t *testing.T, dir, payload, tail string) string {
	t.Helper()
	if goruntime.GOOS == windowsGOOS {
		body := "$body = '" + payload + "' -replace '__INVOCATION__', $env:EVAL_METRICS_INVOCATION_ID\nSet-Content -LiteralPath $env:EVAL_METRICS_RESULT_PATH -Value $body\n" + tail
		return metricsScript(t, dir, body)
	}
	body := "#!/bin/sh\ncat > \"$EVAL_METRICS_RESULT_PATH\" <<JSON\n" + strings.ReplaceAll(payload, "__INVOCATION__", "$EVAL_METRICS_INVOCATION_ID") + "\nJSON\n" + tail
	return metricsScript(t, dir, body)
}

// scorePayload emits one AVAILABLE correctness metric with the given value.
func scorePayload(value string) string {
	return `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"correctness","availability":"AVAILABLE","value":` + value + `}]}`
}

// thresholdRegistry plans one required correctness metric with a 0.8 threshold.
func thresholdRegistry() []config.MetricConfig {
	return []config.MetricConfig{{ID: "correctness", Required: true, MinScore: new(0.8)}}
}

// outlivesDeadline waits past any judge deadline in the fixture's configuration.
func outlivesDeadline() string {
	return pick("sleep 6\nexit 0\n", "Start-Sleep -Seconds 6\nexit 0\n")
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func assertTimeoutProvenance(t *testing.T, ex *judge.ExecutionMetadata) {
	t.Helper()
	if ex == nil || ex.Cause != judge.CauseDeadlineExpiry || ex.DeadlineSource != judgeTimeoutSource ||
		ex.Timeout == nil || !ex.Timeout.Occurred {
		t.Fatalf("timeout provenance = %+v", ex)
	}
}

func assertCollectedScoreAndDecision(t *testing.T, env *judge.MetricsEnvelope, want float64, quality judge.Quality, diagnostic string) {
	t.Helper()
	if env == nil || env.Coverage.Available != 1 || len(env.Metrics) != 1 {
		t.Fatalf("metrics = %+v, want one AVAILABLE slot", env)
	}
	if env.Metrics[0].Value == nil || *env.Metrics[0].Value != want {
		t.Fatalf("collected score = %+v, want %v", env.Metrics[0], want)
	}
	if env.Quality != quality {
		t.Fatalf("quality = %s, want %s", env.Quality, quality)
	}
	if !slices.Contains(env.Diagnostics, diagnostic) {
		t.Fatalf("diagnostics = %v, want %q", env.Diagnostics, diagnostic)
	}
}

// TestExecuteCaseGroupedTimeoutBelowThresholdKeepsRetryableError reproduces the
// reported interaction: the script writes a valid below-threshold score and is
// then killed by its own deadline. Both facts are real, so both must be
// reported - but the numerical decision may not replace the execution ERROR
// that makes the case retryable as a timeout.
func TestExecuteCaseGroupedTimeoutBelowThresholdKeepsRetryableError(t *testing.T) {
	scratch := metricsScratchDir(t)
	slowDir := filepath.Join(scratch, "slow")
	if err := os.MkdirAll(slowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	two := 2
	members := []config.JudgeConfig{{
		ID: "scorer", Type: "script",
		ScriptPath:     metricsScriptWithTail(t, slowDir, scorePayload("0.2"), outlivesDeadline()),
		TimeoutSeconds: &two,
		Metrics:        thresholdRegistry(),
	}}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{ID: "timeout-threshold", Input: config.Input{Prompt: "hello"}}, "with_skill", newScratchRuntime(t, scratch), nil)

	if len(result.JudgeResults) != 1 {
		t.Fatalf("outcomes = %d", len(result.JudgeResults))
	}
	member := result.JudgeResults[0]
	assertTimeoutProvenance(t, member.Execution)
	if member.Status != judge.StatusError {
		t.Fatalf("member verdict = %s, want ERROR: a threshold miss may not downgrade an execution error", member.Status)
	}
	if result.Status != judge.StatusError {
		t.Fatalf("case verdict = %s, want ERROR", result.Status)
	}
	assertCollectedScoreAndDecision(t, member.Metrics, 0.2, judge.QualityNotMet, "threshold_not_met: correctness")
	if reason, ok := retryReasonForResult(result); !ok || reason != retryReasonTimeout {
		t.Fatalf("retry classification = %q/%v, want a retryable timeout", reason, ok)
	}
}

// TestExecuteCaseSingleTimeoutBelowThresholdKeepsLegacyVerdict covers the same
// interaction on the single-judge path, where the pre-existing script-timeout
// mapping already produced FAIL. The verdict and the compatibility counts must
// stay exactly as the execution layer reported them.
func TestExecuteCaseSingleTimeoutBelowThresholdKeepsLegacyVerdict(t *testing.T) {
	scratch := metricsScratchDir(t)
	dir := t.TempDir()
	one := 1
	member := config.JudgeConfig{
		ID: "scorer", Type: "script",
		ScriptPath:     metricsScriptWithTail(t, dir, scorePayload("0.2"), outlivesDeadline()),
		TimeoutSeconds: &one,
		Metrics:        thresholdRegistry(),
	}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{ID: "single-timeout-threshold", Input: config.Input{Prompt: "hello"}}, "with_skill", newScratchRuntime(t, scratch), nil)

	if result.Status != judge.StatusFail {
		t.Fatalf("status = %s error=%v, want the legacy timeout FAIL", result.Status, result.Error)
	}
	assertTimeoutProvenance(t, result.Execution)
	assertCollectedScoreAndDecision(t, result.Metrics, 0.2, judge.QualityNotMet, "threshold_not_met: correctness")
	want := judge.ResultSummary{Failed: 1, Total: 1}
	if result.Grading == nil || result.Grading.Summary != want {
		t.Fatalf("compatibility denominators = %+v, want %+v", result.Grading, want)
	}
}

// TestExecuteCaseNonzeroExitAfterWritingMetricsKeepsProcessFailure addresses the
// reclassification of a failed process as a missing-required-score contract
// error. The script writes a score that would clear the threshold and then exits
// 3: the file is diagnostic-only, the slots were never produced, and the verdict
// stays FAIL with cause process_exit on both paths.
func TestExecuteCaseNonzeroExitAfterWritingMetricsKeepsProcessFailure(t *testing.T) {
	payload, tail := scorePayload("0.9"), "exit 3\n"
	registry := thresholdRegistry()
	t.Run("single", func(t *testing.T) {
		dir := t.TempDir()
		limit := 30
		member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: metricsScriptWithTail(t, dir, payload, tail), TimeoutSeconds: &limit, Metrics: registry}
		e := newTestEvaluator(EvalOptions{
			Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
			EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
		})
		result := e.executeCase(context.Background(), &config.CaseConfig{ID: "exit-three", Input: config.Input{Prompt: "hello"}}, "with_skill", newScriptRuntime(t), nil)
		assertProcessFailure(t, result.Status, errorText(result.Error), result.Execution, result.Metrics)
	})
	t.Run("grouped", func(t *testing.T) {
		dir := t.TempDir()
		limit := 30
		members := []config.JudgeConfig{{ID: "scorer", Type: "script", ScriptPath: metricsScriptWithTail(t, dir, payload, tail), TimeoutSeconds: &limit, Metrics: registry}}
		e := newTestEvaluator(EvalOptions{
			Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
			EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
		})
		result := e.executeCase(context.Background(), &config.CaseConfig{ID: "exit-three-grouped", Input: config.Input{Prompt: "hello"}}, "with_skill", newScriptRuntime(t), nil)
		if len(result.JudgeResults) != 1 {
			t.Fatalf("outcomes = %d", len(result.JudgeResults))
		}
		member := result.JudgeResults[0]
		assertProcessFailure(t, member.Status, member.Error, member.Execution, member.Metrics)
		if result.Status != judge.StatusFail {
			t.Fatalf("group verdict = %s, want FAIL", result.Status)
		}
		if result.GroupCompletion != judge.CompletionFailed || result.GroupCause != judge.CauseProcessExit {
			t.Fatalf("group = %s/%s, want FAILED/process_exit", result.GroupCompletion, result.GroupCause)
		}
	})
}

func assertProcessFailure(t *testing.T, status judge.Status, errorText string, ex *judge.ExecutionMetadata, env *judge.MetricsEnvelope) {
	t.Helper()
	if status != judge.StatusFail {
		t.Fatalf("status = %s, want FAIL: an unsuccessful process outranks score validation", status)
	}
	if strings.Contains(errorText, "named metric") {
		t.Fatalf("a metric contract complaint replaced the process failure: %q", errorText)
	}
	if ex == nil || ex.Stage != judge.StageFinished || ex.Completion != judge.CompletionFailed || ex.Cause != judge.CauseProcessExit {
		t.Fatalf("execution = %+v, want FINISHED/FAILED/process_exit", ex)
	}
	if env == nil || env.Coverage.Planned != 1 || env.Coverage.NotProduced != 1 || env.Coverage.Available != 0 {
		t.Fatalf("metrics = %+v, want the planned slot NOT_PRODUCED", env)
	}
	if env.Quality != judge.QualityUnknown {
		t.Fatalf("quality = %s, want UNKNOWN for an unproduced thresholded slot", env.Quality)
	}
	if !slices.Contains(env.Diagnostics, "result_file_not_accepted") {
		t.Fatalf("diagnostics = %v, want the written file recorded as unaccepted", env.Diagnostics)
	}
}

// TestExecuteCaseMetricPolicyKeepsCompatibilityDenominators pins the agreed
// separation: a metric decision may change the verdict, but it never adds a
// compatibility assertion or a member denominator entry.
// scriptMetricMember builds one script judge whose script emits payload.
func scriptMetricMember(t *testing.T, id, payload string, registry []config.MetricConfig) config.JudgeConfig {
	t.Helper()
	limit := 30
	return config.JudgeConfig{
		ID:             id,
		Type:           "script",
		ScriptPath:     metricsPayloadScript(t, t.TempDir(), payload),
		TimeoutSeconds: &limit,
		Metrics:        registry,
	}
}

// evaluateMetricPolicyCase runs one case through the real evaluator with the
// given members: a single member takes the single-judge path, more than one the
// grouped path.
func evaluateMetricPolicyCase(t *testing.T, members []config.JudgeConfig) EvalResult {
	t.Helper()
	cfg := &config.EvalConfig{Environment: config.Environment{Type: "none"}}
	if len(members) == 1 {
		cfg.Judge = members[0]
	} else {
		list := members
		cfg.Judges = &list
	}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(), EvalCfg: cfg,
	})
	return e.executeCase(context.Background(), &config.CaseConfig{ID: "metric-denominators", Input: config.Input{Prompt: "hello"}}, "with_skill", newScriptRuntime(t), nil)
}

// TestExecuteCaseThresholdMissChangesOnlyTheVerdict pins the agreed separation:
// a configured threshold may decide the verdict, but it must not add a
// compatibility assertion or a denominator entry, because those carry #309
// arithmetic into reports and benchmark projections.
func TestExecuteCaseThresholdMissChangesOnlyTheVerdict(t *testing.T) {
	result := evaluateMetricPolicyCase(t, []config.JudgeConfig{scriptMetricMember(t, "scorer", scorePayload("0.4"), thresholdRegistry())})
	if result.Status != judge.StatusFail {
		t.Fatalf("status = %s, want FAIL", result.Status)
	}
	if result.Grading == nil {
		t.Fatal("grading is nil")
	}
	if want := (judge.ResultSummary{Passed: 1, Total: 1, PassRate: 1}); result.Grading.Summary != want {
		t.Fatalf("summary = %+v, want %+v", result.Grading.Summary, want)
	}
	assertNoMetricContractAssertion(t, result.Grading)
	if !slices.Contains(result.Metrics.Diagnostics, "threshold_not_met: correctness") {
		t.Fatalf("diagnostics = %v, want the missed threshold recorded", result.Metrics.Diagnostics)
	}
}

// TestExecuteCaseGroupedThresholdMissKeepsOneAssertionPerMember is the grouped
// counterpart: the group keeps one assertion per configured member and each
// member keeps its own script assertion alone.
func TestExecuteCaseGroupedThresholdMissKeepsOneAssertionPerMember(t *testing.T) {
	registry := thresholdRegistry()
	result := evaluateMetricPolicyCase(t, []config.JudgeConfig{
		scriptMetricMember(t, "a", scorePayload("0.4"), registry),
		scriptMetricMember(t, "b", scorePayload("0.3"), registry),
	})
	if result.Status != judge.StatusFail || len(result.JudgeResults) != 2 {
		t.Fatalf("status = %s outcomes = %d", result.Status, len(result.JudgeResults))
	}
	if result.Grading == nil || result.Grading.Summary.Total != 2 || result.Grading.Summary.Passed != 0 {
		t.Fatalf("group summary = %+v, want one assertion per member", result.Grading)
	}
	assertNoMetricContractAssertion(t, result.Grading)
	for _, member := range result.JudgeResults {
		if member.Result == nil {
			t.Fatalf("member %s has no grading", member.ID)
		}
		if want := (judge.ResultSummary{Passed: 1, Total: 1, PassRate: 1}); member.Result.Summary != want {
			t.Fatalf("member %s summary = %+v, want the script assertion alone", member.ID, member.Result.Summary)
		}
		assertNoMetricContractAssertion(t, member.Result)
	}
}

// TestExecuteCaseMetricContractErrorKeepsCompatibilityCounts applies the same
// rule to the ERROR side of the metric policy.
func TestExecuteCaseMetricContractErrorKeepsCompatibilityCounts(t *testing.T) {
	result := evaluateMetricPolicyCase(t, []config.JudgeConfig{
		scriptMetricMember(t, "scorer", `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[]}`, thresholdRegistry()),
	})
	if result.Status != judge.StatusError || result.Error == nil {
		t.Fatalf("status = %s error = %v, want ERROR with a contract reason", result.Status, result.Error)
	}
	if result.Grading == nil {
		t.Fatal("grading is nil")
	}
	if result.Grading.Summary.Total != 1 || result.Grading.Summary.Passed != 1 {
		t.Fatalf("summary = %+v, want the script assertion alone", result.Grading.Summary)
	}
	assertNoMetricContractAssertion(t, result.Grading)
}

func assertNoMetricContractAssertion(t *testing.T, result *judge.Result) {
	t.Helper()
	for _, assertion := range result.AssertionResults {
		if assertion.Text == "named metric contract" {
			t.Fatalf("metric policy injected a compatibility assertion: %+v", result.AssertionResults)
		}
	}
}

func TestExecuteCaseExpectGatePreservesSingleJudgeSlots(t *testing.T) {
	limit := 30
	member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: "unused", TimeoutSeconds: &limit, Metrics: scoreRegistry()}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "gate", Input: config.Input{Prompt: "hello"},
		Expect: config.Expect{MustContain: []string{"required text"}},
	}, "with_skill", newScriptRuntime(t), nil)
	if result.Status != judge.StatusFail || result.Metrics == nil || result.Metrics.Coverage.NotProduced != 2 {
		t.Fatalf("gate result lost planned metrics: status=%s metrics=%+v", result.Status, result.Metrics)
	}
	if result.Execution == nil || result.Execution.Stage != judge.StageNotInvoked || result.Execution.Cause != judge.CauseExpectGate {
		t.Fatalf("gate execution metadata = %+v", result.Execution)
	}
}

func TestExecuteCaseExpectGateFoldsGroupState(t *testing.T) {
	limit := 30
	members := []config.JudgeConfig{
		{ID: "a", Type: "script", ScriptPath: "unused-a", TimeoutSeconds: &limit, Metrics: scoreRegistry()},
		{ID: "b", Type: "script", ScriptPath: "unused-b", TimeoutSeconds: &limit, Metrics: scoreRegistry()},
	}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "group-gate", Input: config.Input{Prompt: "hello"},
		Expect: config.Expect{MustContain: []string{"required text"}},
	}, "with_skill", newScriptRuntime(t), nil)
	if result.Status != judge.StatusFail || result.GroupCompletion != judge.CompletionInterrupted || result.GroupCause != judge.CauseExpectGate {
		t.Fatalf("group gate state status=%s completion=%s cause=%s", result.Status, result.GroupCompletion, result.GroupCause)
	}
}

func TestExecuteCaseSingleScriptTimeoutRecordsSourceAndKeepsScores(t *testing.T) {
	dir := t.TempDir()
	script := metricsScript(t, dir, scoreThenWaitBody())
	one := 1
	member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: script, TimeoutSeconds: &one, Metrics: scoreRegistry()}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{ID: "single-timeout", Input: config.Input{Prompt: "hello"}}, "with_skill", newScratchRuntime(t, metricsScratchDir(t)), nil)
	if result.Status != judge.StatusFail || result.Metrics == nil || result.Metrics.Coverage.Available != 2 {
		t.Fatalf("timeout verdict/scores status=%s metrics=%+v", result.Status, result.Metrics)
	}
	if result.Execution == nil || result.Execution.Cause != judge.CauseDeadlineExpiry || result.Execution.DeadlineSource != judgeTimeoutSource ||
		result.Execution.Timeout == nil || !result.Execution.Timeout.Occurred {
		t.Fatalf("single timeout provenance = %+v", result.Execution)
	}
}

// TestExecuteCaseGroupedJudgeTimeoutUnderLiveCaseDeadline drives the reviewer's
// shape for real: the case knob is armed at 300s and never fires while the judge
// knob is armed at 2s and does. The member runs as a child process, emits its
// scores, and is then killed by its own deadline, so the stop must name the knob
// that expired rather than the live case deadline above it. The collected scores
// also make the outcome final, so completion is derived from them rather than from
// the stop (discussion_r4520744571).
func TestExecuteCaseGroupedJudgeTimeoutUnderLiveCaseDeadline(t *testing.T) {
	scratch := metricsScratchDir(t)
	slowDir := filepath.Join(scratch, "slow")
	if err := os.MkdirAll(slowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	slow := metricsScript(t, slowDir, scoreThenWaitBody())
	two := 2
	members := []config.JudgeConfig{
		{ID: "scorer", Type: "script", ScriptPath: slow, TimeoutSeconds: &two, Metrics: scoreRegistry()},
	}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "live-case-deadline", Input: config.Input{Prompt: "hello"},
		Constraints: config.Constraints{TimeoutSeconds: 300},
	}, "with_skill", newScratchRuntime(t, scratch), nil)

	if len(result.JudgeResults) != 1 {
		t.Fatalf("outcomes = %d", len(result.JudgeResults))
	}
	member := result.JudgeResults[0]
	assertGroupedRecoveredTimeout(t, member, result)
}

func TestExecuteCaseGroupedJudgeTimeoutBeforeCaseDeadlineDuringCleanup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pending []config.JudgeConfig
	}{
		{name: "no pending judge"},
		{name: "case deadline prevents pending judge", pending: []config.JudgeConfig{
			{ID: "pending", Type: "script", ScriptPath: "pending.sh"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := runGroupedJudgeTimeoutWithLateCaseDeadline(t, tc.pending)
			if !errors.Is(result.Error, context.DeadlineExceeded) {
				t.Fatalf("error = %v, want a deadline error", result.Error)
			}
			summary := result.Error.Error()
			if !strings.Contains(summary, "scorer:") || !strings.Contains(summary, "deadline via judge.timeout_seconds") ||
				strings.Contains(summary, "case timeout 3s via") {
				t.Errorf("summary = %q, want the scorer's own budget without a case-level timeout label", summary)
			}
			assertGroupedLateCaseTimeout(t, result.JudgeResults, 1+len(tc.pending))
			const pendingDetail = "pending: case deadline expired (deadline via case.constraints.timeout_seconds)"
			if wantPending := len(tc.pending) != 0; strings.Contains(summary, pendingDetail) != wantPending {
				t.Errorf("summary = %q, want pending judge deadline detail: %t", summary, wantPending)
			}
		})
	}
}

func TestExecuteCaseGroupedCompletedMetricErrorDoesNotRetryAsTimeout(t *testing.T) {
	members := []config.JudgeConfig{
		{ID: "scorer", Type: "script", ScriptPath: "score.sh", TimeoutSeconds: new(1), Metrics: scoreRegistry()},
	}
	var judgeDone <-chan struct{}
	rt := &mockRuntime{workspace: t.TempDir(), execFunc: func(ctx context.Context, _ string, opts runtime.ExecOptions) (runtime.ExecResult, error) {
		if path := opts.Env["EVAL_METRICS_RESULT_PATH"]; path != "" {
			judgeDone = ctx.Done()
			const template = `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"completeness","availability":"AVAILABLE","value":0.75}]}`
			payload := strings.ReplaceAll(template, "__INVOCATION__", opts.Env["EVAL_METRICS_INVOCATION_ID"])
			return runtime.ExecResult{}, os.WriteFile(path, []byte(payload), 0o600)
		}
		if judgeDone != nil {
			// The exit-zero script has already collected metrics when cleanup runs.
			<-judgeDone
		}
		return runtime.ExecResult{}, nil
	}}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "late-judge-deadline", Input: config.Input{Prompt: "hello"},
		Constraints: config.Constraints{TimeoutSeconds: 30},
	}, "with_skill", rt, nil)
	if len(result.JudgeResults) != 1 || !strings.Contains(errorText(result.Error), "required named metric unavailable: correctness") {
		t.Fatalf("outcomes = %d, error = %v, want one member with a required-metric error", len(result.JudgeResults), result.Error)
	}
	execution := result.JudgeResults[0].Execution
	if execution == nil || execution.Stage != judge.StageFinished || execution.Completion != judge.CompletionIncomplete ||
		execution.Cause != judge.CauseDeadlineExpiry || execution.DeadlineSource != judgeTimeoutSource {
		t.Fatalf("execution = %+v, want completed scoring with late judge deadline", execution)
	}
	if reason, ok := retryReasonForResult(result); !ok || reason != "error" || errors.Is(result.Error, context.DeadlineExceeded) {
		t.Fatalf("retry reason = %q (%t), error = %v, want only the metric contract error", reason, ok, result.Error)
	}
}

// deadlineAfterSnapshotContext becomes expired as its first Err call returns
// the still-live snapshot. No goroutines or timer scheduling are involved.
type deadlineAfterSnapshotContext struct {
	done chan struct{}
}

func (c *deadlineAfterSnapshotContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *deadlineAfterSnapshotContext) Done() <-chan struct{}       { return c.done }
func (c *deadlineAfterSnapshotContext) Value(any) any               { return nil }

func (c *deadlineAfterSnapshotContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		close(c.done)
		return nil
	}
}

func TestGroupedCompletedMetricErrorDeadlineAfterSnapshot(t *testing.T) {
	graded, member := collectResultMissingRequiredMetric(t, true)
	finalizeJudgeMetrics(context.Background(), &graded, member)
	if !metricsFinalized(&graded) || graded.Status != judge.StatusError || graded.Error == nil {
		t.Fatalf("expected a finalized metric contract error, got %s (%v)", graded.Status, graded.Error)
	}

	ctx := &deadlineAfterSnapshotContext{done: make(chan struct{})}
	outcome := JudgeOutcome{ID: member.ID, Status: graded.Status, Error: judgeOutcomeError(graded)}
	causes := []error{graded.Error}
	if err := applyMemberStop(ctx, &outcome, member, graded); err != nil {
		causes = append(causes, err)
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("expected the deadline to expire after the first Err read")
	}
	result := EvalResult{Status: judge.StatusError, Error: multiJudgeError([]JudgeOutcome{outcome}, causes)}
	if reason, ok := retryReasonForResult(result); !ok || reason == retryReasonTimeout || errors.Is(result.Error, context.DeadlineExceeded) {
		t.Fatalf("retry reason = %q (%t), error = %v, want only the metric contract error", reason, ok, result.Error)
	}
}

func runGroupedJudgeTimeoutWithLateCaseDeadline(t *testing.T, pending []config.JudgeConfig) EvalResult {
	t.Helper()
	members := []config.JudgeConfig{
		{ID: "scorer", Type: "script", ScriptPath: "score.sh", TimeoutSeconds: new(1), Metrics: scoreRegistry()},
	}
	members = append(members, pending...)
	var caseDone <-chan struct{}
	ag := &mockAgent{name: "test", runFunc: func(ctx context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ []transcript.Message) (*agent.SessionResult, error) {
		caseDone = ctx.Done()
		return &agent.SessionResult{FinalMessage: "done"}, nil
	}}
	scoring := false
	rt := &mockRuntime{workspace: t.TempDir(), execFunc: func(ctx context.Context, _ string, opts runtime.ExecOptions) (runtime.ExecResult, error) {
		if _, isScript := opts.Env["EVAL_EXIT_CODE"]; isScript {
			if scoring {
				t.Fatal("pending judge unexpectedly ran")
			}
			scoring = true
			<-ctx.Done()
			return runtime.ExecResult{}, ctx.Err()
		}
		if scoring {
			// The script's cleanup outlives the remaining case budget. Wait for
			// that deadline rather than guessing how long the cleanup should take.
			<-caseDone
		}
		return runtime.ExecResult{}, nil
	}}
	e := newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	return e.executeCase(context.Background(), &config.CaseConfig{
		ID: "late-case-deadline", Input: config.Input{Prompt: "hello"},
		Constraints: config.Constraints{TimeoutSeconds: 3},
	}, "with_skill", rt, nil)
}

func assertGroupedLateCaseTimeout(t *testing.T, outcomes []JudgeOutcome, wantLen int) {
	t.Helper()
	if len(outcomes) != wantLen {
		t.Fatalf("outcomes = %d, want %d", len(outcomes), wantLen)
	}
	first := outcomes[0]
	if ex := first.Execution; first.Status != judge.StatusError || ex == nil || ex.Cause != judge.CauseDeadlineExpiry || ex.DeadlineSource != judgeTimeoutSource {
		t.Fatalf("scorer status = %s, execution = %+v, want its judge deadline", first.Status, ex)
	}
	if wantLen == 2 {
		second := outcomes[1]
		if ex := second.Execution; second.Status != judge.StatusSkip || ex == nil || ex.Stage != judge.StageNotInvoked || ex.Cause != judge.CauseDeadlineExpiry || ex.DeadlineSource != caseTimeoutDeadlineSource {
			t.Fatalf("pending status = %s, execution = %+v, want it skipped by the case deadline", second.Status, ex)
		}
	}
}

// assertGroupedRecoveredTimeout keeps the two facts this shape must report at once:
// the expired knob stays attributable, and the scores collected before the kill make
// the outcome final, so completion is derived from them (#317 contract §2).
// Upstream (before #317) arms grouped script judges with TimeoutIsError=true and the
// single-judge path with false, so the same judge deadline is an ERROR verdict when
// grouped and FAIL when alone; that mapping is not revisited here.
func assertGroupedRecoveredTimeout(t *testing.T, member judge.Outcome, result EvalResult) {
	t.Helper()
	if member.Execution == nil || member.Execution.Cause != judge.CauseDeadlineExpiry ||
		member.Execution.DeadlineSource != judgeTimeoutSource {
		t.Fatalf("grouped timeout provenance = %+v", member.Execution)
	}
	if member.Execution.Timeout == nil || !member.Execution.Timeout.Occurred ||
		member.Execution.Timeout.Source != judgeTimeoutSource {
		t.Fatalf("timeout metadata = %+v", member.Execution.Timeout)
	}
	if member.Status != judge.StatusError {
		t.Fatalf("grouped member verdict = %s, want ERROR under the pre-existing strict script timeout", member.Status)
	}
	if member.Metrics == nil || member.Metrics.Coverage.Available != 2 {
		t.Fatalf("collected scores lost on stop: metrics=%+v", member.Metrics)
	}
	// INTERRUPTED is reserved for a stop that recovered no final scoring outcome.
	if member.Execution.Stage != judge.StageFinished || member.Execution.Completion != judge.CompletionFinished {
		t.Fatalf("recovered member = %s/%s, want COMPLETED/COMPLETED", member.Execution.Stage, member.Execution.Completion)
	}
	if !member.Execution.Timeout.Recovered {
		t.Fatalf("timeout metadata does not record the collected result: %+v", member.Execution.Timeout)
	}
	if result.GroupCompletion != judge.CompletionFinished || result.GroupCause != judge.CauseDeadlineExpiry {
		t.Fatalf("group = %s/%s, want COMPLETED/deadline_expiry", result.GroupCompletion, result.GroupCause)
	}
}

// recoveredTimeoutShape is one scoring result a script writes before its own
// deadline kills it, with what the contract derives from those slots. wantCoverage
// counts AVAILABLE, MISSING, ERROR and NOT_PRODUCED in that order; wantScores pins
// the exact values that must survive the stop; wantReason is the correctness slot's
// reason when it holds no usable score.
type recoveredTimeoutShape struct {
	name         string
	payload      string
	wantComplete judge.Completion
	wantQuality  judge.Quality
	wantReason   string
	wantCoverage [4]int
	wantScores   map[string]float64
}

func recoveredTimeoutShapes() []recoveredTimeoutShape {
	return []recoveredTimeoutShape{
		{
			name:         "complete valid result",
			payload:      `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"correctness","availability":"AVAILABLE","value":0.9,"evidence":["ok"]},{"metric_id":"completeness","availability":"AVAILABLE","value":0.75,"evidence":["ok"]}]}`,
			wantComplete: judge.CompletionFinished,
			wantQuality:  judge.QualityNotConfigured,
			wantCoverage: [4]int{2, 0, 0, 0},
			wantScores:   map[string]float64{"correctness": 0.9, "completeness": 0.75},
		},
		{
			name:         "required metric unavailable",
			payload:      `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"completeness","availability":"AVAILABLE","value":0.75,"evidence":["ok"]}]}`,
			wantComplete: judge.CompletionIncomplete,
			wantQuality:  judge.QualityNotConfigured,
			wantReason:   "required_metric_not_emitted",
			wantCoverage: [4]int{1, 1, 0, 0},
			wantScores:   map[string]float64{"completeness": 0.75},
		},
		{
			name:         "invalid metric beside a valid sibling",
			payload:      `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"correctness","availability":"AVAILABLE","value":"not-a-number","evidence":["ok"]},{"metric_id":"completeness","availability":"AVAILABLE","value":0.75,"evidence":["ok"]}]}`,
			wantComplete: judge.CompletionFailed,
			wantQuality:  judge.QualityNotConfigured,
			wantReason:   "invalid_value",
			wantCoverage: [4]int{1, 0, 1, 0},
			wantScores:   map[string]float64{"completeness": 0.75},
		},
		{
			name:         "no result file collected",
			wantComplete: judge.CompletionInterrupted,
			wantQuality:  judge.QualityNotAssessed,
			wantReason:   "evaluation_prevented",
			wantCoverage: [4]int{0, 0, 0, 2},
		},
		{
			name:         "payload rejected as a whole",
			payload:      `this is not json`,
			wantComplete: judge.CompletionInterrupted,
			wantQuality:  judge.QualityNotAssessed,
			wantReason:   "unparseable_payload",
			wantCoverage: [4]int{0, 0, 2, 0},
		},
		{
			name:         "result bound to another invocation",
			payload:      `{"schema_version":1,"invocation_id":"another-invocation","metrics":[{"metric_id":"correctness","availability":"AVAILABLE","value":0.9,"evidence":["ok"]}]}`,
			wantComplete: judge.CompletionInterrupted,
			wantQuality:  judge.QualityNotAssessed,
			wantReason:   "unbound_or_stale_result",
			wantCoverage: [4]int{0, 0, 2, 0},
		},
	}
}

// TestExecuteCaseRecoveredTimeoutDerivesCompletion drives both judge paths through
// the real evaluator: the script writes its result file and is then killed by its
// own deadline or the case deadline. An invocation-bound, valid payload makes the
// scoring outcome final, so completion follows the validated slots while the
// deadline, its source and the timeout metadata stay recorded and the legacy
// verdict mapping is untouched (discussion_r4520744571, contract §2). The last
// three shapes are the negative controls: nothing collected, or a payload rejected
// as a whole, is not a trustworthy final outcome and must stay INTERRUPTED.
func TestExecuteCaseRecoveredTimeoutDerivesCompletion(t *testing.T) {
	for _, tc := range recoveredTimeoutShapes() {
		t.Run("single/"+tc.name, func(t *testing.T) {
			assertRecoveredSingleTimeout(t, runRecoveredTimeoutSingle(t, tc, 1, 0), tc, judgeTimeoutSource)
		})
		t.Run("single case deadline/"+tc.name, func(t *testing.T) {
			assertRecoveredSingleTimeout(t, runRecoveredTimeoutSingle(t, tc, 3, 1), tc, caseTimeoutDeadlineSource)
		})
		t.Run("grouped/"+tc.name, func(t *testing.T) {
			assertRecoveredGroupedTimeout(t, runRecoveredTimeoutGrouped(t, tc, 2, 300), tc, judgeTimeoutSource)
		})
		t.Run("grouped case deadline/"+tc.name, func(t *testing.T) {
			assertRecoveredGroupedTimeout(t, runRecoveredTimeoutGrouped(t, tc, 3, 1), tc, caseTimeoutDeadlineSource)
		})
	}
}

func assertRecoveredGroupedTimeout(t *testing.T, result EvalResult, tc recoveredTimeoutShape, source string) {
	t.Helper()
	if len(result.JudgeResults) != 1 {
		t.Fatalf("outcomes = %d, want 1", len(result.JudgeResults))
	}
	outcome := result.JudgeResults[0]
	assertRecoveredTimeout(t, outcome.Execution, outcome.Metrics, tc, source)
	if outcome.Status != judge.StatusError {
		t.Errorf("grouped member verdict = %s, want ERROR under the pre-existing strict script timeout", outcome.Status)
	}
	if result.GroupCompletion != tc.wantComplete || result.GroupCause != judge.CauseDeadlineExpiry {
		t.Errorf("group = %s/%s, want %s/deadline_expiry", result.GroupCompletion, result.GroupCause, tc.wantComplete)
	}
}

// recoveredTimeoutMember arms a script judge that writes tc's payload and then
// outlives its deadline. An empty payload means the script never writes a result
// file at all. The workspace is one the harness does not own, because a killed
// Windows child keeps its working directory after the test finished.
func recoveredTimeoutMember(t *testing.T, tc recoveredTimeoutShape, seconds int) (config.JudgeConfig, string) {
	t.Helper()
	scratch := metricsScratchDir(t)
	dir := filepath.Join(scratch, "script")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := metricsScript(t, dir, pick(longWaitPosix, longWaitWindows))
	if tc.payload != "" {
		script = metricsScriptWithTail(t, dir, tc.payload, outlivesDeadline())
	}
	limit := seconds
	return config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: script, TimeoutSeconds: &limit, Metrics: scoreRegistry()}, scratch
}

func runRecoveredTimeoutSingle(t *testing.T, tc recoveredTimeoutShape, judgeSeconds, caseSeconds int) EvalResult {
	t.Helper()
	member, scratch := recoveredTimeoutMember(t, tc, judgeSeconds)
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	return e.executeCase(context.Background(), &config.CaseConfig{
		ID: "recovered-single", Input: config.Input{Prompt: "hello"},
		Constraints: config.Constraints{TimeoutSeconds: caseSeconds},
	}, "with_skill", newScratchRuntime(t, scratch), nil)
}

func runRecoveredTimeoutGrouped(t *testing.T, tc recoveredTimeoutShape, judgeSeconds, caseSeconds int) EvalResult {
	t.Helper()
	member, scratch := recoveredTimeoutMember(t, tc, judgeSeconds)
	members := []config.JudgeConfig{member}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	return e.executeCase(context.Background(), &config.CaseConfig{
		ID: "recovered-grouped", Input: config.Input{Prompt: "hello"},
		Constraints: config.Constraints{TimeoutSeconds: caseSeconds},
	}, "with_skill", newScratchRuntime(t, scratch), nil)
}

func assertRecoveredSingleTimeout(t *testing.T, result EvalResult, tc recoveredTimeoutShape, source string) {
	t.Helper()
	if result.Status != judge.StatusFail || result.Error != nil {
		t.Errorf("single status = %s (error=%v), want FAIL with no execution error", result.Status, result.Error)
	}
	if result.Grading == nil || result.Grading.Status != judge.StatusFail || result.Grading.ErrorReason != nil {
		t.Errorf("single grading = %+v, want the legacy timeout verdict", result.Grading)
	}
	assertRecoveredTimeout(t, result.Execution, result.Metrics, tc, source)
}

func assertRecoveredTimeout(t *testing.T, ex *judge.ExecutionMetadata, env *judge.MetricsEnvelope, tc recoveredTimeoutShape, source string) {
	t.Helper()
	assertRecoveredCompletion(t, ex, tc, source)
	assertRecoveredSlots(t, env, tc)
}

func assertRecoveredCompletion(t *testing.T, ex *judge.ExecutionMetadata, tc recoveredTimeoutShape, source string) {
	t.Helper()
	if ex == nil || ex.Cause != judge.CauseDeadlineExpiry || ex.DeadlineSource != source ||
		ex.Timeout == nil || !ex.Timeout.Occurred || ex.Timeout.Source != source {
		t.Fatalf("timeout provenance = %+v, want deadline expiry from %s", ex, source)
	}
	wantStage, wantRecovered := judge.StageFinished, true
	if tc.wantComplete == judge.CompletionInterrupted {
		// No trustworthy final outcome was obtained: the pass stays started but
		// interrupted, and nothing may claim a result was recovered.
		wantStage, wantRecovered = judge.StageStarted, false
	}
	if ex.Stage != wantStage {
		t.Errorf("execution stage = %s, want %s", ex.Stage, wantStage)
	}
	if ex.Completion != tc.wantComplete {
		t.Errorf("completion = %s, want %s", ex.Completion, tc.wantComplete)
	}
	if ex.Timeout.Recovered != wantRecovered {
		t.Errorf("timeout.recovered = %v, want %v", ex.Timeout.Recovered, wantRecovered)
	}
}

func assertRecoveredSlots(t *testing.T, env *judge.MetricsEnvelope, tc recoveredTimeoutShape) {
	t.Helper()
	if env == nil {
		t.Fatal("metrics = nil, want the planned registry materialized")
	}
	got := [4]int{env.Coverage.Available, env.Coverage.Missing, env.Coverage.Errored, env.Coverage.NotProduced}
	if got != tc.wantCoverage {
		t.Errorf("coverage = %v, want %v (available/missing/error/not_produced)", got, tc.wantCoverage)
	}
	if env.Coverage.Planned != 2 {
		t.Errorf("planned denominator = %d, want the registry count 2", env.Coverage.Planned)
	}
	if env.Quality != tc.wantQuality {
		t.Errorf("quality = %s, want %s", env.Quality, tc.wantQuality)
	}
	for _, slot := range env.Metrics {
		assertRecoveredSlot(t, slot, tc)
	}
}

func assertRecoveredSlot(t *testing.T, slot judge.MetricResult, tc recoveredTimeoutShape) {
	t.Helper()
	if want, scored := tc.wantScores[slot.MetricID]; scored {
		if slot.Availability != judge.Available || slot.Value == nil || *slot.Value != want {
			t.Errorf("collected slot %s = %s/%v, want AVAILABLE/%v", slot.MetricID, slot.Availability, slot.Value, want)
		}
		return
	}
	if slot.Availability == judge.Available || slot.Value != nil {
		t.Errorf("slot %s = %s/%v, want no usable score", slot.MetricID, slot.Availability, slot.Value)
	}
	if slot.MetricID == "correctness" && slot.Reason != tc.wantReason {
		t.Errorf("correctness reason = %q, want %q", slot.Reason, tc.wantReason)
	}
}

func TestExecuteCaseMultiJudgeDerivesGroupStateFromMembers(t *testing.T) {
	dir := t.TempDir()
	script := metricsScript(t, dir, pick(posixScore, powershellScore))
	limit := 30
	members := []config.JudgeConfig{
		{ID: "a", Type: "script", ScriptPath: script, TimeoutSeconds: &limit, Metrics: scoreRegistry()},
		{ID: "b", Type: "script", ScriptPath: script, TimeoutSeconds: &limit, Metrics: scoreRegistry()},
	}
	ag := &mockAgent{name: "test", output: "done"}
	e := newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	rt := newScriptRuntime(t)
	result := e.executeCase(context.Background(), &config.CaseConfig{ID: "multi", Input: config.Input{Prompt: "hello"}}, "with_skill", rt, nil)

	if len(result.JudgeResults) != 2 {
		t.Fatalf("outcomes = %d", len(result.JudgeResults))
	}
	for _, outcome := range result.JudgeResults {
		if outcome.Metrics == nil || outcome.Metrics.Coverage.Available != 2 {
			t.Fatalf("member %s envelope = %+v", outcome.ID, outcome.Metrics)
		}
		if outcome.Metrics.JudgeID != outcome.ID {
			t.Fatalf("member %s persisted producer identity %q, want the configured id", outcome.ID, outcome.Metrics.JudgeID)
		}
		if outcome.Execution == nil || outcome.Execution.Completion != judge.CompletionFinished ||
			outcome.Execution.Stage != judge.StageFinished {
			t.Fatalf("member %s execution = %+v", outcome.ID, outcome.Execution)
		}
	}
	if result.GroupCompletion != judge.CompletionFinished || result.GroupCause != judge.CauseNone {
		t.Fatalf("group = %s/%s, want COMPLETED/none", result.GroupCompletion, result.GroupCause)
	}
	if result.Status != judge.StatusPass {
		t.Fatalf("compat status = %s, want PASS", result.Status)
	}
}

// TestExecuteCaseParentCancellationStopsRemainingMembers drives the real
// grouped path: the first member completes and is accepted, the case context is
// cancelled while the second member is still running, so one member is
// INTERRUPTED(STARTED) and there is no third member left to invent. A cancelled
// accepted result must keep its verdict and its scores.
func TestExecuteCaseCancellationKeepsAcceptedResult(t *testing.T) {
	if goruntime.GOOS == windowsGOOS {
		// The accepted-then-cancelled ordering depends on the first member finishing
		// before the timer fires, which is not deterministic under Windows process
		// startup costs; the deterministic interruption case is covered by
		// TestExecuteCaseCancellationInterruptsRunningMember.
		t.Skip("timing-sensitive accepted-retention ordering; POSIX only")
	}
	scratch := t.TempDir()
	fastDir := filepath.Join(scratch, "fast")
	slowDir := filepath.Join(scratch, "slow")
	if err := os.MkdirAll(fastDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(slowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fast := metricsScript(t, fastDir, pick(posixScore, powershellScore))
	slow := metricsScript(t, slowDir, pick(longWaitPosix, longWaitWindows))
	five := 30
	members := []config.JudgeConfig{
		{ID: "fast", Type: "script", ScriptPath: fast, TimeoutSeconds: &five, Metrics: scoreRegistry()},
		{ID: "slow", Type: "script", ScriptPath: slow, TimeoutSeconds: &five, Metrics: scoreRegistry()},
	}
	ag := &mockAgent{name: "test", output: "done"}
	e := newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	rt := newScratchRuntime(t, scratch)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(1500 * time.Millisecond)
		cancel()
	}()
	result := e.executeCase(ctx, &config.CaseConfig{ID: "cancel", Input: config.Input{Prompt: "hello"}}, "with_skill", rt, nil)
	assertAcceptedAndInterruptedMembers(t, result)
}

func assertAcceptedAndInterruptedMembers(t *testing.T, result EvalResult) {
	t.Helper()
	if len(result.JudgeResults) != 2 {
		t.Fatalf("outcomes = %d, want 2", len(result.JudgeResults))
	}
	assertAcceptedMember(t, result.JudgeResults[0])
	assertInterruptedMember(t, result.JudgeResults[1])
	assertInterruptedGroup(t, result)
}

func assertInterruptedGroup(t *testing.T, result EvalResult) {
	t.Helper()
	if result.GroupCompletion != judge.CompletionInterrupted || result.GroupCause != judge.CauseCancellation {
		t.Fatalf("group = %s/%s, want INTERRUPTED/cancellation", result.GroupCompletion, result.GroupCause)
	}
	if result.Status != judge.StatusError {
		t.Fatalf("compat status = %s, want ERROR for an interrupted member", result.Status)
	}
}

func assertAcceptedMember(t *testing.T, member judge.Outcome) {
	t.Helper()
	if member.Execution == nil || member.Execution.Completion != judge.CompletionFinished || member.Status != judge.StatusPass {
		t.Fatalf("accepted member was not retained: status=%s execution=%+v", member.Status, member.Execution)
	}
	if member.Metrics == nil || member.Metrics.Coverage.Available != 2 {
		t.Fatalf("accepted member metrics = %+v", member.Metrics)
	}
}

func assertInterruptedMember(t *testing.T, member judge.Outcome) {
	t.Helper()
	if member.Execution == nil || member.Execution.Completion != judge.CompletionInterrupted ||
		member.Execution.Stage != judge.StageStarted || member.Execution.Cause != judge.CauseCancellation {
		t.Fatalf("interrupted member = %+v", member.Execution)
	}
	if member.Metrics == nil {
		t.Fatal("interrupted member metrics are nil")
	}
	for _, metric := range member.Metrics.Metrics {
		if metric.Availability != judge.NotProduced || metric.Value != nil {
			t.Fatalf("stopped member slot = %+v, want NOT_PRODUCED with no value", metric)
		}
	}
}

// TestRunMultipleJudgesCancellationBeforeInvocation drives the real grouped loop
// with a case context that is already cancelled, so every member takes the
// never-invoked branch: status SKIP for compatibility, INTERRUPTED completion with
// stage NOT_INVOKED, cause cancellation, and each planned slot NOT_PRODUCED.
func TestRunMultipleJudgesCancellationBeforeInvocation(t *testing.T) {
	dir := t.TempDir()
	script := metricsScript(t, dir, pick(posixScore, powershellScore))
	limit := 30
	members := []config.JudgeConfig{
		{ID: "a", Type: "script", ScriptPath: script, TimeoutSeconds: &limit, Metrics: scoreRegistry()},
		{ID: "b", Type: "script", ScriptPath: script, TimeoutSeconds: &limit, Metrics: scoreRegistry()},
	}
	observer := &SignalObserver{}
	observer.MarkSignalObserved()
	ctx, cancel := context.WithCancel(ContextWithSignalObserver(context.Background(), observer))
	cancel()
	ag := &mockAgent{name: "test", output: "done"}
	e := newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	rt := newScriptRuntime(t)
	result := &EvalResult{SessionResult: &agent.SessionResult{}, CaseID: "pending", CaseName: "pending"}
	out := e.runMultipleJudges(ctx, rt, &config.CaseConfig{ID: "pending", Input: config.Input{Prompt: "hello"}},
		"with_skill", config.JudgePlan{Judges: members, Multi: true}, 1, ag, judge.Input{CaseID: "pending"}, result)

	assertCancelledMembers(t, out)
}

func assertCancelledMembers(t *testing.T, out EvalResult) {
	t.Helper()
	if len(out.JudgeResults) != 2 {
		t.Fatalf("outcomes = %d, want 2: %s", len(out.JudgeResults), describeOutcomes(out.JudgeResults))
	}
	for _, outcome := range out.JudgeResults {
		assertCancelledMember(t, outcome)
	}
	if out.GroupCompletion != judge.CompletionInterrupted || out.GroupCause != judge.CauseCancellation {
		t.Fatalf("group = %s/%s, want INTERRUPTED/cancellation", out.GroupCompletion, out.GroupCause)
	}
	if out.Status != judge.StatusError {
		t.Fatalf("group verdict = %s, want ERROR (all_required unchanged)", out.Status)
	}
	// The #309 denominator stays put: two member assertions, neither passing.
	if out.Grading == nil || out.Grading.Summary.Total != 2 || out.Grading.Summary.Passed != 0 {
		t.Fatalf("compat grading summary = %+v", out.Grading)
	}
}

func assertCancelledMember(t *testing.T, outcome JudgeOutcome) {
	t.Helper()
	if outcome.Status != judge.StatusSkip {
		t.Fatalf("compat status = %s, want SKIP", outcome.Status)
	}
	if outcome.Execution == nil || outcome.Execution.Stage != judge.StageNotInvoked ||
		outcome.Execution.Completion != judge.CompletionInterrupted ||
		outcome.Execution.Cause != judge.CauseCancellation ||
		outcome.Execution.CancelSource != judge.CancelOSSignal {
		t.Fatalf("execution = %+v", outcome.Execution)
	}
	if outcome.Metrics == nil || outcome.Metrics.Coverage.Planned != 2 ||
		outcome.Metrics.Coverage.NotProduced != 2 {
		t.Fatalf("metrics = %+v", outcome.Metrics)
	}
	for _, metric := range outcome.Metrics.Metrics {
		if metric.Availability != judge.NotProduced || metric.Value != nil {
			t.Fatalf("slot = %+v, want NOT_PRODUCED with no value", metric)
		}
	}
	if outcome.Metrics.Quality != judge.QualityNotAssessed {
		t.Fatalf("quality = %s, want NOT_ASSESSED", outcome.Metrics.Quality)
	}
}

func describeOutcomes(outcomes []JudgeOutcome) string {
	parts := make([]string, 0, len(outcomes))
	for _, o := range outcomes {
		stage, completion, cause := "?", "?", "?"
		if o.Execution != nil {
			stage, completion, cause = string(o.Execution.Stage), string(o.Execution.Completion), string(o.Execution.Cause)
		}
		parts = append(parts, o.ID+":"+string(o.Status)+"/"+stage+"/"+completion+"/"+cause)
	}
	return strings.Join(parts, " ")
}

func pick(posix, windows string) string {
	if goruntime.GOOS == windowsGOOS {
		return windows
	}
	return posix
}

// TestExecuteCaseCancellationInterruptsRunningMember is deterministic: the case
// context is already cancelled, so the member in flight never reaches a final
// outcome. Its planned slots must read NOT_PRODUCED (never reached) rather than
// MISSING (omitted by a completed judge), while the legacy SKIP/ERROR verdict
// mapping and the member assertion denominator stay unchanged.
func TestExecuteCaseCancellationInterruptsRunningMember(t *testing.T) {
	scratch := t.TempDir()
	script := metricsScript(t, scratch, pick(posixScore, powershellScore))
	limit := 30
	members := []config.JudgeConfig{
		{ID: "only", Type: "script", ScriptPath: script, TimeoutSeconds: &limit, Metrics: scoreRegistry()},
	}
	ag := &mockAgent{name: "test", output: "done"}
	e := newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	rt := newScratchRuntime(t, scratch)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := e.executeCase(ctx, &config.CaseConfig{ID: "interrupt", Input: config.Input{Prompt: "hello"}}, "with_skill", rt, nil)

	if len(result.JudgeResults) != 1 {
		t.Fatalf("outcomes = %d", len(result.JudgeResults))
	}
	outcome := result.JudgeResults[0]
	if outcome.Execution == nil || outcome.Execution.Completion != judge.CompletionInterrupted ||
		outcome.Execution.Cause != judge.CauseCancellation {
		t.Fatalf("execution = %+v", outcome.Execution)
	}
	if outcome.Metrics == nil {
		t.Fatal("expected an envelope for the planned slots")
	}
	for _, metric := range outcome.Metrics.Metrics {
		if metric.Availability != judge.NotProduced || metric.Value != nil {
			t.Fatalf("slot = %+v, want NOT_PRODUCED with no value", metric)
		}
	}
	if outcome.Metrics.Quality != judge.QualityNotAssessed {
		t.Fatalf("quality = %s, want NOT_ASSESSED", outcome.Metrics.Quality)
	}
	if result.GroupCompletion != judge.CompletionInterrupted || result.GroupCause != judge.CauseCancellation {
		t.Fatalf("group = %s/%s", result.GroupCompletion, result.GroupCause)
	}
}

// TestExecuteCaseRelativeOutputDirStillBindsMetricsResult covers the CLI shape
// where --output-dir is relative (the flag is documented as a plain directory and
// is passed through without resolution). The injected host path is handed to the
// script, whose working directory is the case workspace, while the collector reads
// the same string from the skill-up process's working directory: both sides have to
// agree on one file or every score is lost.
func TestExecuteCaseRelativeOutputDirStillBindsMetricsResult(t *testing.T) {
	root := t.TempDir()
	scriptDir := t.TempDir()
	script := metricsScript(t, scriptDir, pick(posixScore, powershellScore))
	limit := 30
	member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: script, TimeoutSeconds: &limit, Metrics: scoreRegistry()}
	t.Chdir(root)
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: "results",
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{ID: "relative-out", Input: config.Input{Prompt: "hello"}}, "with_skill", newScriptRuntime(t), nil)
	if result.Status != judge.StatusPass || result.Metrics == nil || result.Metrics.Coverage.Available != 2 {
		written, _ := filepath.Glob(filepath.Join(root, "results", "relative-out", "with_skill", "outputs", "judge", "run", "metrics-*.json"))
		t.Fatalf("status=%s metrics=%+v: writer and reader disagreed on the result path; artifacts found under the process cwd: %v",
			result.Status, result.Metrics, written)
	}
}

// TestExecuteCaseJudgeExecutionErrorWithoutResultKeepsExecutionCause covers the
// path where the judge never produced a grading result at all (an unreadable
// script, an upload failure). Inferring "scoring reached a final outcome" turns a
// plain execution failure into a metric contract error and reports MISSING instead
// of the slots that were never produced.
func TestExecuteCaseJudgeExecutionErrorWithoutResultKeepsExecutionCause(t *testing.T) {
	limit := 30
	missing := filepath.Join(t.TempDir(), "absent.sh")
	member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: missing, TimeoutSeconds: &limit, Metrics: scoreRegistry()}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{ID: "judge-no-result", Input: config.Input{Prompt: "hello"}}, "with_skill", newScriptRuntime(t), nil)

	if result.Status != judge.StatusError {
		t.Fatalf("status = %s, want ERROR", result.Status)
	}
	if result.Execution == nil || result.Execution.Stage != judge.StageStarted ||
		result.Execution.Completion != judge.CompletionFailed || result.Execution.Cause != judge.CauseExecutionError {
		t.Fatalf("execution = %+v, want STARTED/FAILED/execution_error", result.Execution)
	}
	if result.Metrics == nil || result.Metrics.Coverage.NotProduced != 2 {
		t.Fatalf("metrics = %+v, want both planned slots NOT_PRODUCED", result.Metrics)
	}
}

// TestExecuteCaseContextStopSurvivesSkippedJudgeMaterialization checks that a case
// deadline or cancellation which stops the agent before judging keeps its real
// termination cause. Deriving the cause from the generic "agent_execution_failed"
// reason alone discards deadline/cancellation provenance for every skipped member.
func TestExecuteCaseContextStopSurvivesSkippedJudgeMaterialization(t *testing.T) {
	registry := scoreRegistry()
	blocking := &mockAgent{name: "test", runFunc: func(ctx context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ []transcript.Message) (*agent.SessionResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}

	t.Run("case deadline", func(t *testing.T) {
		members := []config.JudgeConfig{{ID: "a", Type: "script", ScriptPath: "unused-a", Metrics: registry}}
		e := newTestEvaluator(EvalOptions{
			Agent: blocking, OutputDir: t.TempDir(),
			EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
		})
		result := e.executeCase(context.Background(), &config.CaseConfig{
			ID: "deadline-skip", Input: config.Input{Prompt: "hello"},
			Constraints: config.Constraints{TimeoutSeconds: 1},
		}, "with_skill", newScriptRuntime(t), nil)
		if len(result.JudgeResults) != 1 {
			t.Fatalf("outcomes = %d", len(result.JudgeResults))
		}
		member := result.JudgeResults[0]
		if member.Execution == nil || member.Execution.Cause != judge.CauseDeadlineExpiry ||
			member.Execution.DeadlineSource != caseTimeoutDeadlineSource ||
			member.Execution.Timeout == nil || !member.Execution.Timeout.Occurred {
			t.Fatalf("member execution = %+v, want the expired case deadline", member.Execution)
		}
		if result.GroupCause != judge.CauseDeadlineExpiry {
			t.Fatalf("group cause = %s, want deadline_expiry", result.GroupCause)
		}
	})

	t.Run("cancellation with a single judge", func(t *testing.T) {
		member := config.JudgeConfig{ID: "solo", Type: "script", ScriptPath: "unused-solo", Metrics: registry}
		e := newTestEvaluator(EvalOptions{
			Agent: blocking, OutputDir: t.TempDir(),
			EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		result := e.executeCase(ctx, &config.CaseConfig{ID: "cancel-skip", Input: config.Input{Prompt: "hello"}}, "with_skill", newScriptRuntime(t), nil)
		if result.Execution == nil || result.Execution.Cause != judge.CauseCancellation {
			t.Fatalf("single execution = %+v, want cancellation", result.Execution)
		}
		if result.Metrics == nil || result.Metrics.Coverage.NotProduced != 2 {
			t.Fatalf("single metrics = %+v, want both slots NOT_PRODUCED", result.Metrics)
		}
	})
}

// TestExecuteCaseUnrelatedAgentFailureAfterContextExpiryKeepsExecutionCause checks
// the other side of the skipped-judge precedence: an unrelated engine failure must
// not be relabelled as a cancellation just because the case context expired during
// or after it. Only a failure that is itself the context stop carries that cause.
func TestExecuteCaseUnrelatedAgentFailureAfterContextExpiryKeepsExecutionCause(t *testing.T) {
	boom := errors.New("engine exploded")
	ag := &mockAgent{name: "test", runFunc: func(context.Context, runtime.Runtime, agent.ExecOptions, []transcript.Message) (*agent.SessionResult, error) {
		return nil, boom
	}}
	limit := 30
	members := []config.JudgeConfig{{ID: "a", Type: "script", ScriptPath: "unused-a", TimeoutSeconds: &limit, Metrics: scoreRegistry()}}
	e := newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := e.executeCase(ctx, &config.CaseConfig{ID: "unrelated-failure", Input: config.Input{Prompt: "hello"}}, "with_skill", newScriptRuntime(t), nil)

	if len(result.JudgeResults) != 1 {
		t.Fatalf("outcomes = %d", len(result.JudgeResults))
	}
	member := result.JudgeResults[0]
	if member.Execution == nil || member.Execution.Cause != judge.CauseExecutionError {
		t.Fatalf("member execution = %+v, want execution_error for an unrelated failure", member.Execution)
	}
	if member.Execution.Timeout != nil {
		t.Fatalf("member execution invented a timeout: %+v", member.Execution)
	}
	if member.SkipReason != "agent_execution_failed" {
		t.Fatalf("compat skip reason = %q", member.SkipReason)
	}
	if result.GroupCause != judge.CauseExecutionError {
		t.Fatalf("group cause = %s, want execution_error", result.GroupCause)
	}
}

// multiTurnStopEvaluator builds an evaluator whose resumed turns die on the case
// context, with one registry-carrying script judge planned: a multi-turn case is
// exactly where a long run is cut short by the budget, and its skipped judges have
// to record that stop rather than a generic execution error.
func multiTurnStopEvaluator(t *testing.T, runTurn func(context.Context, runtime.Runtime, agent.ExecOptions, transcript.Message, string) (*agent.SessionResult, error)) *defaultEvaluator {
	t.Helper()
	ag := &mockResumerAgent{mockAgent: mockAgent{name: "test"}, runTurnFunc: runTurn}
	members := []config.JudgeConfig{{ID: "a", Type: "script", ScriptPath: "unused-a", Metrics: scoreRegistry()}}
	return newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
}

func twoTurnCase(id string, timeoutSeconds int) *config.CaseConfig {
	return &config.CaseConfig{
		ID:          id,
		Input:       config.Input{Turns: []config.Turn{{Role: "user", Content: "first"}, {Role: "user", Content: "second"}}},
		Constraints: config.Constraints{TimeoutSeconds: timeoutSeconds},
	}
}

// onlyStoppedMember returns the planned member's skipped outcome and checks the
// parts every context stop shares: the compat reason and the registry denominator.
func onlyStoppedMember(t *testing.T, result EvalResult) JudgeOutcome {
	t.Helper()
	if len(result.JudgeResults) != 1 {
		t.Fatalf("outcomes = %d, want the one planned member", len(result.JudgeResults))
	}
	member := result.JudgeResults[0]
	if member.SkipReason != "agent_execution_failed" {
		t.Fatalf("member reason = %q, want agent_execution_failed", member.SkipReason)
	}
	if member.Metrics == nil || member.Metrics.Coverage.NotProduced != 2 {
		t.Fatalf("member metrics = %+v, want both planned slots NOT_PRODUCED", member.Metrics)
	}
	return member
}

func TestExecuteCaseMultiTurnCaseDeadlineReachesSkippedJudgeCause(t *testing.T) {
	e := multiTurnStopEvaluator(t, func(ctx context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ transcript.Message, _ string) (*agent.SessionResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	result := e.executeCase(context.Background(), twoTurnCase("multi-deadline", 1), "with_skill", newScriptRuntime(t), nil)

	member := onlyStoppedMember(t, result)
	if member.Execution == nil || member.Execution.Cause != judge.CauseDeadlineExpiry ||
		member.Execution.DeadlineSource != caseTimeoutDeadlineSource ||
		member.Execution.Timeout == nil || !member.Execution.Timeout.Occurred {
		t.Fatalf("member execution = %+v, want the expired case deadline", member.Execution)
	}
	if result.GroupCause != judge.CauseDeadlineExpiry {
		t.Fatalf("group cause = %s, want deadline_expiry", result.GroupCause)
	}
}

func TestExecuteCaseMultiTurnCancellationReachesSkippedJudgeCause(t *testing.T) {
	e := multiTurnStopEvaluator(t, func(ctx context.Context, _ runtime.Runtime, _ agent.ExecOptions, _ transcript.Message, _ string) (*agent.SessionResult, error) {
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := e.executeCase(ctx, twoTurnCase("multi-cancel", 0), "with_skill", newScriptRuntime(t), nil)

	member := onlyStoppedMember(t, result)
	if member.Execution == nil || member.Execution.Cause != judge.CauseCancellation {
		t.Fatalf("member execution = %+v, want cancellation", member.Execution)
	}
	if member.Execution.Timeout != nil {
		t.Fatalf("a cancellation must not be reported as a timeout: %+v", member.Execution)
	}
	if result.Status != judge.StatusError {
		t.Fatalf("status = %s, want ERROR", result.Status)
	}
}

// evidenceGateCase runs one evidence payload through a real child script and the
// full case lifecycle, with the opt-in evidence requirement set as asked.
func evidenceGateCase(t *testing.T, evidence string, required bool) EvalResult {
	t.Helper()
	dir := t.TempDir()
	payload := `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"correctness",` +
		`"availability":"AVAILABLE","value":1,"evidence":` + evidence + `}]}`
	limit := 30
	member := config.JudgeConfig{
		ID: "scorer", Type: "script",
		ScriptPath:     metricsPayloadScript(t, dir, payload),
		TimeoutSeconds: &limit,
		Metrics:        []config.MetricConfig{{ID: "correctness", Required: true, EvidenceRequired: required, MinScore: new(0.8)}},
	}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	return e.executeCase(context.Background(), &config.CaseConfig{
		ID: "evidence-gate", Input: config.Input{Prompt: "hello"},
	}, "with_skill", newScriptRuntime(t), nil)
}

// TestExecuteCaseEvidenceRequiredRejectsBlankEvidence drives the opt-in evidence
// gate through a real child script. Whitespace is not support, so a score whose
// evidence is only blank must not be accepted: the slot becomes
// ERROR/missing_evidence, quality turns UNKNOWN and the verdict ERROR rather than
// PASS. A JSON null element is not tested here: it is the wrong kind and is
// rejected while decoding, before this gate is consulted. Without the flag the
// same payload stays usable, because the gate is opt-in.
func TestExecuteCaseEvidenceRequiredRejectsBlankEvidence(t *testing.T) {
	cases := []struct {
		name         string
		evidence     string
		required     bool
		wantAccepted bool
	}{
		{name: "whitespace carries no support", evidence: `["   "]`, required: true},
		{name: "an empty list carries no support", evidence: `[]`, required: true},
		{name: "a cited line supports the score", evidence: `["line 12 matches"]`, required: true, wantAccepted: true},
		{name: "blank evidence is the judge's own business without the flag", evidence: `["   "]`, wantAccepted: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantStatus, wantAvailability := judge.StatusError, judge.Errored
			wantReason, wantQuality := "missing_evidence", judge.QualityUnknown
			if tc.wantAccepted {
				wantStatus, wantAvailability, wantReason, wantQuality = judge.StatusPass, judge.Available, "", judge.QualityMet
			}
			result := evidenceGateCase(t, tc.evidence, tc.required)
			if result.Status != wantStatus {
				t.Fatalf("verdict = %s error=%v, want %s", result.Status, result.Error, wantStatus)
			}
			if result.Metrics == nil || result.Metrics.Quality != wantQuality {
				t.Fatalf("metrics = %+v, want quality %s", result.Metrics, wantQuality)
			}
			slot := result.Metrics.Metrics[0]
			if slot.Availability != wantAvailability || slot.Reason != wantReason {
				t.Fatalf("slot = %+v, want %s/%q", slot, wantAvailability, wantReason)
			}
			if result.Grading != nil && result.Grading.Metrics != nil && result.Grading.Metrics.Quality != wantQuality {
				t.Fatalf("grading envelope quality = %s, want %s", result.Grading.Metrics.Quality, wantQuality)
			}
		})
	}
}

// assertResultlessExecutionFailure checks the facts a judge that failed before
// grading anything must keep: it started, it failed, the cause is its own error,
// no timeout was invented, and the registry still supplies the denominator.
func assertResultlessExecutionFailure(t *testing.T, ex *judge.ExecutionMetadata, env *judge.MetricsEnvelope) {
	t.Helper()
	if ex == nil || ex.Stage != judge.StageStarted || ex.Completion != judge.CompletionFailed ||
		ex.Cause != judge.CauseExecutionError || ex.Timeout != nil {
		t.Fatalf("execution = %+v, want STARTED/FAILED/execution_error with no timeout", ex)
	}
	if !strings.Contains(ex.Detail, "upload script judge") {
		t.Fatalf("execution detail = %q, want the upload failure", ex.Detail)
	}
	if env == nil || env.Coverage.Planned != 2 || env.Coverage.NotProduced != 2 {
		t.Fatalf("metrics = %+v, want both planned slots NOT_PRODUCED", env)
	}
}

// TestExecuteCaseGroupedResultlessExecutionErrorKeepsFailedCompletion covers the
// grouped half of a judge that failed before grading anything, such as uploading a
// missing script. That is a failure, not an interruption: the group must keep the
// STARTED / FAILED / execution_error record the finalizer already derived instead of
// rewriting it as an interruption, and the group state must fold to FAILED.
func TestExecuteCaseGroupedResultlessExecutionErrorKeepsFailedCompletion(t *testing.T) {
	limit := 30
	missing := filepath.Join(t.TempDir(), "does-not-exist.sh")
	members := []config.JudgeConfig{{ID: "scorer", Type: "script", ScriptPath: missing, TimeoutSeconds: &limit, Metrics: scoreRegistry()}}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "grouped-resultless-error", Input: config.Input{Prompt: "hello"},
	}, "with_skill", newScriptRuntime(t), nil)

	if len(result.JudgeResults) != 1 {
		t.Fatalf("outcomes = %d", len(result.JudgeResults))
	}
	member := result.JudgeResults[0]
	assertResultlessExecutionFailure(t, member.Execution, member.Metrics)
	if result.Status != judge.StatusError || result.GroupCompletion != judge.CompletionFailed ||
		result.GroupCause != judge.CauseExecutionError {
		t.Fatalf("group = %s/%s/%s, want ERROR/FAILED/execution_error", result.Status, result.GroupCompletion, result.GroupCause)
	}
}

// TestExecuteCaseSingleResultlessExecutionErrorAlreadyRecordsFailure is the control
// the grouped fix is measured against: the single-judge path recorded this shape
// before the grouped change and must still record it the same way.
func TestExecuteCaseSingleResultlessExecutionErrorAlreadyRecordsFailure(t *testing.T) {
	limit := 30
	missing := filepath.Join(t.TempDir(), "does-not-exist.sh")
	member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: missing, TimeoutSeconds: &limit, Metrics: scoreRegistry()}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "single-resultless-error", Input: config.Input{Prompt: "hello"},
	}, "with_skill", newScriptRuntime(t), nil)

	assertResultlessExecutionFailure(t, result.Execution, result.Metrics)
}

// assertDeadlineStopRecorded checks that a member which hit a real deadline keeps
// that deadline: the cause, the knob that armed it and the timeout object.
func assertDeadlineStopRecorded(t *testing.T, ex *judge.ExecutionMetadata) {
	t.Helper()
	if ex == nil || ex.Stage != judge.StageStarted || ex.Completion != judge.CompletionInterrupted ||
		ex.Cause != judge.CauseDeadlineExpiry || ex.DeadlineSource != judgeTimeoutSource {
		t.Fatalf("execution = %+v, want STARTED/INTERRUPTED/deadline_expiry named by %s", ex, judgeTimeoutSource)
	}
	if ex.Timeout == nil || !ex.Timeout.Occurred || ex.Timeout.Source != judgeTimeoutSource {
		t.Fatalf("timeout = %+v, want an occurred deadline named by %s", ex.Timeout, judgeTimeoutSource)
	}
}

// TestExecuteCaseGroupedScriptDefaultTimeoutKeepsDeadline covers the grouped member
// whose config omits timeout_seconds, so only ScriptJudge's own default deadline is
// armed and the outer member context stays live. The pass must keep reporting the
// deadline it actually hit instead of a generic execution error. That default is a
// constant in the judge package, so nothing shorter reaches this state without
// changing production code: the case waits it out and is skipped under -short.
func TestExecuteCaseGroupedScriptDefaultTimeoutKeepsDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out judge.DefaultScriptTimeout")
	}
	scratch := metricsScratchDir(t)
	body := "#!/bin/sh\nsleep 31\nexit 0\n"
	if goruntime.GOOS == windowsGOOS {
		body = "Start-Sleep -Seconds 31\nexit 0\n"
	}
	members := []config.JudgeConfig{{ID: "slow", Type: "script", ScriptPath: metricsScript(t, scratch, body), Metrics: scoreRegistry()}}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judges: &members},
	})
	result := e.executeCase(context.Background(), &config.CaseConfig{
		ID: "grouped-default-timeout", Input: config.Input{Prompt: "hello"},
	}, "with_skill", newScratchRuntime(t, scratch), nil)

	if len(result.JudgeResults) != 1 {
		t.Fatalf("outcomes = %d", len(result.JudgeResults))
	}
	member := result.JudgeResults[0]
	assertDeadlineStopRecorded(t, member.Execution)
	if member.Metrics == nil || member.Metrics.Coverage.NotProduced != 2 {
		t.Fatalf("member metrics = %+v, want both planned slots NOT_PRODUCED", member.Metrics)
	}
	if result.Status != judge.StatusError || result.GroupCompletion != judge.CompletionInterrupted ||
		result.GroupCause != judge.CauseDeadlineExpiry {
		t.Fatalf("group = %s/%s/%s, want ERROR/INTERRUPTED/deadline_expiry", result.Status, result.GroupCompletion, result.GroupCause)
	}
}

// evidenceKindPayload builds a two-metric payload so a whole-envelope defect stays
// distinguishable from a single-slot one: completeness carries no evidence
// requirement and would remain AVAILABLE if only the bad entry were rejected.
func evidenceKindPayload(evidence string) string {
	return `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[` +
		`{"metric_id":"correctness","availability":"AVAILABLE","value":1,"evidence":` + evidence + `},` +
		`{"metric_id":"completeness","availability":"AVAILABLE","value":0.9,"evidence":["fine"]}]}`
}

// runEvidenceKindCase scores that payload through a real child script, with the
// evidence requirement opt-in on correctness only.
func runEvidenceKindCase(t *testing.T, evidence string) EvalResult {
	t.Helper()
	dir := t.TempDir()
	limit := 30
	member := config.JudgeConfig{
		ID: "scorer", Type: "script",
		ScriptPath:     metricsPayloadScript(t, dir, evidenceKindPayload(evidence)),
		TimeoutSeconds: &limit,
		Metrics: []config.MetricConfig{
			{ID: "correctness", Required: true, EvidenceRequired: true, MinScore: new(0.8)},
			{ID: "completeness"},
		},
	}
	e := newTestEvaluator(EvalOptions{
		Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	return e.executeCase(context.Background(), &config.CaseConfig{
		ID: "evidence-kinds", Input: config.Input{Prompt: "hello"},
	}, "with_skill", newScriptRuntime(t), nil)
}

// assertEvidenceKindOutcome checks which side of the boundary an outcome belongs
// to: a payload shape defect leaves no slot usable, while an entry or emptiness
// defect costs only its own slot.
func assertEvidenceKindOutcome(t *testing.T, result EvalResult, wantAvailability, wantErrored int, wantReason string) {
	t.Helper()
	if result.Metrics == nil {
		t.Fatal("no metrics envelope persisted")
	}
	coverage := result.Metrics.Coverage
	if coverage.Available != wantAvailability || coverage.Errored != wantErrored || coverage.Planned != 2 {
		t.Fatalf("coverage = %+v, want planned 2 available %d errored %d", coverage, wantAvailability, wantErrored)
	}
	var reasons []string
	for _, slot := range result.Metrics.Metrics {
		reasons = append(reasons, string(slot.Availability)+"/"+slot.Reason)
		if wantReason != "" && slot.Availability == judge.Errored && slot.Reason != wantReason {
			t.Fatalf("slot %s = %s/%q, want reason %q", slot.MetricID, slot.Availability, slot.Reason, wantReason)
		}
	}
	if wantAvailability == 2 && result.Status != judge.StatusPass {
		t.Fatalf("verdict = %s with slots %v, want PASS", result.Status, reasons)
	}
	if wantErrored > 0 && result.Status != judge.StatusError {
		t.Fatalf("verdict = %s with slots %v, want ERROR", result.Status, reasons)
	}
}

// TestExecuteCaseNullEvidencePoisonsOnlyItsSlot pins the boundary the evidence
// review settled. A JSON null reaches the scorer as "" instead of failing to
// decode, so it is caught from the raw tokens and invalidates only its own metric:
// that slot becomes ERROR/invalid_evidence while a sibling entry keeps its score,
// exactly as any other single-entry defect does. A number in the same array is a
// whole-envelope shape defect and still rejects the payload, a blank string beside
// real evidence satisfies an opt-in evidence_required, and a null *field* means
// absent rather than malformed.
func TestExecuteCaseNullEvidencePoisonsOnlyItsSlot(t *testing.T) {
	cases := []struct {
		name        string
		evidence    string
		wantAvail   int
		wantErrored int
		wantReason  string
		wantQuality judge.Quality
	}{
		{
			name:        "a null element beside real evidence costs only that slot",
			evidence:    `[null, "valid evidence"]`,
			wantAvail:   1,
			wantErrored: 1,
			wantReason:  "invalid_evidence",
			wantQuality: judge.QualityUnknown,
		},
		{
			name:        "a lone null element costs only that slot",
			evidence:    `[null]`,
			wantAvail:   1,
			wantErrored: 1,
			wantReason:  "invalid_evidence",
			wantQuality: judge.QualityUnknown,
		},
		{
			name:        "a number element is a payload shape defect",
			evidence:    `[123, "valid evidence"]`,
			wantAvail:   0,
			wantErrored: 2,
			wantReason:  "top_level_shape",
			wantQuality: judge.QualityUnknown,
		},
		{
			name:        "a blank element beside real evidence is not a defect",
			evidence:    `["  ", "valid evidence"]`,
			wantAvail:   2,
			wantErrored: 0,
			wantQuality: judge.QualityMet,
		},
		{
			name:        "a null field means absent, not malformed",
			evidence:    `null`,
			wantAvail:   1,
			wantErrored: 1,
			wantReason:  "missing_evidence",
			wantQuality: judge.QualityUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := runEvidenceKindCase(t, tc.evidence)
			assertEvidenceKindOutcome(t, result, tc.wantAvail, tc.wantErrored, tc.wantReason)
			if result.Metrics.Quality != tc.wantQuality {
				t.Fatalf("quality = %s, want %s", result.Metrics.Quality, tc.wantQuality)
			}
			first := result.Metrics.Metrics[0]
			wantSlot := judge.Available
			if tc.wantErrored > 0 {
				wantSlot = judge.Errored
			}
			if first.Availability != wantSlot {
				t.Fatalf("correctness slot = %s/%q, want %s", first.Availability, first.Reason, wantSlot)
			}
			if tc.wantAvail > 0 {
				sibling := result.Metrics.Metrics[1]
				if sibling.Availability != judge.Available || sibling.Value == nil || *sibling.Value != 0.9 {
					t.Fatalf("sibling slot = %+v, want AVAILABLE 0.9 preserved", sibling)
				}
			}
		})
	}
}

func TestFinalMetricsAreValidatedAfterLateDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		grouped bool
	}{
		{name: "single"},
		{name: "grouped", grouped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graded, member := collectResultMissingRequiredMetric(t, tc.grouped)
			// Simulate the stop at the collection/finalization boundary without
			// depending on wall-clock timing of the script.
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			ctx = judge.ContextWithDeadlineSource(ctx, caseTimeoutDeadlineSource)
			finalizeJudgeMetrics(ctx, &graded, member)
			assertFinalMetricsContractError(t, graded)
			if tc.grouped {
				stop := memberStop(ctx, ctx.Err())
				decision := memberDecisionFor(graded, stop)
				if decision != MemberNotAccepted {
					t.Fatal("member with a missing required slot must not be accepted")
				}
				execution := memberExecution(graded, stop, decision, judge.SlotsFromConfig(member.Metrics))
				assertLateDeadlineOnFinalMetrics(t, execution)
			}
		})
	}
}

func collectResultMissingRequiredMetric(t *testing.T, grouped bool) (EvalResult, config.JudgeConfig) {
	t.Helper()
	payload := `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"completeness","availability":"AVAILABLE","value":0.75}]}`
	script := metricsScriptWithTail(t, t.TempDir(), payload, "")
	member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: script, Metrics: scoreRegistry()}
	ag := &mockAgent{name: "test", output: "done"}
	e := newTestEvaluator(EvalOptions{
		Agent: ag, OutputDir: t.TempDir(),
		EvalCfg: &config.EvalConfig{Environment: config.Environment{Type: "none"}, Judge: member},
	})
	result := e.runJudgePhase(context.Background(), newScriptRuntime(t), &config.CaseConfig{ID: "late-deadline"},
		"with_skill", member, 1, ag, judge.Input{}, &EvalResult{}, "judge/run", grouped)
	if result.Status != judge.StatusPass || result.Grading == nil || result.Grading.Metrics == nil {
		t.Fatalf("expected successful script collection before finalization, got %s (%v)", result.Status, result.Error)
	}
	m := result.Grading.Metrics.Metrics
	if len(m) != 2 || m[0].Availability != judge.Missing || m[1].Availability != judge.Available {
		t.Fatalf("collected slots = %+v, want a missing required metric and an available sibling", m)
	}
	return result, member
}

func assertFinalMetricsContractError(t *testing.T, graded EvalResult) {
	t.Helper()
	if graded.Status != judge.StatusError || graded.Grading.Status != judge.StatusError ||
		!strings.Contains(errorText(graded.Error), "required named metric unavailable: correctness") {
		t.Fatalf("status = %s with error %v, want required-metric contract error", graded.Status, graded.Error)
	}
	if c := graded.Metrics.Coverage; c.Missing != 1 || c.Available != 1 {
		t.Fatalf("coverage = %+v, want one missing slot and one available sibling", c)
	}
	assertLateDeadlineOnFinalMetrics(t, graded.Execution)
}

func assertLateDeadlineOnFinalMetrics(t *testing.T, execution *judge.ExecutionMetadata) {
	t.Helper()
	if execution == nil || execution.Stage != judge.StageFinished || execution.Completion != judge.CompletionIncomplete {
		t.Fatalf("execution = %+v, want COMPLETED/INCOMPLETE", execution)
	}
	if execution.Cause != judge.CauseDeadlineExpiry || execution.DeadlineSource != caseTimeoutDeadlineSource ||
		execution.Timeout == nil || !execution.Timeout.Occurred || execution.Timeout.Recovered {
		t.Fatalf("deadline metadata = %+v, want a late case deadline without timeout recovery", execution)
	}
}

func TestExecuteCaseDeclinedRequiredMetricKeepsCause(t *testing.T) {
	const payload = `{"schema_version":1,"invocation_id":"__INVOCATION__","metrics":[{"metric_id":"correctness","availability":"SKIP","reason":"insufficient evidence"},{"metric_id":"completeness","availability":"AVAILABLE","value":0.75}]}`
	for _, name := range []string{"single", "grouped"} {
		t.Run(name, func(t *testing.T) {
			script := metricsScriptWithTail(t, t.TempDir(), payload, "")
			member := config.JudgeConfig{ID: "scorer", Type: "script", ScriptPath: script, Metrics: scoreRegistry()}
			cfg := &config.EvalConfig{Environment: config.Environment{Type: "none"}}
			if name == "grouped" {
				cfg.Judges = &[]config.JudgeConfig{member}
			} else {
				cfg.Judge = member
			}
			e := newTestEvaluator(EvalOptions{
				Agent: &mockAgent{name: "test", output: "done"}, OutputDir: t.TempDir(), EvalCfg: cfg,
			})
			r := e.executeCase(context.Background(), &config.CaseConfig{ID: "decline", Input: config.Input{Prompt: "hello"}},
				"with_skill", newScriptRuntime(t), nil)
			if r.Status != judge.StatusError {
				t.Fatalf("case status = %s, want ERROR", r.Status)
			}
			execution, env := r.Execution, r.Metrics
			if name == "grouped" {
				if len(r.JudgeResults) != 1 || r.JudgeResults[0].Status != judge.StatusError {
					t.Fatalf("unexpected judge outcomes: %+v", r.JudgeResults)
				}
				execution, env = r.JudgeResults[0].Execution, r.JudgeResults[0].Metrics
			}
			assertRequiredMetricDecline(t, execution, env)
		})
	}
}

func assertRequiredMetricDecline(t *testing.T, execution *judge.ExecutionMetadata, env *judge.MetricsEnvelope) {
	t.Helper()
	if execution == nil || execution.Cause != judge.CauseJudgeDeclined || execution.Completion != judge.CompletionIncomplete {
		t.Fatalf("execution = %+v, want INCOMPLETE/judge_declined", execution)
	}
	if env == nil || len(env.Metrics) != 2 || env.Metrics[0].Availability != judge.Declined ||
		env.Metrics[0].Reason != "insufficient evidence" || env.Metrics[1].Availability != judge.Available {
		t.Fatalf("expected declined slot's reason and available sibling: %+v", env)
	}
}
