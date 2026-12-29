package runner

import (
	"bytes"
	"encoding/json"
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
	"github.com/alibaba/skill-up/internal/measurement"
	"github.com/alibaba/skill-up/internal/report"
)

func fixtureGrading(status judge.Status) *judge.Result {
	passed := 0
	if status == judge.StatusPass {
		passed = 1
	}
	return &judge.Result{
		Status:           status,
		AssertionResults: []judge.AssertionResult{{Text: "output correct", Passed: status == judge.StatusPass, Evidence: "checked"}},
		Summary:          judge.ResultSummary{Passed: passed, Failed: 1 - passed, Total: 1, PassRate: float64(passed)},
	}
}

// fixtureMetrics returns the named-metric state a judge leaves on a case: one
// planned slot with an accepted score.
func fixtureMetrics() *judge.MetricsEnvelope {
	score := 0.8
	return &judge.MetricsEnvelope{
		JudgeID:  "quality",
		Metrics:  []judge.MetricResult{{MetricID: "correctness", Availability: judge.Available, Value: &score, Evidence: []string{"matched"}}},
		Quality:  judge.QualityNotConfigured,
		Coverage: judge.Coverage{Planned: 1, Available: 1},
	}
}

// plainResults returns three evaluated cases — a passing single-turn case that
// also carries judge-reported named metrics, a failing single-turn case and a
// passing two-turn case — none of which carries engine measurements.
func plainResults() []evaluator.EvalResult {
	return []evaluator.EvalResult{
		{
			CaseID: "single", CaseName: "Single turn", Prompt: "run the sweep", Status: judge.StatusPass,
			SessionResult: &agent.SessionResult{FinalMessage: "sweep finished", DurationMs: 1500, Turns: 1, InputTokens: 10, OutputTokens: 5},
			TurnsTotal:    1, Configuration: "with_skill", Grading: fixtureGrading(judge.StatusPass),
			Execution: &judge.ExecutionMetadata{Stage: judge.StageFinished, Completion: judge.CompletionFinished, Cause: judge.CauseNone},
			Metrics:   fixtureMetrics(),
		},
		{
			CaseID: "rejected", CaseName: "Rejected measurements", Prompt: "run it", Status: judge.StatusFail,
			SessionResult: &agent.SessionResult{FinalMessage: "wrong answer", DurationMs: 800, Turns: 1, InputTokens: 7, OutputTokens: 3},
			TurnsTotal:    1, Configuration: "with_skill", Grading: fixtureGrading(judge.StatusFail),
		},
		{
			CaseID: "multi", CaseName: "Two turns", Prompt: "first", Status: judge.StatusPass,
			SessionResult: &agent.SessionResult{FinalMessage: "second reply", DurationMs: 2000, Turns: 2, InputTokens: 20, OutputTokens: 8},
			TurnsTotal:    2, Configuration: "with_skill", Grading: fixtureGrading(judge.StatusPass),
			TurnResults: []evaluator.TurnResult{
				{TurnNumber: 1, Content: "first", Response: "first reply", Status: evaluator.TurnCompleted, SessionResult: &agent.SessionResult{FinalMessage: "first reply"}},
				{TurnNumber: 2, Content: "second", Response: "second reply", Status: evaluator.TurnCompleted, SessionResult: &agent.SessionResult{FinalMessage: "second reply"}},
			},
		},
	}
}

func fixtureMeasurements(value json.Number) *measurement.Set {
	return &measurement.Set{
		SchemaVersion: measurement.SchemaVersion,
		Source:        measurement.Source{Engine: "tps-harness", Transport: "local", Trust: measurement.TrustEngineReported},
		Provenance:    measurement.Provenance{Producer: "harness"},
		Scalars: []measurement.Scalar{
			{ID: "ttft", Unit: "ms", Value: value, Availability: measurement.AvailabilityAvailable},
			{ID: "decode_tps", Unit: "tok/s", Availability: measurement.AvailabilityMissing, Reason: "not_streamed"},
		},
	}
}

// measuredResults returns plainResults with engine measurements attached: valid
// ones on the single-turn case, a whole-object rejection on the failing case,
// and per-turn measurements on the two-turn case. The two-turn case also gets
// measurements on its aggregate session, which must not surface on the case.
func measuredResults() []evaluator.EvalResult {
	results := plainResults()
	results[0].Measurements = fixtureMeasurements("11")
	results[1].MeasurementDiagnostics = []measurement.Diagnostic{{Scope: measurement.ScopeObject, Code: measurement.CodeNotAnObject}}
	multi := &results[2]
	multi.Measurements = fixtureMeasurements("99")
	multi.TurnResults[0].SessionResult.Measurements = fixtureMeasurements("21")
	multi.TurnResults[1].SessionResult.Measurements = fixtureMeasurements("22")
	multi.TurnResults[1].SessionResult.MeasurementDiagnostics = []measurement.Diagnostic{
		{Scope: measurement.ScopeEntry, Code: measurement.CodeInvalidUnit, Path: "scalars[2]", ID: "bad"},
	}
	return results
}

// writeFixtureResults writes results with every report format and returns the
// iteration directory.
func writeFixtureResults(t *testing.T, results []evaluator.EvalResult) string {
	t.Helper()
	r := NewRunner(&config.EvalConfig{}, nil, nil, credential.ResolvedAgentConfig{})
	if err := r.InitWorkspace(t.TempDir(), "test-skill", 1); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	if err := r.WriteResults(t.Context(), results, "test-skill", "/path/to/skill", 1, []string{"json", "junit", "html"}, time.Time{}, time.Time{}); err != nil {
		t.Fatalf("WriteResults: %v", err)
	}
	return r.workspace.IterationDir()
}

func readFixtureFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return data
}

func readReportInput(t *testing.T, dir, name string) report.Input {
	t.Helper()
	var input report.Input
	if err := json.Unmarshal(readFixtureFile(t, dir, name), &input); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return input
}

func scalarValue(set *measurement.Set) string {
	if set == nil || len(set.Scalars) == 0 {
		return ""
	}
	return set.Scalars[0].Value.String()
}

func TestWriteResults_EngineMeasurementsLandWhereTheyWereReported(t *testing.T) {
	dir := writeFixtureResults(t, measuredResults())
	for _, name := range []string{"result.json", "report.json"} {
		input := readReportInput(t, dir, name)
		if len(input.CaseResults) != 3 {
			t.Fatalf("%s: case results = %d; want 3", name, len(input.CaseResults))
		}
		single, rejected, multi := input.CaseResults[0], input.CaseResults[1], input.CaseResults[2]

		if !reflect.DeepEqual(single.EngineMeasurements, fixtureMeasurements("11")) || single.EngineMeasurementDiagnostics != nil {
			t.Errorf("%s: single-turn case = %+v / %+v; want its measurements on the case", name, single.EngineMeasurements, single.EngineMeasurementDiagnostics)
		}
		if rejected.EngineMeasurements != nil || len(rejected.EngineMeasurementDiagnostics) != 1 ||
			rejected.EngineMeasurementDiagnostics[0].Code != measurement.CodeNotAnObject {
			t.Errorf("%s: rejected case = %+v / %+v; want only the diagnostic", name, rejected.EngineMeasurements, rejected.EngineMeasurementDiagnostics)
		}
		if multi.EngineMeasurements != nil || multi.EngineMeasurementDiagnostics != nil {
			t.Errorf("%s: multi-turn case carries %+v on the case; want them on its turns only", name, multi.EngineMeasurements)
		}
		if len(multi.TurnResults) != 2 {
			t.Fatalf("%s: turn results = %d; want 2", name, len(multi.TurnResults))
		}
		first, second := multi.TurnResults[0], multi.TurnResults[1]
		if scalarValue(first.EngineMeasurements) != "21" || first.EngineMeasurementDiagnostics != nil {
			t.Errorf("%s: turn 1 = %+v / %+v; want its own measurements", name, first.EngineMeasurements, first.EngineMeasurementDiagnostics)
		}
		if scalarValue(second.EngineMeasurements) != "22" || len(second.EngineMeasurementDiagnostics) != 1 {
			t.Errorf("%s: turn 2 = %+v / %+v; want its own measurements and diagnostic", name, second.EngineMeasurements, second.EngineMeasurementDiagnostics)
		}
	}
}

func TestWriteResults_MissingMeasurementIsWrittenWithoutAValue(t *testing.T) {
	dir := writeFixtureResults(t, measuredResults())
	data := readFixtureFile(t, dir, "result.json")
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		t.Fatalf("compact result.json: %v", err)
	}
	want := `{"id":"decode_tps","unit":"tok/s","availability":"MISSING","reason":"not_streamed"}`
	if !strings.Contains(compact.String(), want) {
		t.Fatalf("result.json lacks the missing scalar as %s", want)
	}
}

// stripMeasurements removes the two engine measurement fields from a decoded
// JSON document, at every level.
func stripMeasurements(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		delete(typed, "engine_measurements")
		delete(typed, "engine_measurement_diagnostics")
		for key, item := range typed {
			typed[key] = stripMeasurements(item)
		}
	case []any:
		for i, item := range typed {
			typed[i] = stripMeasurements(item)
		}
	}
	return value
}

func decodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	return value
}

// TestWriteResults_MeasurementsChangeNothingElse writes the same cases with and
// without engine measurements. A run without them must not mention them at all,
// and a run with them must differ from it only by the two measurement fields:
// verdicts, token counts, grading, judge-reported named-metric states, the
// benchmark and the derived reports stay identical, also when the measurements
// were rejected.
func TestWriteResults_MeasurementsChangeNothingElse(t *testing.T) {
	plainDir := writeFixtureResults(t, plainResults())
	measuredDir := writeFixtureResults(t, measuredResults())

	for _, name := range []string{"result.json", "report.json"} {
		plain := readFixtureFile(t, plainDir, name)
		if bytes.Contains(plain, []byte("engine_measurement")) {
			t.Errorf("%s mentions engine measurements although no engine reported any", name)
		}
		if !bytes.Contains(plain, []byte(`"metric_quality_state"`)) {
			t.Fatalf("%s lacks the named-metric state; the comparison below would not cover it", name)
		}
		measured := readFixtureFile(t, measuredDir, name)
		if !bytes.Contains(measured, []byte(`"engine_measurements"`)) || !bytes.Contains(measured, []byte(`"engine_measurement_diagnostics"`)) {
			t.Fatalf("%s lacks the measurement fields; the comparison below would be vacuous", name)
		}
		if !reflect.DeepEqual(stripMeasurements(decodeJSON(t, measured)), decodeJSON(t, plain)) {
			t.Errorf("%s differs beyond the measurement fields", name)
		}
	}

	identical := []string{
		"report.xml",
		"report.html",
		"single/with_skill/evaluation.json",
		"single/with_skill/grading.json",
		"rejected/with_skill/grading.json",
		"multi/with_skill/grading.json",
	}
	for _, name := range identical {
		if !bytes.Equal(readFixtureFile(t, plainDir, name), readFixtureFile(t, measuredDir, name)) {
			t.Errorf("%s differs between a run with and a run without measurements", name)
		}
	}

	plainBenchmark, plainMD := benchmarkWithoutTimestamp(t, plainDir)
	measuredBenchmark, measuredMD := benchmarkWithoutTimestamp(t, measuredDir)
	if !reflect.DeepEqual(plainBenchmark, measuredBenchmark) {
		t.Errorf("benchmark.json differs between a run with and a run without measurements")
	}
	if plainMD != measuredMD {
		t.Errorf("benchmark.md differs between a run with and a run without measurements")
	}
}

// benchmarkWithoutTimestamp checks that both reports share a valid timestamp
// before removing it, since the two writes can fall in different seconds.
func benchmarkWithoutTimestamp(t *testing.T, dir string) (any, string) {
	t.Helper()
	value := decodeJSON(t, readFixtureFile(t, dir, "benchmark.json"))
	document, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("benchmark.json is not an object")
	}
	metadata, ok := document["metadata"].(map[string]any)
	if !ok {
		t.Fatalf("benchmark.json has no metadata object")
	}
	timestamp, ok := metadata["timestamp"].(string)
	if !ok {
		t.Fatalf("benchmark.json metadata has no string timestamp")
	}
	if _, err := time.Parse(time.RFC3339, timestamp); err != nil {
		t.Fatalf("invalid benchmark.json timestamp: %v", err)
	}
	md := string(readFixtureFile(t, dir, "benchmark.md"))
	before, after, found := strings.Cut(md, "\n**Date**: "+timestamp+"\n")
	if !found {
		t.Fatalf("benchmark.md lacks the expected Date line for %q", timestamp)
	}
	delete(metadata, "timestamp")
	return value, before + "\n**Date**: \n" + after
}
