//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/measurement"
	"github.com/alibaba/skill-up/internal/report"
)

// serveSessionResults starts a server that answers the n-th request with the
// n-th body; the last body repeats for any further request.
func serveSessionResults(t *testing.T, bodies ...string) *httptest.Server {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		index := min(int(calls.Add(1)), len(bodies)) - 1
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, bodies[index])
	}))
	t.Cleanup(srv.Close)
	return srv
}

// runCustomEngineEval runs one custom engine eval file and returns the output
// directory. It fails the test unless the run exits zero with one passed case.
func runCustomEngineEval(t *testing.T, evalFile string, env ...string) string {
	t.Helper()
	dir := getCustomEngineTestdataDir()
	outputDir := t.TempDir()
	result := Run(t, RunConfig{
		Env:     append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, env...),
		WorkDir: dir,
		Timeout: 60 * time.Second,
	}, "run", filepath.Join(dir, "evals", evalFile), "--no-delete", "--output-dir", outputDir)
	if result.ExitCode != 0 {
		t.Fatalf("run failed: exit=%d\nstdout:\n%s\nstderr:\n%s", result.ExitCode, result.Stdout, result.Stderr)
	}
	if !strings.Contains(result.Stdout, "1 passed") {
		t.Fatalf("expected the summary line to report 1 passed, got:\n%s", result.Stdout)
	}
	return outputDir
}

// readSingleCase reads iteration-1/<name> and returns its only case result.
func readSingleCase(t *testing.T, outputDir, name string) report.CaseResult {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(outputDir, "iteration-1", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var input report.Input
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	if len(input.CaseResults) != 1 {
		t.Fatalf("%s: expected exactly 1 case result, got %d", name, len(input.CaseResults))
	}
	return input.CaseResults[0]
}

// assertFixtureMeasurements checks that both JSON outputs carry the validated
// content of measured-session-result.json: the valid scalar and the series
// with its missing point are kept, the scalar with an invalid unit is rejected
// alone, and the case still passes.
func assertFixtureMeasurements(t *testing.T, outputDir, engine, transport string) {
	t.Helper()
	want := &measurement.Set{
		SchemaVersion: 1,
		Source:        measurement.Source{Engine: engine, Transport: transport, Trust: measurement.TrustEngineReported},
		Provenance:    measurement.Provenance{Producer: "e2e-measuring-agent", ProducerVersion: "1", Method: "fixed fixture values"},
		Scalars: []measurement.Scalar{
			{ID: "baseline_decode_tps", Unit: "tok/s", Value: "200.0", Availability: measurement.AvailabilityAvailable},
		},
		Series: []measurement.Series{{
			ID: "decode_tps", Unit: "tok/s",
			Axis: measurement.Axis{ID: "requested_context_tokens", Unit: "token"},
			Points: []measurement.Point{
				{At: "8192", Value: "178.2", Availability: measurement.AvailabilityAvailable},
				{At: "16384", Availability: measurement.AvailabilityMissing, Reason: "request_timed_out"},
			},
		}},
	}
	wantDiagnostics := []measurement.Diagnostic{
		{Scope: measurement.ScopeEntry, Code: measurement.CodeInvalidUnit, Path: "scalars[1]", ID: "broken_unit"},
	}
	for _, name := range []string{"result.json", "report.json"} {
		cr := readSingleCase(t, outputDir, name)
		if cr.Status != judge.StatusPass {
			t.Errorf("%s: status = %q, want %q", name, cr.Status, judge.StatusPass)
		}
		if !reflect.DeepEqual(cr.EngineMeasurements, want) {
			t.Errorf("%s: engine_measurements = %+v\nwant %+v", name, cr.EngineMeasurements, want)
		}
		if !reflect.DeepEqual(cr.EngineMeasurementDiagnostics, wantDiagnostics) {
			t.Errorf("%s: engine_measurement_diagnostics = %+v\nwant %+v", name, cr.EngineMeasurementDiagnostics, wantDiagnostics)
		}
	}
}

func readMeasuredSessionResult(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(getCustomEngineTestdataDir(), "measured-session-result.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return string(data)
}

// TestPipeline_CustomEngine_Measurements_LocalTransport runs the pipeline
// against a local custom engine that reports runtime measurements and checks
// they are validated and persisted with the engine and transport that
// delivered them.
func TestPipeline_CustomEngine_Measurements_LocalTransport(t *testing.T) {
	skipIfNoPOSIXShell(t)
	t.Parallel()

	agentBin := filepath.Join(getCustomEngineTestdataDir(), "measuring-agent.sh")
	outputDir := runCustomEngineEval(t, "eval.yaml", "CUSTOM_AGENT_BIN="+agentBin)
	assertFixtureMeasurements(t, outputDir, "e2e-custom-agent", "local")
}

// TestPipeline_CustomEngine_Measurements_HTTPTransport serves the same
// SessionResult over the http transport.
func TestPipeline_CustomEngine_Measurements_HTTPTransport(t *testing.T) {
	t.Parallel()

	srv := serveSessionResults(t, readMeasuredSessionResult(t))
	outputDir := runCustomEngineEval(t, "eval-http.yaml", "CUSTOM_AGENT_ENDPOINT="+srv.URL)
	assertFixtureMeasurements(t, outputDir, "e2e-custom-http-agent", "http")
}

// TestPipeline_CustomEngine_Measurements_StayOnTheirTurn runs a two-turn
// stateful case in which each turn reports a different value: every turn keeps
// its own measurements and the case itself carries none.
func TestPipeline_CustomEngine_Measurements_StayOnTheirTurn(t *testing.T) {
	t.Parallel()

	const measurements = `"measurements":{"schema_version":1,"provenance":{"producer":"e2e"},"scalars":[{"id":"ttft","unit":"ms","value":%VALUE%}]}`
	srv := serveSessionResults(t,
		`{"exit_code":0,"session_id":"session-1","final_message":"token=abc",`+strings.Replace(measurements, "%VALUE%", "11", 1)+`}`,
		`{"exit_code":0,"final_message":"used token abc",`+strings.Replace(measurements, "%VALUE%", "22", 1)+`}`,
	)
	outputDir := runCustomEngineEval(t, "eval-stateful-http.yaml", "CUSTOM_AGENT_ENDPOINT="+srv.URL)

	for _, name := range []string{"result.json", "report.json"} {
		cr := readSingleCase(t, outputDir, name)
		if cr.EngineMeasurements != nil || cr.EngineMeasurementDiagnostics != nil {
			t.Errorf("%s: a multi-turn case carries measurements on the case: %+v", name, cr.EngineMeasurements)
		}
		if len(cr.TurnResults) != 2 {
			t.Fatalf("%s: turn results = %d, want 2", name, len(cr.TurnResults))
		}
		for i, wantValue := range []string{"11", "22"} {
			set := cr.TurnResults[i].EngineMeasurements
			if set == nil || len(set.Scalars) != 1 || set.Scalars[0].Value.String() != wantValue {
				t.Errorf("%s: turn %d measurements = %+v, want ttft=%s", name, i+1, set, wantValue)
				continue
			}
			if set.Source.Engine != "e2e-custom-stateful-http-agent" || set.Source.Transport != "http" {
				t.Errorf("%s: turn %d source = %+v", name, i+1, set.Source)
			}
		}
	}
}

// TestPipeline_CustomEngine_Measurements_InvalidNeverChangesTheVerdict returns
// a measurements value that is rejected as a whole. The case still passes, and
// the rejection is recorded instead of the measurements.
func TestPipeline_CustomEngine_Measurements_InvalidNeverChangesTheVerdict(t *testing.T) {
	t.Parallel()

	srv := serveSessionResults(t, `{"exit_code":0,"final_message":"custom-engine-handled","measurements":[1,2]}`)
	outputDir := runCustomEngineEval(t, "eval-http.yaml", "CUSTOM_AGENT_ENDPOINT="+srv.URL)

	want := []measurement.Diagnostic{{Scope: measurement.ScopeObject, Code: measurement.CodeNotAnObject}}
	for _, name := range []string{"result.json", "report.json"} {
		cr := readSingleCase(t, outputDir, name)
		if cr.Status != judge.StatusPass || cr.Grading == nil || cr.Grading.Status != judge.StatusPass {
			t.Errorf("%s: status = %q, grading = %+v; invalid measurements must not change the verdict", name, cr.Status, cr.Grading)
		}
		if cr.EngineMeasurements != nil || !reflect.DeepEqual(cr.EngineMeasurementDiagnostics, want) {
			t.Errorf("%s: measurements = %+v, diagnostics = %+v; want only %+v", name, cr.EngineMeasurements, cr.EngineMeasurementDiagnostics, want)
		}
	}
}

// TestPipeline_CustomEngine_NoMeasurementsLeavesTheOutputsUntouched runs an
// engine that reports no measurements and checks the JSON outputs do not
// mention them.
func TestPipeline_CustomEngine_NoMeasurementsLeavesTheOutputsUntouched(t *testing.T) {
	t.Parallel()

	srv := serveSessionResults(t, `{"exit_code":0,"final_message":"custom-engine-handled"}`)
	outputDir := runCustomEngineEval(t, "eval-http.yaml", "CUSTOM_AGENT_ENDPOINT="+srv.URL)

	for _, name := range []string{"result.json", "report.json"} {
		data, err := os.ReadFile(filepath.Join(outputDir, "iteration-1", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if bytes.Contains(data, []byte("engine_measurement")) {
			t.Errorf("%s mentions engine measurements although the engine reported none", name)
		}
	}
}
