package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/measurement"
	"github.com/alibaba/skill-up/pkg/transcript"
)

const (
	// plainSessionResult is the result every measurement test builds on.
	plainSessionResult = `{"exit_code":0,"final_message":"sweep finished","turns":1}`

	validMeasurements = `{"schema_version":1,"provenance":{"producer":"harness"},` +
		`"scalars":[{"id":"baseline_decode_tps","unit":"tok/s","value":200.0}],` +
		`"series":[{"id":"decode_tps","unit":"tok/s","axis":{"id":"requested_context_tokens","unit":"token"},` +
		`"points":[{"at":8192,"value":178.2},{"at":16384,"availability":"MISSING","reason":"request_timed_out"}]}]}`
)

// withMeasurements returns plainSessionResult with a measurements member.
func withMeasurements(measurements string) string {
	return strings.TrimSuffix(plainSessionResult, "}") + `,"measurements":` + measurements + `}`
}

// localEngineReturning builds a local engine that prints body as its result.
func localEngineReturning(t *testing.T, rt Runtime, body string) *config.CustomEngineConfig {
	t.Helper()
	writeWorkspaceFile(t, rt, "engine-result.json", body)
	return &config.CustomEngineConfig{
		Transport: "local",
		Local:     &config.CustomLocalConfig{Command: "cat", Args: []string{"engine-result.json"}},
	}
}

func wantValidMeasurements(transport string) *measurement.Set {
	return &measurement.Set{
		SchemaVersion: 1,
		Source:        measurement.Source{Engine: "my-agent", Transport: transport, Trust: measurement.TrustEngineReported},
		Provenance:    measurement.Provenance{Producer: "harness"},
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
}

func TestCustomAgent_RunLocal_ReportsMeasurements(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(localEngineReturning(t, rt, withMeasurements(validMeasurements)))

	res, err := ag.Run(t.Context(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := wantValidMeasurements("local"); !reflect.DeepEqual(res.Measurements, want) {
		t.Fatalf("measurements = %+v; want %+v", res.Measurements, want)
	}
	if len(res.MeasurementDiagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; want none", res.MeasurementDiagnostics)
	}
}

func TestCustomAgent_RunHTTP_ReportsMeasurements(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, withMeasurements(validMeasurements))
	}))
	defer srv.Close()

	rt := newCustomTestRuntime(t)
	res, err := httpAgent(httpEngine(srv.URL), "").Run(t.Context(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := wantValidMeasurements("http"); !reflect.DeepEqual(res.Measurements, want) {
		t.Fatalf("measurements = %+v; want %+v", res.Measurements, want)
	}
	if len(res.MeasurementDiagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; want none", res.MeasurementDiagnostics)
	}
}

// TestCustomAgent_MeasurementsNeverChangeTheRunOutcome pins the rule that
// measurements are informational: whatever the engine puts in the field, the
// fields grading depends on are the same as when the field is absent.
func TestCustomAgent_MeasurementsNeverChangeTheRunOutcome(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	baseline, err := customLocalAgent(localEngineReturning(t, rt, plainSessionResult)).Run(t.Context(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("baseline Run: %v", err)
	}
	if baseline.Measurements != nil || baseline.MeasurementDiagnostics != nil {
		t.Fatalf("a result without measurements carries %+v / %+v", baseline.Measurements, baseline.MeasurementDiagnostics)
	}

	tests := []struct {
		name            string
		measurements    string
		wantSet         bool
		wantDiagnostics []measurement.Diagnostic
	}{
		{name: "null", measurements: `null`},
		{name: "valid", measurements: validMeasurements, wantSet: true},
		{name: "not an object", measurements: `[1,2]`, wantDiagnostics: []measurement.Diagnostic{
			{Scope: measurement.ScopeObject, Code: measurement.CodeNotAnObject},
		}},
		{name: "unsupported schema version", measurements: `{"schema_version":9,"provenance":{"producer":"harness"}}`, wantDiagnostics: []measurement.Diagnostic{
			{Scope: measurement.ScopeObject, Code: measurement.CodeUnsupportedSchemaVersion, Path: "schema_version"},
		}},
		{name: "one bad entry", measurements: `{"schema_version":1,"provenance":{"producer":"harness"},"scalars":[{"id":"ok","unit":"ms","value":1},{"id":"bad","unit":"ms","value":1e999}]}`, wantSet: true, wantDiagnostics: []measurement.Diagnostic{
			{Scope: measurement.ScopeEntry, Code: measurement.CodeInvalidValue, Path: "scalars[1]", ID: "bad"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			caseRT := newCustomTestRuntime(t)
			res, err := customLocalAgent(localEngineReturning(t, caseRT, withMeasurements(tt.measurements))).Run(t.Context(), caseRT, ExecOptions{}, userMessages())
			if err != nil {
				t.Fatalf("Run: %v; measurements must never fail a run", err)
			}
			if res.ExitCode != baseline.ExitCode || res.FinalMessage != baseline.FinalMessage || res.Turns != baseline.Turns ||
				res.Stderr != baseline.Stderr || !reflect.DeepEqual(res.Transcript, baseline.Transcript) {
				t.Errorf("graded fields changed\n got: %#v\nwant: %#v", res, baseline)
			}
			if (res.Measurements != nil) != tt.wantSet {
				t.Errorf("measurements = %+v; want present=%t", res.Measurements, tt.wantSet)
			}
			if !sameDiagnostics(res.MeasurementDiagnostics, tt.wantDiagnostics) {
				t.Errorf("diagnostics = %+v; want %+v", res.MeasurementDiagnostics, tt.wantDiagnostics)
			}
		})
	}
}

// sameDiagnostics compares the contract fields of diagnostics; Detail is a
// human hint and free to be reworded.
func sameDiagnostics(got, want []measurement.Diagnostic) bool {
	stripped := make([]measurement.Diagnostic, 0, len(got))
	for _, diagnostic := range got {
		diagnostic.Detail = ""
		stripped = append(stripped, diagnostic)
	}
	return slices.Equal(stripped, want)
}

func TestCustomAgent_FailedRunKeepsReportedMeasurements(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	body := `{"exit_code":3,"final_message":"sweep aborted","measurements":` + validMeasurements + `}`

	res, err := customLocalAgent(localEngineReturning(t, rt, body)).Run(t.Context(), rt, ExecOptions{}, userMessages())
	if err == nil || res.ExitCode != 3 {
		t.Fatalf("err = %v, exit code = %d; want the engine-reported failure", err, res.ExitCode)
	}
	if want := wantValidMeasurements("local"); !reflect.DeepEqual(res.Measurements, want) {
		t.Fatalf("measurements = %+v; want %+v", res.Measurements, want)
	}
}

func TestCustomAgent_RunLocal_TextFormatCarriesNoMeasurements(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	custom := localEngineReturning(t, rt, withMeasurements(validMeasurements))
	custom.ResponseFormat = customResponseText

	res, err := customLocalAgent(custom).Run(t.Context(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Measurements != nil || res.MeasurementDiagnostics != nil {
		t.Fatalf("a text response carries %+v / %+v; want none", res.Measurements, res.MeasurementDiagnostics)
	}
}

func TestCustomAgent_MasksMeasurementText(t *testing.T) {
	t.Parallel()
	const apiKey = "sk-measurement-api-key-0001"   //nolint:gosec // fake credential fixture
	const envToken = "ghp_measurementtoken_xxxxxx" //nolint:gosec // fake credential fixture
	measurements := `{"schema_version":1,"provenance":{"producer":"harness","subject":"endpoint key ` + apiKey + `","method":"auth ` + envToken + `"},` +
		`"scalars":[{"id":"ttft","unit":"ms","value":12,"description":"measured with ` + envToken + `"},` +
		`{"id":"leaky","unit":"` + apiKey + `","value":1}]}`
	rt := newCustomTestRuntime(t)
	custom := localEngineReturning(t, rt, withMeasurements(measurements))
	custom.Env = map[string]string{"MY_TOKEN": envToken}
	ag := NewCustomAgent(Config{Name: "my-agent", APIKey: apiKey, Custom: custom})

	res, err := ag.Run(t.Context(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	encoded, err := json.Marshal(struct {
		Set         *measurement.Set         `json:"set"`
		Diagnostics []measurement.Diagnostic `json:"diagnostics"`
	}{res.Measurements, res.MeasurementDiagnostics})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded), apiKey) || strings.Contains(string(encoded), envToken) {
		t.Fatalf("a secret survived in the measurements: %s", encoded)
	}
	want := measurement.Provenance{Producer: "harness", Subject: "endpoint key ***REDACTED***", Method: "auth ***REDACTED***"}
	if res.Measurements == nil || res.Measurements.Provenance != want {
		t.Fatalf("provenance = %+v; want %+v", res.Measurements, want)
	}
	if got := res.Measurements.Scalars[0].Description; got != "measured with ***REDACTED***" {
		t.Errorf("description = %q; want it masked like stderr", got)
	}
}

func TestCustomAgent_RunTurnHTTP_KeepsMeasurementsOnTheTurnThatReportedThem(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"exit_code":0,"session_id":"s1","final_message":"one","measurements":{"schema_version":1,"provenance":{"producer":"harness"},"scalars":[{"id":"ttft","unit":"ms","value":11}]}}`)
			return
		}
		_, _ = io.WriteString(w, `{"exit_code":0,"session_id":"s1","final_message":"two"}`)
	}))
	defer srv.Close()

	custom := httpEngine(srv.URL)
	custom.ConversationMode = "stateful"
	ag, err := DetectAgent("my-agent", Config{Name: "my-agent", Custom: custom})
	if err != nil {
		t.Fatalf("DetectAgent: %v", err)
	}
	resumer, ok := ag.(SessionResumer)
	if !ok {
		t.Fatalf("agent type %T does not implement SessionResumer", ag)
	}
	rt := newCustomTestRuntime(t)
	message := transcript.Message{Role: transcript.RoleUser, Content: "go"}

	first, err := resumer.RunTurn(t.Context(), rt, ExecOptions{}, message, "")
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	second, err := resumer.RunTurn(t.Context(), rt, ExecOptions{}, message, first.SessionID)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if first.Measurements == nil || len(first.Measurements.Scalars) != 1 || first.Measurements.Scalars[0].Value != "11" {
		t.Fatalf("turn 1 measurements = %+v; want the scalar it reported", first.Measurements)
	}
	if second.Measurements != nil || second.MeasurementDiagnostics != nil {
		t.Fatalf("turn 2 measurements = %+v; a turn that reported none must carry none", second.Measurements)
	}
}
