package evaluator

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/measurement"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

func turnMeasurements(value json.Number) *measurement.Set {
	return &measurement.Set{
		SchemaVersion: measurement.SchemaVersion,
		Provenance:    measurement.Provenance{Producer: "harness"},
		Scalars:       []measurement.Scalar{{ID: "ttft", Unit: "ms", Value: value, Availability: measurement.AvailabilityAvailable}},
	}
}

// measuringResumer reports different engine measurements on each turn, and a
// rejection on the last one.
func measuringResumer() *mockResumerAgent {
	call := 0
	return &mockResumerAgent{
		mockAgent: mockAgent{name: "measuring"},
		runTurnFunc: func(_ context.Context, _ runtime.Runtime, _ agent.ExecOptions, msg transcript.Message, _ string) (*agent.SessionResult, error) {
			call++
			result := &agent.SessionResult{
				SessionID:    "session-1",
				FinalMessage: "reply",
				Transcript: transcript.Transcript{
					{Role: transcript.RoleUser, Content: msg.Content},
					{Role: transcript.RoleAssistant, Content: "reply"},
				},
			}
			if call == 1 {
				result.Measurements = turnMeasurements("11")
				return result, nil
			}
			result.Measurements = turnMeasurements("22")
			result.MeasurementDiagnostics = []measurement.Diagnostic{
				{Scope: measurement.ScopeEntry, Code: measurement.CodeInvalidUnit, Path: "scalars[1]", ID: "bad"},
			}
			return result, nil
		},
	}
}

// TestExecuteMultiTurn_MeasurementsStayOnTheTurnThatReportedThem covers both
// ways a resumer returns results: turn by turn, and as the session so far.
func TestExecuteMultiTurn_MeasurementsStayOnTheTurnThatReportedThem(t *testing.T) {
	t.Parallel()
	cumulative := measuringResumer()
	agents := map[string]agent.Agent{
		"incremental results": &strictIncrementalMockResumerAgent{mockResumerAgent: measuringResumer()},
		"cumulative results":  cumulative,
	}
	for name, ag := range agents {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			caseCfg := &config.CaseConfig{ID: "sweep", Input: config.Input{Turns: []config.Turn{
				{Role: "user", Content: "first"},
				{Role: "user", Content: "second"},
			}}}
			e := newTestEvaluator(EvalOptions{Agent: ag, EvalCfg: &config.EvalConfig{}})
			turns, aggregate, err := e.executeMultiTurn(t.Context(), &mockRuntime{workspace: t.TempDir()}, caseCfg, ag, agent.ExecOptions{ArtifactDir: t.TempDir()})
			if err != nil {
				t.Fatalf("executeMultiTurn: %v", err)
			}
			if len(turns) != 2 {
				t.Fatalf("turns = %d; want 2", len(turns))
			}
			first, second := turns[0].SessionResult, turns[1].SessionResult
			if first.Measurements == nil || first.Measurements.Scalars[0].Value != "11" || first.MeasurementDiagnostics != nil {
				t.Errorf("turn 1 = %+v / %+v; want only its own measurements", first.Measurements, first.MeasurementDiagnostics)
			}
			if second.Measurements == nil || second.Measurements.Scalars[0].Value != "22" || len(second.MeasurementDiagnostics) != 1 {
				t.Errorf("turn 2 = %+v / %+v; want its own measurements and diagnostic", second.Measurements, second.MeasurementDiagnostics)
			}
			if aggregate.Measurements != nil || aggregate.MeasurementDiagnostics != nil {
				t.Errorf("aggregate = %+v / %+v; the last turn's measurements must not become the case's", aggregate.Measurements, aggregate.MeasurementDiagnostics)
			}
			if aggregate.FinalMessage != "reply" || len(aggregate.Transcript) != 4 {
				t.Errorf("aggregate = %#v; the rest of the aggregate must be unchanged", aggregate)
			}
		})
	}
}
