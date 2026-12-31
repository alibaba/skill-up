package skillactivation

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/pkg/transcript"
)

var (
	claudeCap = Capability{
		Mode:         ModeNativeToolCall,
		IdentityKind: IdentityInstallDir,
		ToolName:     "Skill",
		ArgKey:       "skill",
	}
	opencodeCap = Capability{
		Mode:         ModeNativeToolCall,
		IdentityKind: IdentityDeclaredName,
		ToolName:     "skill",
		ArgKey:       "name",
	}
	testCatalog = []InstalledSkill{
		{DeclaredName: "literary-translation", InstallDirName: "translator"},
		{DeclaredName: "canary-routing", InstallDirName: "canary-routing"},
		{InstallDirName: "dir-only-skill"},
	}
)

func okIntegrity(valid int) *TranscriptIntegrity {
	return &TranscriptIntegrity{Structured: true, ValidRecords: valid}
}

func makeCall(turn int, id, name string, args map[string]any) transcript.Message {
	return transcript.Message{
		Role:     transcript.RoleToolCall,
		Turn:     turn,
		ToolCall: &transcript.ToolCallInfo{ID: id, Name: name, Arguments: args},
	}
}

func makeResult(turn int, callID, status string) transcript.Message {
	return transcript.Message{
		Role:       transcript.RoleToolResult,
		Turn:       turn,
		ToolResult: &transcript.ToolResultInfo{CallID: callID, Status: status},
	}
}

func makeObs(capability Capability, integrity *TranscriptIntegrity, msgs ...transcript.Message) Observation {
	return Observation{
		Capability: capability,
		Catalog:    testCatalog,
		Integrity:  integrity,
		Transcript: msgs,
	}
}

type extractCase struct {
	name         string
	obs          Observation
	wantStatus   Status
	wantReason   Reason
	wantRecords  []Record
	wantOutcomes map[string]Outcome
}

func runExtractCases(t *testing.T, tests []extractCase) {
	t.Helper()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Extract(tc.obs)
			if got.Status != tc.wantStatus || got.Reason != tc.wantReason {
				t.Fatalf("status/reason = (%q, %q), want (%q, %q)", got.Status, got.Reason, tc.wantStatus, tc.wantReason)
			}
			var wantIdentity IdentityKind
			if tc.obs.Capability.Supported() {
				wantIdentity = tc.obs.Capability.IdentityKind
			}
			if got.IdentityKind != wantIdentity {
				t.Fatalf("identity_kind = %q, want %q", got.IdentityKind, wantIdentity)
			}
			if tc.wantRecords != nil && !reflect.DeepEqual(got.Records, tc.wantRecords) {
				t.Fatalf("records = %#v, want %#v", got.Records, tc.wantRecords)
			}
			for skill, want := range tc.wantOutcomes {
				if actual := got.SkillOutcome(skill); actual != want {
					t.Errorf("SkillOutcome(%q) = %q, want %q", skill, actual, want)
				}
			}
		})
	}
}

func TestExtract_IdentityAndPairing(t *testing.T) {
	t.Parallel()
	runExtractCases(t, []extractCase{
		{
			name: "claude install_dir resolves to declared name and ignores other tools",
			obs: makeObs(claudeCap, okIntegrity(4),
				makeCall(1, "b1", "Bash", map[string]any{"command": "ls"}),
				makeCall(1, "s1", "Skill", map[string]any{"skill": "translator"}),
				makeResult(1, "s1", "success"),
			),
			wantStatus:   StatusComplete,
			wantRecords:  []Record{{Skill: "literary-translation", RawName: "translator", Kind: KindLoaded, Turn: 1, Tool: "Skill", CallID: "s1"}},
			wantOutcomes: map[string]Outcome{"literary-translation": OutcomeLoaded, "canary-routing": OutcomeAbsent},
		},
		{
			name: "opencode declared_name and install_dir fallback when declared empty",
			obs: makeObs(opencodeCap, okIntegrity(4),
				makeCall(1, "o1", "skill", map[string]any{"name": "literary-translation"}),
				makeResult(1, "o1", "success"),
				makeCall(2, "o2", "skill", map[string]any{"name": "dir-only-skill"}),
				makeResult(2, "o2", "success"),
			),
			wantStatus:   StatusComplete,
			wantOutcomes: map[string]Outcome{"literary-translation": OutcomeLoaded, "dir-only-skill": OutcomeLoaded, "canary-routing": OutcomeAbsent},
		},
		{
			name: "load_failed then retry loaded yields loaded; intermediate running ignored",
			obs: makeObs(opencodeCap, okIntegrity(5),
				makeCall(1, "c1", "skill", map[string]any{"name": "canary-routing"}),
				makeResult(1, "c1", "running"),
				makeResult(1, "c1", "error"),
				makeCall(2, "c2", "skill", map[string]any{"name": "canary-routing"}),
				makeResult(2, "c2", "success"),
			),
			wantStatus:   StatusComplete,
			wantOutcomes: map[string]Outcome{"canary-routing": OutcomeLoaded},
		},
		{
			name: "single failed load yields load_failed",
			obs: makeObs(claudeCap, okIntegrity(3),
				makeCall(1, "e1", "Skill", map[string]any{"skill": "translator"}),
				makeResult(1, "e1", "error"),
			),
			wantStatus:   StatusComplete,
			wantRecords:  []Record{{Skill: "literary-translation", RawName: "translator", Kind: KindLoadFailed, Turn: 1, Tool: "Skill", CallID: "e1"}},
			wantOutcomes: map[string]Outcome{"literary-translation": OutcomeLoadFailed},
		},
		{
			name: "empty call_id never cross-pairs with empty-id result",
			obs: makeObs(claudeCap, okIntegrity(3),
				makeCall(1, "", "Skill", map[string]any{"skill": "translator"}),
				makeResult(1, "", "success"),
			),
			wantStatus:   StatusComplete,
			wantRecords:  []Record{{Skill: "literary-translation", RawName: "translator", Kind: KindInvoked, Turn: 1, Tool: "Skill"}},
			wantOutcomes: map[string]Outcome{"literary-translation": OutcomeInvoked},
		},
		{
			name: "namespaced, padded, and nil-arg calls stay unmatched without matching empty skill",
			obs: makeObs(claudeCap, okIntegrity(5),
				makeCall(1, "u1", "Skill", map[string]any{"skill": "plugin:translator"}),
				makeResult(1, "u1", "success"),
				makeCall(1, "u2", "Skill", map[string]any{"skill": " translator "}),
				makeResult(1, "u2", "success"),
				makeCall(1, "u3", "Skill", nil),
			),
			wantStatus: StatusComplete,
			wantRecords: []Record{
				{RawName: "plugin:translator", Kind: KindLoaded, Turn: 1, Tool: "Skill", CallID: "u1"},
				{RawName: " translator ", Kind: KindLoaded, Turn: 1, Tool: "Skill", CallID: "u2"},
				{RawName: "", Kind: KindInvoked, Turn: 1, Tool: "Skill", CallID: "u3"},
			},
			wantOutcomes: map[string]Outcome{"literary-translation": OutcomeAbsent, "": OutcomeAbsent},
		},
	})
}

func TestExtract_CompletenessInvariants(t *testing.T) {
	t.Parallel()
	preLoad := []transcript.Message{
		makeCall(1, "p1", "Skill", map[string]any{"skill": "translator"}),
		makeResult(1, "p1", "success"),
	}
	failedObs := makeObs(claudeCap, okIntegrity(3), preLoad...)
	failedObs.RunOutcome = RunFailed

	runExtractCases(t, []extractCase{
		{
			name:         "complete trace with zero Skill calls yields absent",
			obs:          makeObs(claudeCap, okIntegrity(2), transcript.Message{Role: transcript.RoleAssistant, Content: "4", Turn: 1}),
			wantStatus:   StatusComplete,
			wantRecords:  []Record{},
			wantOutcomes: map[string]Outcome{"canary-routing": OutcomeAbsent},
		},
		{
			name:         "empty structured trace yields empty and unknown",
			obs:          makeObs(claudeCap, &TranscriptIntegrity{Structured: true}),
			wantStatus:   StatusEmpty,
			wantReason:   ReasonNoValidRecords,
			wantRecords:  []Record{},
			wantOutcomes: map[string]Outcome{"canary-routing": OutcomeUnknown},
		},
		{
			name:         "unparseable trace with zero valid records yields incomplete",
			obs:          makeObs(claudeCap, &TranscriptIntegrity{Structured: true, ParseErrors: 2}),
			wantStatus:   StatusIncomplete,
			wantReason:   ReasonUnparseableTranscript,
			wantOutcomes: map[string]Outcome{"canary-routing": OutcomeUnknown},
		},
		{
			name:         "parse error after valid record keeps earlier load and marks rest unknown",
			obs:          makeObs(claudeCap, &TranscriptIntegrity{Structured: true, ValidRecords: 2, ParseErrors: 1}, preLoad...),
			wantStatus:   StatusIncomplete,
			wantReason:   ReasonParseError,
			wantOutcomes: map[string]Outcome{"literary-translation": OutcomeLoaded, "canary-routing": OutcomeUnknown},
		},
		{
			name:         "stream error keeps earlier load and marks rest unknown",
			obs:          makeObs(claudeCap, &TranscriptIntegrity{Structured: true, ValidRecords: 3, StreamError: true}, preLoad...),
			wantStatus:   StatusIncomplete,
			wantReason:   ReasonStreamError,
			wantOutcomes: map[string]Outcome{"literary-translation": OutcomeLoaded, "canary-routing": OutcomeUnknown},
		},
		{
			name:         "run failure keeps earlier load and marks rest unknown",
			obs:          failedObs,
			wantStatus:   StatusIncomplete,
			wantReason:   ReasonExecutionError,
			wantOutcomes: map[string]Outcome{"literary-translation": OutcomeLoaded, "canary-routing": OutcomeUnknown},
		},
		{
			name:         "plain-text fallback with nil integrity yields missing and unknown",
			obs:          makeObs(claudeCap, nil, transcript.Message{Role: transcript.RoleAssistant, Content: "4", Turn: 1}),
			wantStatus:   StatusMissing,
			wantReason:   ReasonNoStructuredEvents,
			wantRecords:  []Record{},
			wantOutcomes: map[string]Outcome{"canary-routing": OutcomeUnknown},
		},
		{
			name:         "no transcript and nil integrity yields missing no_transcript",
			obs:          makeObs(claudeCap, nil),
			wantStatus:   StatusMissing,
			wantReason:   ReasonNoTranscript,
			wantOutcomes: map[string]Outcome{"canary-routing": OutcomeUnknown},
		},
		{
			name:         "unsupported or missing identity_kind capability yields unsupported",
			obs:          makeObs(Capability{Mode: ModeNativeToolCall, ToolName: "Skill", ArgKey: "skill"}, okIntegrity(2)),
			wantStatus:   StatusUnsupported,
			wantReason:   ReasonEngineUnsupported,
			wantRecords:  []Record{},
			wantOutcomes: map[string]Outcome{"canary-routing": OutcomeUnsupported},
		},
	})
}

func TestAggregateIntegrity(t *testing.T) {
	t.Parallel()

	for _, empty := range [][]*TranscriptIntegrity{nil, {}, {nil, {Structured: false}}} {
		if agg := AggregateIntegrity(empty); agg != nil {
			t.Fatalf("AggregateIntegrity(%#v) = %#v, want nil", empty, agg)
		}
	}

	healthy := AggregateIntegrity([]*TranscriptIntegrity{okIntegrity(3), okIntegrity(4)})
	if want := okIntegrity(7); !reflect.DeepEqual(healthy, want) {
		t.Fatalf("healthy aggregate = %#v, want %#v", healthy, want)
	}

	mixed := AggregateIntegrity([]*TranscriptIntegrity{okIntegrity(3), nil})
	rep := Extract(makeObs(claudeCap, mixed,
		makeCall(1, "t1", "Skill", map[string]any{"skill": "translator"}),
		makeResult(1, "t1", "success"),
	))
	if rep.Status != StatusIncomplete || rep.Reason != ReasonNoStructuredEvents {
		t.Fatalf("mixed-turn status/reason = (%q, %q), want (incomplete, no_structured_transcript)", rep.Status, rep.Reason)
	}
	if rep.SkillOutcome("literary-translation") != OutcomeLoaded || rep.SkillOutcome("canary-routing") != OutcomeUnknown {
		t.Fatalf("mixed-turn outcomes = (%q, %q), want (loaded, unknown)", rep.SkillOutcome("literary-translation"), rep.SkillOutcome("canary-routing"))
	}

	emptyTurn := AggregateIntegrity([]*TranscriptIntegrity{{Structured: true, ValidRecords: 0}, okIntegrity(2)})
	if rep := Extract(makeObs(claudeCap, emptyTurn)); rep.Status != StatusIncomplete || rep.Reason != ReasonNoStructuredEvents {
		t.Fatalf("empty-turn aggregate = (%q, %q), want (incomplete, no_structured_transcript)", rep.Status, rep.Reason)
	}
}

func TestReportJSONAndNilSafety(t *testing.T) {
	t.Parallel()

	var nilRep *Report
	if got := nilRep.SkillOutcome("canary-routing"); got != OutcomeUnknown {
		t.Fatalf("nil Report.SkillOutcome = %q, want %q", got, OutcomeUnknown)
	}
	unknownKind := &Report{
		Status:  StatusComplete,
		Records: []Record{{Skill: "canary-routing", RawName: "canary-routing", Kind: EventKind("other")}},
	}
	if got := unknownKind.SkillOutcome("canary-routing"); got != OutcomeAbsent {
		t.Fatalf("unknown EventKind SkillOutcome = %q, want %q", got, OutcomeAbsent)
	}

	raw, err := json.Marshal(Extract(makeObs(claudeCap, okIntegrity(2))))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, `"records":[]`) || !strings.Contains(got, `"identity_kind":"install_dir"`) || strings.Contains(got, `"reason"`) {
		t.Fatalf("unexpected complete JSON: %s", got)
	}

	unsupportedRaw, err := json.Marshal(Extract(Observation{}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unsupportedRaw), `"identity_kind"`) {
		t.Fatalf("unsupported JSON should omit identity_kind: %s", unsupportedRaw)
	}
}
