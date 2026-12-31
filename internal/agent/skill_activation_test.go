package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/internal/skillactivation"
)

var adapterSkillCatalog = []skillactivation.InstalledSkill{
	{DeclaredName: "literary-translation", InstallDirName: "translator"},
	{DeclaredName: "canary-routing", InstallDirName: "canary-routing"},
}

func TestCapabilitiesForEngine_SkillActivation(t *testing.T) {
	t.Parallel()

	wantClaude := skillactivation.Capability{
		Mode:         skillactivation.ModeNativeToolCall,
		IdentityKind: skillactivation.IdentityInstallDir,
		ToolName:     "Skill",
		ArgKey:       "skill",
	}
	for _, engine := range []string{agentkind.ClaudeCode, agentkind.ClaudeCodeAlias} {
		if got := CapabilitiesForEngine(engine).SkillActivation; got != wantClaude || !got.Supported() {
			t.Errorf("CapabilitiesForEngine(%q).SkillActivation = %+v, want %+v", engine, got, wantClaude)
		}
	}

	wantOpenCode := skillactivation.Capability{
		Mode:         skillactivation.ModeNativeToolCall,
		IdentityKind: skillactivation.IdentityDeclaredName,
		ToolName:     "skill",
		ArgKey:       "name",
	}
	if got := CapabilitiesForEngine(agentkind.OpenCode).SkillActivation; got != wantOpenCode || !got.Supported() {
		t.Errorf("CapabilitiesForEngine(%q).SkillActivation = %+v, want %+v", agentkind.OpenCode, got, wantOpenCode)
	}

	for _, engine := range []string{
		agentkind.Codex, agentkind.QoderCLI, agentkind.QwenCode,
		agentkind.Kiro, agentkind.Copilot, "custom", agentkind.Antigravity, "unknown",
	} {
		if got := CapabilitiesForEngine(engine).SkillActivation; got.Supported() {
			t.Errorf("CapabilitiesForEngine(%q).SkillActivation should be unsupported, got %+v", engine, got)
		}
	}
}

func TestClaudeCodeSessionFile_TranscriptIntegrity(t *testing.T) {
	t.Parallel()

	skillCallLine := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"Skill","input":{"skill":"translator"}}]}}`
	tests := []struct {
		name      string
		content   string
		want      *skillactivation.TranscriptIntegrity
		wantCalls int
	}{
		{
			name: "valid tool_use and tool_result",
			content: strings.Join([]string{
				`{"type":"user","message":{"role":"user","content":"Translate"}}`,
				skillCallLine,
				`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"loaded"}]}}`,
			}, "\n") + "\n",
			want:      &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 3},
			wantCalls: 1,
		},
		{
			name:    "null and empty containers have zero valid records",
			content: "null\n{}\n[]\n{ }\n[ ]\n\n",
			want:    &skillactivation.TranscriptIntegrity{Structured: true},
		},
		{
			name:      "truncated tail records parse error and keeps earlier tool_use",
			content:   skillCallLine + "\n{\"type\":\"user\",\"message\":\n",
			want:      &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 1, ParseErrors: 1},
			wantCalls: 1,
		},
		{
			name:    "unexpected non-empty JSON shapes record parse errors alongside valid event",
			content: "[{\"type\":\"tool_use\"}]\n\"str\"\n123\ntrue\n" + `{"type":"assistant","message":{"role":"assistant","content":"done"}}` + "\n",
			want:    &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 1, ParseErrors: 4},
		},
		{
			name:    "result is_error sets stream error",
			content: `{"type":"result","is_error":true,"final_message":{"content":"rate limit"}}` + "\n",
			want:    &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 1, StreamError: true, Incomplete: true},
		},
		{
			name:    "isApiErrorMessage sets stream error",
			content: `{"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","content":"overloaded"}}` + "\n",
			want:    &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 1, StreamError: true},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			parsed := parseSessionFileResult(context.Background(), path)
			if !reflect.DeepEqual(parsed.integrity, tc.want) {
				t.Fatalf("integrity = %+v, want %+v", parsed.integrity, tc.want)
			}
			if tc.wantCalls > 0 && len(parsed.transcript) == 0 {
				t.Fatalf("expected parsed transcript messages to be preserved")
			}
			if tc.name == "valid tool_use and tool_result" {
				rep := skillactivation.Extract(skillactivation.Observation{
					Capability: CapabilitiesForEngine(agentkind.ClaudeCode).SkillActivation,
					Catalog:    adapterSkillCatalog,
					Transcript: parsed.transcript,
					Integrity:  parsed.integrity,
				})
				if rep.Status != skillactivation.StatusComplete || rep.SkillOutcome("literary-translation") != skillactivation.OutcomeLoaded {
					t.Fatalf("end-to-end claude extract = (%q, %q), want (complete, loaded)", rep.Status, rep.SkillOutcome("literary-translation"))
				}
			}
		})
	}

	missing := parseSessionFileResult(context.Background(), filepath.Join(t.TempDir(), "missing.jsonl"))
	if missing.integrity != nil {
		t.Fatalf("missing session file should return nil integrity, got %+v", missing.integrity)
	}
}

func TestClaudeCodeStreamAndFallback_TranscriptIntegrity(t *testing.T) {
	t.Parallel()

	errArr := parseStreamOutputResult(`[{"type":"system","subtype":"init"},{"type":"result","is_error":true,"result":"auth error"}]`)
	if want := (&skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 2, StreamError: true, Incomplete: true}); !reflect.DeepEqual(errArr.integrity, want) {
		t.Fatalf("error-array integrity = %+v, want %+v", errArr.integrity, want)
	}
	if got := parseStreamOutputResult("[null]\n").integrity; !reflect.DeepEqual(got, &skillactivation.TranscriptIntegrity{Structured: true}) {
		t.Fatalf("[null] integrity = %+v", got)
	}
	apiErr := parseStreamOutputResult(`{"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","content":"quota"}}` + "\n")
	if want := (&skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 1, StreamError: true}); !reflect.DeepEqual(apiErr.integrity, want) {
		t.Fatalf("api-error stream integrity = %+v, want %+v", apiErr.integrity, want)
	}

	ag := NewClaudeCodeAgent(Config{})
	plainFallback := ag.buildSessionResult(context.Background(), &qwenTestRuntime{workspace: t.TempDir()}, runtime.ExecOptions{}, "2+2?", time.Now(), runtime.ExecResult{Stdout: "4"})
	if plainFallback.TranscriptIntegrity != nil {
		t.Fatalf("plain-text fallback should have nil integrity, got %+v", plainFallback.TranscriptIntegrity)
	}

	for name, res := range map[string]*SessionResult{
		"text_helper":       buildClaudeTextSessionResult(agentkind.ClaudeCode, "2+2?", time.Now(), runtime.ExecResult{Stdout: "4"}),
		"print_json_helper": buildClaudePrintJSONSessionResult(agentkind.ClaudeCode, time.Now(), runtime.ExecResult{Stdout: `{"result":"4","num_turns":1}`}),
	} {
		if res.TranscriptIntegrity != nil {
			t.Fatalf("%s should have nil integrity, got %+v", name, res.TranscriptIntegrity)
		}
	}
}

func TestClaudeCodeMetadataOnlySessionIsIncompleteRegardlessOfStdout(t *testing.T) {
	t.Parallel()

	claudeActivation := CapabilitiesForEngine(agentkind.ClaudeCode).SkillActivation
	for name, stdout := range map[string]string{
		"stdout_fallback": "4",
		"empty_stdout":    "",
		"whitespace_only": "   \n\t ",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workspace := t.TempDir()
			metaRT := &claudeMetadataSessionRuntime{
				qwenTestRuntime: qwenTestRuntime{workspace: workspace},
				sessionPath:     filepath.Join(workspace, "session.jsonl"),
				sessionBody:     []byte(`{"type":"system","subtype":"init"}` + "\n"),
			}
			res := NewClaudeCodeAgent(Config{}).buildSessionResult(
				context.Background(), metaRT, runtime.ExecOptions{}, "2+2?", time.Now(), runtime.ExecResult{Stdout: stdout},
			)
			rep := skillactivation.Extract(skillactivation.Observation{
				Capability: claudeActivation,
				Catalog:    adapterSkillCatalog,
				Transcript: res.Transcript,
				Integrity:  res.TranscriptIntegrity,
			})
			if rep.Status != skillactivation.StatusIncomplete || rep.Reason != skillactivation.ReasonNoStructuredEvents {
				t.Fatalf("metadata-only (%s) = (%q, %q), want (incomplete, no_structured_transcript)", name, rep.Status, rep.Reason)
			}
			if got := rep.SkillOutcome("canary-routing"); got != skillactivation.OutcomeUnknown {
				t.Fatalf("metadata-only (%s) outcome = %q, want %q", name, got, skillactivation.OutcomeUnknown)
			}
		})
	}
}

func TestOpenCodeEvents_TranscriptIntegrity(t *testing.T) {
	t.Parallel()

	skillLine := `{"type":"tool_use","sessionID":"ses_1","part":{"type":"tool","tool":"skill","callID":"oc_1","state":{"status":"completed","input":{"name":"literary-translation"},"output":"body"}}}`
	textLine := `{"type":"text","sessionID":"ses_1","part":{"text":"ok"}}`
	tests := []struct {
		name string
		raw  string
		want *skillactivation.TranscriptIntegrity
	}{
		{
			name: "nested skill tool_use and text",
			raw:  skillLine + "\n" + textLine,
			want: &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 2},
		},
		{
			name: "null and empty containers have zero valid records",
			raw:  "null\n[]\n{}\n\n",
			want: &skillactivation.TranscriptIntegrity{Structured: true},
		},
		{
			name: "truncated JSONL line sets parse error",
			raw:  skillLine + "\n" + `{"type":"text","part":{"text":`,
			want: &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 1, ParseErrors: 1},
		},
		{
			name: "concatenated JSON with truncated tail keeps first record and sets parse error",
			raw:  skillLine + `{"type":"text","part":`,
			want: &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 1, ParseErrors: 1},
		},
		{
			name: "non-empty JSON array followed by valid text sets parse error and yields unknown",
			raw:  `[{"type":"tool_use","part":{"tool":"skill","callID":"oc_lost","state":{"status":"completed","input":{"name":"canary-routing"}}}}]` + "\n" + textLine,
			want: &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 1, ParseErrors: 1},
		},
		{
			name: "error event sets stream error",
			raw:  skillLine + "\n" + `{"type":"error","sessionID":"ses_1","error":{"name":"APIError","data":{"message":"down"}}}`,
			want: &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 2, StreamError: true},
		},
	}

	opencodeActivation := CapabilitiesForEngine(agentkind.OpenCode).SkillActivation
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session, _ := parseOpenCodeEvents(tc.raw, "prompt")
			if !reflect.DeepEqual(session.TranscriptIntegrity, tc.want) {
				t.Fatalf("integrity = %+v, want %+v", session.TranscriptIntegrity, tc.want)
			}
			switch tc.name {
			case "nested skill tool_use and text":
				rep := skillactivation.Extract(skillactivation.Observation{
					Capability: opencodeActivation, Catalog: adapterSkillCatalog,
					Transcript: session.Transcript, Integrity: session.TranscriptIntegrity,
				})
				if rep.Status != skillactivation.StatusComplete || rep.SkillOutcome("literary-translation") != skillactivation.OutcomeLoaded {
					t.Fatalf("end-to-end opencode extract = (%q, %q), want (complete, loaded)", rep.Status, rep.SkillOutcome("literary-translation"))
				}
			case "non-empty JSON array followed by valid text sets parse error and yields unknown":
				rep := skillactivation.Extract(skillactivation.Observation{
					Capability: opencodeActivation, Catalog: adapterSkillCatalog,
					Transcript: session.Transcript, Integrity: session.TranscriptIntegrity,
				})
				if rep.Status != skillactivation.StatusIncomplete || rep.Reason != skillactivation.ReasonParseError || rep.SkillOutcome("canary-routing") != skillactivation.OutcomeUnknown {
					t.Fatalf("mixed array/text extract = (%q, %q, %q), want (incomplete, parse_error, unknown)", rep.Status, rep.Reason, rep.SkillOutcome("canary-routing"))
				}
			}
		})
	}
}

func TestSessionResultJSONOmitsTranscriptIntegrity(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(SessionResult{
		Engine:              agentkind.ClaudeCode,
		TranscriptIntegrity: &skillactivation.TranscriptIntegrity{Structured: true, ValidRecords: 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "integrity") || strings.Contains(strings.ToLower(string(raw)), "structured") {
		t.Fatalf("SessionResult JSON must omit TranscriptIntegrity, got %s", raw)
	}
}

type claudeMetadataSessionRuntime struct {
	qwenTestRuntime

	sessionPath string
	sessionBody []byte
}

func (r *claudeMetadataSessionRuntime) Exec(_ context.Context, cmd string, _ runtime.ExecOptions) (runtime.ExecResult, error) {
	if strings.Contains(cmd, "ls -t") || strings.Contains(cmd, ".jsonl") {
		return runtime.ExecResult{Stdout: r.sessionPath + "\n"}, nil
	}
	return runtime.ExecResult{}, nil
}

func (r *claudeMetadataSessionRuntime) DownloadFile(_ context.Context, _, dst string) error {
	root, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.WriteFile(filepath.Base(dst), r.sessionBody, 0o600)
}
