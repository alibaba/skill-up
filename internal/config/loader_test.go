package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNewLoader_normalizesRelativeEvalPath(t *testing.T) {
	tmp := t.TempDir()
	project := filepath.Join(tmp, "my-skill")
	evalsDir := filepath.Join(project, "evals")
	if err := os.MkdirAll(evalsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalFile := filepath.Join(evalsDir, "eval.yaml")
	content := `schema_version: v1alpha1
cases:
  files: []
`
	if err := os.WriteFile(evalFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(project)

	rel := filepath.Join("evals", "eval.yaml")
	loader := NewLoader(rel)
	if !filepath.IsAbs(loader.EvalPath()) {
		t.Fatalf("EvalPath should be absolute, got %q", loader.EvalPath())
	}
	if !filepath.IsAbs(loader.EvalDir()) {
		t.Fatalf("EvalDir should be absolute, got %q", loader.EvalDir())
	}
	// macOS may resolve /var vs /private/var; assert structure instead of string equality.
	if filepath.Base(loader.EvalDir()) != "evals" {
		t.Fatalf("EvalDir basename: got %q want evals (full %q)", filepath.Base(loader.EvalDir()), loader.EvalDir())
	}
	skillRoot := filepath.Dir(loader.EvalDir())
	if filepath.Base(skillRoot) != "my-skill" {
		t.Fatalf("skill root basename: got %q want my-skill (from %q)", filepath.Base(skillRoot), skillRoot)
	}
}

func TestStripExt(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"case.yaml":        "case",
		"case.with.dots":   "case.with",
		"case-without-ext": "case-without-ext",
	}
	for input, want := range tests {
		if got := stripExt(input); got != want {
			t.Fatalf("stripExt(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestLoaderAgentHome(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{want: "inherited"},
		{mode: "inherited", want: "inherited"},
		{mode: "temporary", want: "temporary"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			content := "schema_version: v1alpha1\n"
			if tc.mode != "" {
				content += "environment:\n  agent_home: " + tc.mode + "\n"
			}
			path := filepath.Join(t.TempDir(), "eval.yaml")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := NewLoader(path).LoadEvalConfig()
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Environment.ToRuntimeConfig().AgentHome; got != tc.want {
				t.Fatalf("agent_home = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoader_LoadEvalConfig(t *testing.T) {
	t.Parallel()
	content := `schema_version: v1alpha1

environment:
  type: none
  workspace_mount: /workspace
  kwargs:
    base_url: https://sandbox.example.test
    extensions: '{"profile":"ci"}'

mcp:
  servers: []

skills:
  - source: local_path
    path: .
    target: ~/.claude/skills/test

engine:
  name: claude_code
  model:
    provider: anthropic
    name: claude-sonnet-4-6

cases:
  files:
    - evals/cases/test1.yaml
    - evals/cases/test2.yaml
  defaults:
    timeout_seconds: 300
    max_turns: 12

judge:
  type: script
  script_path: evals/fixtures/scripts/check.sh

report:
  formats: [json]
`

	tmpDir := t.TempDir()
	evalPath := filepath.Join(tmpDir, "eval.yaml")
	if err := os.WriteFile(evalPath, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write temp eval.yaml: %v", err)
	}

	loader := NewLoader(evalPath)
	cfg, err := loader.LoadEvalConfig()
	if err != nil {
		t.Fatalf("LoadEvalConfig failed: %v", err)
	}

	if cfg.SchemaVersion != "v1alpha1" {
		t.Errorf("expected schema_version 'v1alpha1', got '%s'", cfg.SchemaVersion)
	}
	if cfg.Environment.Type != "none" {
		t.Errorf("expected environment.type 'none', got '%s'", cfg.Environment.Type)
	}
	if cfg.Environment.WorkspaceMount != "/workspace" {
		t.Errorf("expected workspace_mount '/workspace', got '%s'", cfg.Environment.WorkspaceMount)
	}
	if cfg.Environment.Kwargs["base_url"] != "https://sandbox.example.test" {
		t.Errorf("expected environment.kwargs.base_url to be loaded, got %q", cfg.Environment.Kwargs["base_url"])
	}
	if cfg.Environment.Kwargs["extensions"] != `{"profile":"ci"}` {
		t.Errorf("expected environment.kwargs.extensions to be loaded, got %q", cfg.Environment.Kwargs["extensions"])
	}

	if len(cfg.Engine.Model.Provider) == 0 {
		t.Error("expected engine.model.provider to be set")
	}

	if len(cfg.Cases.Files) != 2 {
		t.Errorf("expected 2 case files, got %d", len(cfg.Cases.Files))
	}
	if cfg.Judge.Type != "script" {
		t.Errorf("expected judge.type 'script', got '%s'", cfg.Judge.Type)
	}
}

func TestLoader_LoadEvalConfig_SkillFilters(t *testing.T) {
	t.Parallel()

	evalPath := filepath.Join(t.TempDir(), "eval.yaml")
	content := `schema_version: v1alpha1
skills:
  - source: local_path
    path: .
    include: [SKILL.md, "resources/**"]
    exclude: ["resources/private/**"]
`
	if err := os.WriteFile(evalPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := NewLoader(evalPath).LoadEvalConfig()
	if err != nil {
		t.Fatalf("LoadEvalConfig failed: %v", err)
	}
	if len(cfg.Skills) != 1 || !slices.Equal(cfg.Skills[0].Include, []string{"SKILL.md", "resources/**"}) {
		t.Fatalf("skills[0].include = %v", cfg.Skills)
	}
	if !slices.Equal(cfg.Skills[0].Exclude, []string{"resources/private/**"}) {
		t.Fatalf("skills[0].exclude = %v", cfg.Skills[0].Exclude)
	}
}

func TestLoader_LoadEvalConfig_EngineKwargs(t *testing.T) {
	t.Parallel()

	content := `schema_version: v1alpha1
environment:
  type: none
engine:
  name: codex
  kwargs:
    bypass_sandbox: "1"
    future_key: ok
cases:
  files: []
`

	tmpDir := t.TempDir()
	evalPath := filepath.Join(tmpDir, "eval.yaml")
	if err := os.WriteFile(evalPath, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write temp eval.yaml: %v", err)
	}

	cfg, err := NewLoader(evalPath).LoadEvalConfig()
	if err != nil {
		t.Fatalf("LoadEvalConfig failed: %v", err)
	}
	if got := cfg.Engine.Kwargs["bypass_sandbox"]; got != "1" {
		t.Errorf("engine.kwargs.bypass_sandbox = %q, want %q", got, "1")
	}
	if got := cfg.Engine.Kwargs["future_key"]; got != "ok" {
		t.Errorf("engine.kwargs.future_key = %q, want %q", got, "ok")
	}
}

func TestLoader_LoadEvalConfig_RejectsRemovedLegacyAgentFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name:    "engine.entry",
			content: "schema_version: v1alpha1\nenvironment: {type: none}\nengine: {name: codex, entry: legacy-codex}\ncases: {files: []}\n",
			wantErr: "field entry not found",
		},
		{
			name:    "engine.model.params",
			content: "schema_version: v1alpha1\nenvironment: {type: none}\nengine: {name: codex, model: {provider: openai, name: test-model, params: {reasoning: high}}}\ncases: {files: []}\n",
			wantErr: "field params not found",
		},
		{
			name:    "judge.engine.entry",
			content: "schema_version: v1alpha1\nenvironment: {type: none}\nengine: {name: codex}\njudge: {type: agent_judge, engine: {name: claude_code, entry: legacy-claude}}\ncases: {files: []}\n",
			wantErr: "field entry not found",
		},
		{
			name:    "judge.engine.model.params",
			content: "schema_version: v1alpha1\nenvironment: {type: none}\nengine: {name: codex}\njudge: {type: agent_judge, engine: {name: claude_code, model: {provider: anthropic, name: claude-sonnet-4-6, params: {reasoning: high}}}}\ncases: {files: []}\n",
			wantErr: "field params not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			evalPath := filepath.Join(t.TempDir(), "eval.yaml")
			if err := os.WriteFile(evalPath, []byte(tt.content), 0o600); err != nil {
				t.Fatalf("failed to write temp eval.yaml: %v", err)
			}

			_, err := NewLoader(evalPath).LoadEvalConfig()
			if err == nil {
				t.Fatalf("LoadEvalConfig succeeded, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("LoadEvalConfig error = %q, want substring %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// nolint:funlen // table-driven test cases drive the line count; splitting hurts readability.
func TestLoader_LoadEvalConfig_PassThreshold(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		judgeBlock    string
		wantNil       bool
		wantThreshold float64
	}{
		{
			name: "unset threshold stays nil",
			judgeBlock: `judge:
  type: agent_judge
  model: test-model
  criteria:
    - criterion one
`,
			wantNil: true,
		},
		{
			name: "zero threshold is preserved",
			judgeBlock: `judge:
  type: agent_judge
  model: test-model
  criteria:
    - criterion one
  pass_threshold: 0
`,
			wantThreshold: 0.0,
		},
		{
			name: "non-zero threshold is preserved",
			judgeBlock: `judge:
  type: agent_judge
  model: test-model
  criteria:
    - criterion one
  pass_threshold: 0.85
`,
			wantThreshold: 0.85,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			content := `schema_version: v1alpha1

environment:
  type: none

engine:
  name: claude_code
  model:
    provider: anthropic
    name: claude-sonnet-4-6

cases:
  files:
    - evals/cases/test1.yaml

` + tt.judgeBlock

			tmpDir := t.TempDir()
			evalPath := filepath.Join(tmpDir, "eval.yaml")
			if err := os.WriteFile(evalPath, []byte(content), 0o600); err != nil {
				t.Fatalf("failed to write temp eval.yaml: %v", err)
			}

			loader := NewLoader(evalPath)
			cfg, err := loader.LoadEvalConfig()
			if err != nil {
				t.Fatalf("LoadEvalConfig failed: %v", err)
			}

			if tt.wantNil {
				if cfg.Judge.PassThreshold != nil {
					t.Fatalf("expected nil pass_threshold, got %v", *cfg.Judge.PassThreshold)
				}
				return
			}

			if cfg.Judge.PassThreshold == nil {
				t.Fatal("expected non-nil pass_threshold")
			}
			if *cfg.Judge.PassThreshold != tt.wantThreshold {
				t.Fatalf("expected pass_threshold %v, got %v", tt.wantThreshold, *cfg.Judge.PassThreshold)
			}
		})
	}
}

func TestLoader_LoadEvalConfig_JudgeSkills(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	evalPath := filepath.Join(tmp, "eval.yaml")
	content := `schema_version: v1alpha1

environment:
  type: none

engine:
  name: claude_code

cases:
  files:
    - evals/cases/basic.yaml

judge:
  type: agent_judge
  model: test-model
  skills:
    - source: local_path
      path: evals/fixtures/default-judge
      include: [SKILL.md, "references/**"]
      exclude: ["references/drafts/**"]
    - source: local_path
      path: evals/fixtures/security-judge
      target: ~/.claude/skills/security-judge
  criteria:
    - criterion one
`
	if err := os.WriteFile(evalPath, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write temp eval.yaml: %v", err)
	}

	cfg, err := NewLoader(evalPath).LoadEvalConfig()
	if err != nil {
		t.Fatalf("LoadEvalConfig failed: %v", err)
	}
	if len(cfg.Judge.Skills) != 2 {
		t.Fatalf("Judge.Skills length = %d, want 2", len(cfg.Judge.Skills))
	}
	if got := cfg.Judge.Skills[0].Path; got != "evals/fixtures/default-judge" {
		t.Fatalf("Judge.Skills[0].Path = %q", got)
	}
	if !slices.Equal(cfg.Judge.Skills[0].Include, []string{"SKILL.md", "references/**"}) {
		t.Fatalf("Judge.Skills[0].Include = %v", cfg.Judge.Skills[0].Include)
	}
	if !slices.Equal(cfg.Judge.Skills[0].Exclude, []string{"references/drafts/**"}) {
		t.Fatalf("Judge.Skills[0].Exclude = %v", cfg.Judge.Skills[0].Exclude)
	}
	if got := cfg.Judge.Skills[1].Target; got != "~/.claude/skills/security-judge" {
		t.Fatalf("Judge.Skills[1].Target = %q", got)
	}
}

// nolint:funlen // table-driven matrix over the documented defaults; keeping
// each case inline beats spreading them across helpers.
func TestLoader_LoadEvalConfig_AppliesDefaults(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		evalYAML       string
		wantTimeout    int
		wantMaxTurns   int
		wantParallel   int
		wantWorkspace  string
		wantReportFmts []string
	}{
		{
			name: "omitted cases.defaults inherits 300s timeout and 10 turns",
			evalYAML: `schema_version: v1alpha1
cases:
  files:
    - evals/cases/test1.yaml
`,
			wantTimeout:    300,
			wantMaxTurns:   10,
			wantParallel:   1,
			wantWorkspace:  "",
			wantReportFmts: []string{"json"},
		},
		{
			name: "partial cases.defaults keeps unspecified timeout at 300",
			evalYAML: `schema_version: v1alpha1
cases:
  files:
    - evals/cases/test1.yaml
  defaults:
    max_turns: 5
`,
			wantTimeout:    300,
			wantMaxTurns:   5,
			wantParallel:   1,
			wantWorkspace:  "",
			wantReportFmts: []string{"json"},
		},
		{
			name: "explicit timeout overrides default",
			evalYAML: `schema_version: v1alpha1
cases:
  files:
    - evals/cases/test1.yaml
  defaults:
    timeout_seconds: 600
`,
			wantTimeout:    600,
			wantMaxTurns:   10,
			wantParallel:   1,
			wantWorkspace:  "",
			wantReportFmts: []string{"json"},
		},
		{
			name: "explicit zero timeout falls back to documented default",
			evalYAML: `schema_version: v1alpha1
cases:
  files:
    - evals/cases/test1.yaml
  defaults:
    timeout_seconds: 0
`,
			wantTimeout:    300,
			wantMaxTurns:   10,
			wantParallel:   1,
			wantWorkspace:  "",
			wantReportFmts: []string{"json"},
		},
		{
			name: "explicit negative timeout opts out of the deadline",
			evalYAML: `schema_version: v1alpha1
cases:
  files:
    - evals/cases/test1.yaml
  defaults:
    timeout_seconds: -1
`,
			wantTimeout:    -1,
			wantMaxTurns:   10,
			wantParallel:   1,
			wantWorkspace:  "",
			wantReportFmts: []string{"json"},
		},
		{
			name: "user-supplied report.formats replaces default",
			evalYAML: `schema_version: v1alpha1
cases:
  files:
    - evals/cases/test1.yaml
report:
  formats: [json, junit, html]
`,
			wantTimeout:    300,
			wantMaxTurns:   10,
			wantParallel:   1,
			wantWorkspace:  "",
			wantReportFmts: []string{"json", "junit", "html"},
		},
		{
			name: "user-supplied workspace_mount is preserved (not auto-defaulted)",
			evalYAML: `schema_version: v1alpha1
environment:
  type: none
  workspace_mount: /custom
cases:
  files:
    - evals/cases/test1.yaml
`,
			wantTimeout:    300,
			wantMaxTurns:   10,
			wantParallel:   1,
			wantWorkspace:  "/custom",
			wantReportFmts: []string{"json"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tmpDir := t.TempDir()
			evalPath := filepath.Join(tmpDir, "eval.yaml")
			if err := os.WriteFile(evalPath, []byte(tt.evalYAML), 0o600); err != nil {
				t.Fatalf("failed to write temp eval.yaml: %v", err)
			}

			cfg, err := NewLoader(evalPath).LoadEvalConfig()
			if err != nil {
				t.Fatalf("LoadEvalConfig failed: %v", err)
			}

			if cfg.Cases.Defaults.TimeoutSeconds != tt.wantTimeout {
				t.Errorf("Cases.Defaults.TimeoutSeconds = %d, want %d", cfg.Cases.Defaults.TimeoutSeconds, tt.wantTimeout)
			}
			if cfg.Cases.Defaults.MaxTurns != tt.wantMaxTurns {
				t.Errorf("Cases.Defaults.MaxTurns = %d, want %d", cfg.Cases.Defaults.MaxTurns, tt.wantMaxTurns)
			}
			if cfg.Cases.Parallelism != tt.wantParallel {
				t.Errorf("Cases.Parallelism = %d, want %d", cfg.Cases.Parallelism, tt.wantParallel)
			}
			if cfg.Environment.WorkspaceMount != tt.wantWorkspace {
				t.Errorf("Environment.WorkspaceMount = %q, want %q", cfg.Environment.WorkspaceMount, tt.wantWorkspace)
			}
			if !equalStringSlice(cfg.Report.Formats, tt.wantReportFmts) {
				t.Errorf("Report.Formats = %v, want %v", cfg.Report.Formats, tt.wantReportFmts)
			}
		})
	}
}

func TestLoader_LoadEvalConfig_DefaultExpect(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	evalPath := filepath.Join(tmpDir, "eval.yaml")
	content := `schema_version: v1alpha1
cases:
  files:
    - evals/cases/test1.yaml
  defaults:
    expect:
      must_contain: ["ready"]
      must_not_contain: ["TODO"]
      exit_code: 0
      files_exist: ["result.json"]
      files_not_exist: ["error.log"]
      golden_file: "expected.txt"
      file_contains:
        - path: "result.json"
          content: '"status":"ok"'
`
	if err := os.WriteFile(evalPath, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write temp eval.yaml: %v", err)
	}

	cfg, err := NewLoader(evalPath).LoadEvalConfig()
	if err != nil {
		t.Fatalf("LoadEvalConfig failed: %v", err)
	}

	expect := cfg.Cases.Defaults.Expect
	if !equalStringSlice(expect.MustContain, []string{"ready"}) {
		t.Errorf("MustContain = %v, want [ready]", expect.MustContain)
	}
	if !equalStringSlice(expect.MustNotContain, []string{"TODO"}) {
		t.Errorf("MustNotContain = %v, want [TODO]", expect.MustNotContain)
	}
	if expect.ExitCode == nil || *expect.ExitCode != 0 {
		t.Errorf("ExitCode = %v, want 0", expect.ExitCode)
	}
	if !equalStringSlice(expect.FilesExist, []string{"result.json"}) {
		t.Errorf("FilesExist = %v, want [result.json]", expect.FilesExist)
	}
	if !equalStringSlice(expect.FilesNotExist, []string{"error.log"}) {
		t.Errorf("FilesNotExist = %v, want [error.log]", expect.FilesNotExist)
	}
	if expect.GoldenFile != "expected.txt" {
		t.Errorf("GoldenFile = %q, want expected.txt", expect.GoldenFile)
	}
	if len(expect.FileContains) != 1 ||
		expect.FileContains[0].Path != "result.json" ||
		expect.FileContains[0].Content != `"status":"ok"` {
		t.Errorf("FileContains = %v, want result.json status check", expect.FileContains)
	}
}

func equalStringSlice(a, b []string) bool {
	return slices.Equal(a, b)
}

func TestLoader_LoadCaseConfig(t *testing.T) {
	t.Parallel()
	content := `id: my-test-case
title: My Test Case
description: A test case for validation

input:
  prompt: |
    Say hello to the user.

context:
  files:
    /workspace/test.txt: "test content"

constraints:
  timeout_seconds: 120

expect:
  must_contain:
    - "hello"
  must_not_contain:
    - "error"
`

	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "my-skill")
	evalsDir := filepath.Join(skillDir, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatalf("failed to create cases dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write SKILL.md: %v", err)
	}

	evalPath := filepath.Join(evalsDir, "eval.yaml")
	if err := os.WriteFile(evalPath, []byte("schema_version: v1alpha1\n"), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}

	casePath := filepath.Join(casesDir, "my-case.yaml")
	if err := os.WriteFile(casePath, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write case file: %v", err)
	}

	loader := NewLoader(evalPath)
	cfg, err := loader.LoadCaseConfig("evals/cases/my-case.yaml")
	if err != nil {
		t.Fatalf("LoadCaseConfig failed: %v", err)
	}

	if cfg.ID != "my-test-case" {
		t.Errorf("expected id 'my-test-case', got '%s'", cfg.ID)
	}

	if cfg.Title != "My Test Case" {
		t.Errorf("expected title 'My Test Case', got '%s'", cfg.Title)
	}

	if len(cfg.Input.Prompt) == 0 {
		t.Error("expected prompt to be set")
	}

	if len(cfg.Expect.MustContain) != 1 || cfg.Expect.MustContain[0] != "hello" {
		t.Errorf("expected must_contain ['hello'], got %v", cfg.Expect.MustContain)
	}
}

func TestLoader_LoadCaseConfig_MCPOverrides(t *testing.T) {
	t.Parallel()
	content := `id: project-open
input:
  prompt: Check the project status.

mcp:
  servers:
    - name: project-mgmt
      mode: mocked
      config_ref: evals/fixtures/mcp/project-open.yaml
`

	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "my-skill")
	casesDir := filepath.Join(skillDir, "evals", "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatalf("failed to create cases dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write SKILL.md: %v", err)
	}
	evalPath := filepath.Join(skillDir, "evals", "eval.yaml")
	if err := os.WriteFile(evalPath, []byte("schema_version: v1alpha1\n"), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}
	casePath := filepath.Join(casesDir, "project-open.yaml")
	if err := os.WriteFile(casePath, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write case file: %v", err)
	}

	loader := NewLoader(evalPath)
	cfg, err := loader.LoadCaseConfig("evals/cases/project-open.yaml")
	if err != nil {
		t.Fatalf("LoadCaseConfig failed: %v", err)
	}

	if len(cfg.MCP.Servers) != 1 {
		t.Fatalf("expected 1 mcp server, got %d", len(cfg.MCP.Servers))
	}
	srv := cfg.MCP.Servers[0]
	if srv.Name != "project-mgmt" || srv.Mode != "mocked" || srv.ConfigRef != "evals/fixtures/mcp/project-open.yaml" {
		t.Errorf("unexpected mcp server: %+v", srv)
	}
}

func TestLoader_LoadCaseConfig_NoMCPLeavesServersEmpty(t *testing.T) {
	t.Parallel()
	content := `id: plain-case
input:
  prompt: Say hello.
`

	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "my-skill")
	casesDir := filepath.Join(skillDir, "evals", "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatalf("failed to create cases dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write SKILL.md: %v", err)
	}
	evalPath := filepath.Join(skillDir, "evals", "eval.yaml")
	if err := os.WriteFile(evalPath, []byte("schema_version: v1alpha1\n"), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}
	casePath := filepath.Join(casesDir, "plain-case.yaml")
	if err := os.WriteFile(casePath, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write case file: %v", err)
	}

	loader := NewLoader(evalPath)
	cfg, err := loader.LoadCaseConfig("evals/cases/plain-case.yaml")
	if err != nil {
		t.Fatalf("LoadCaseConfig failed: %v", err)
	}
	if len(cfg.MCP.Servers) != 0 {
		t.Errorf("expected no mcp servers, got %d", len(cfg.MCP.Servers))
	}
}

func TestLoader_LoadAllCases(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "my-skill")
	evalsDir := filepath.Join(skillDir, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatalf("failed to create cases dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write SKILL.md: %v", err)
	}

	// Create eval.yaml
	evalContent := `schema_version: v1alpha1

environment:
  type: none

engine:
  name: claude_code
  model:
    provider: anthropic
    name: test

cases:
  files:
    - evals/cases/case1.yaml
    - evals/cases/case2.yaml

judge:
  type: rule_based
`
	evalPath := filepath.Join(evalsDir, "eval.yaml")
	if err := os.WriteFile(evalPath, []byte(evalContent), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}

	// Create case files
	case1 := `id: case-1
input:
  prompt: Test prompt 1
`
	case2 := `id: case-2
input:
  prompt: Test prompt 2
`
	if err := os.WriteFile(filepath.Join(casesDir, "case1.yaml"), []byte(case1), 0o600); err != nil {
		t.Fatalf("failed to write case1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(casesDir, "case2.yaml"), []byte(case2), 0o600); err != nil {
		t.Fatalf("failed to write case2: %v", err)
	}

	loader := NewLoader(evalPath)
	cfg, err := loader.LoadEvalConfig()
	if err != nil {
		t.Fatalf("LoadEvalConfig failed: %v", err)
	}

	cases, err := loader.LoadAllCases(cfg)
	if err != nil {
		t.Fatalf("LoadAllCases failed: %v", err)
	}

	if len(cases) != 2 {
		t.Errorf("expected 2 cases, got %d", len(cases))
	}

	if cases[0].ID != "case-1" {
		t.Errorf("expected first case id 'case-1', got '%s'", cases[0].ID)
	}

	if cases[1].ID != "case-2" {
		t.Errorf("expected second case id 'case-2', got '%s'", cases[1].ID)
	}
}

func TestLoader_LoadAll(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "my-skill")
	evalsDir := filepath.Join(skillDir, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatalf("failed to create cases dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write SKILL.md: %v", err)
	}

	evalContent := `schema_version: v1alpha1

environment:
  type: none

engine:
  name: claude_code
  model:
    provider: anthropic
    name: test

cases:
  files:
    - evals/cases/test.yaml

judge:
  type: rule_based
`
	evalPath := filepath.Join(evalsDir, "eval.yaml")
	if err := os.WriteFile(evalPath, []byte(evalContent), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}

	caseContent := `id: test
input:
  prompt: Test
`
	if err := os.WriteFile(filepath.Join(casesDir, "test.yaml"), []byte(caseContent), 0o600); err != nil {
		t.Fatalf("failed to write case: %v", err)
	}

	loader := NewLoader(evalPath)
	result, err := loader.LoadAll()
	if err != nil {
		t.Fatalf("LoadAll failed: %v", err)
	}

	if result.Eval == nil {
		t.Error("expected Eval to be set")
	}

	if len(result.Cases) != 1 {
		t.Errorf("expected 1 case, got %d", len(result.Cases))
	}
}

func TestLoader_RejectsCaseFilePathEscape(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	skillDir := filepath.Join(root, "skill")
	if err := os.MkdirAll(filepath.Join(skillDir, "evals", "cases"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loader := NewLoader(filepath.Join(skillDir, "evals", "eval.yaml"))

	tests := []struct {
		name string
		path string
	}{
		{name: "parent", path: "../outside.yaml"},
		{name: "nested parent", path: "evals/cases/../../outside.yaml"},
		{name: "absolute", path: filepath.Join(root, "outside.yaml")},
		{name: "windows absolute", path: `C:\outside.yaml`},
		{name: "windows drive relative", path: `C:outside.yaml`},
		{name: "windows parent", path: `..\outside.yaml`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := loader.LoadCaseConfig(tt.path); err == nil || !strings.Contains(err.Error(), "invalid case file path") {
				t.Fatalf("LoadCaseConfig(%q) error = %v, want path validation error", tt.path, err)
			}
		})
	}
}

func TestLoader_AllowsCaseFileWithinSkillDir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	skillDir := filepath.Join(root, "skill")
	casePath := filepath.Join(skillDir, "evals", "cases", "inside.yaml")
	if err := os.MkdirAll(filepath.Dir(casePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(casePath, []byte("id: inside\ninput:\n  prompt: hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := NewLoader(filepath.Join(skillDir, "evals", "eval.yaml")).LoadCaseConfig("evals/cases/inside.yaml")
	if err != nil {
		t.Fatalf("LoadCaseConfig returned error: %v", err)
	}
	if cfg.ID != "inside" {
		t.Fatalf("case ID = %q, want inside", cfg.ID)
	}
}

// TestLoader_CaseFileSymlinks covers case files reached through symbolic
// links. The file outside the skill directory is a loadable case, so a link
// that was followed would return that case instead of an error.
func TestLoader_CaseFileSymlinks(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	skillDir := filepath.Join(base, "skill")
	outsideDir := filepath.Join(base, "outside")
	for path, content := range map[string]string{
		filepath.Join(skillDir, "SKILL.md"):                      "# skill\n",
		filepath.Join(skillDir, "evals", "cases", "inside.yaml"): "id: inside\ninput:\n  prompt: hello\n",
		filepath.Join(outsideDir, "outside.yaml"):                "id: outside\ninput:\n  prompt: hello\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name   string
		link   string // symbolic link to create, relative to the skill directory
		target string // what the link points to
		path   string // cases.files entry
		wantID string // empty when the entry must not load
	}{
		{name: "file link with an absolute target outside", link: "evals/cases/abs.yaml", target: filepath.Join(outsideDir, "outside.yaml"), path: "evals/cases/abs.yaml"},
		{name: "file link with a relative target outside", link: "evals/cases/rel.yaml", target: "../../../outside/outside.yaml", path: "evals/cases/rel.yaml"},
		{name: "link chain ending outside", link: "evals/cases/chain.yaml", target: "rel.yaml", path: "evals/cases/chain.yaml"},
		{name: "directory link outside", link: "evals/linked", target: outsideDir, path: "evals/linked/outside.yaml"},
		{name: "file link inside", link: "evals/cases/alias.yaml", target: "inside.yaml", path: "evals/cases/alias.yaml", wantID: "inside"},
		{name: "directory link inside", link: "evals/alias", target: "cases", path: "evals/alias/inside.yaml", wantID: "inside"},
	}
	for _, tt := range tests {
		if err := os.Symlink(tt.target, filepath.Join(skillDir, filepath.FromSlash(tt.link))); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	loader := NewLoader(filepath.Join(skillDir, "evals", "eval.yaml"))

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := loader.LoadCaseConfig(tt.path)
			if tt.wantID != "" {
				if err != nil || cfg.ID != tt.wantID {
					t.Fatalf("LoadCaseConfig(%q) = %+v, %v; want case %q", tt.path, cfg, err, tt.wantID)
				}
				return
			}
			if err == nil {
				t.Fatalf("LoadCaseConfig(%q) loaded case %q through a link that leaves the skill directory", tt.path, cfg.ID)
			}
			// The read itself must fail: nothing outside reaches the YAML decoder.
			if !strings.Contains(err.Error(), "failed to read case file") {
				t.Fatalf("LoadCaseConfig(%q) error = %v, want a read error", tt.path, err)
			}
		})
	}
}

func TestLoader_EvalDir(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "sample-skill")
	evalPath := filepath.Join(skillDir, "evals", "eval.yaml")
	if err := os.MkdirAll(filepath.Dir(evalPath), 0o755); err != nil {
		t.Fatalf("failed to create dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# sample skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write SKILL.md: %v", err)
	}
	if err := os.WriteFile(evalPath, []byte("schema_version: v1alpha1\n"), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}

	loader := NewLoader(evalPath)
	if loader.EvalDir() != filepath.Dir(evalPath) {
		t.Errorf("expected EvalDir '%s', got '%s'", filepath.Dir(evalPath), loader.EvalDir())
	}

	if loader.CasesDir() != filepath.Join(skillDir, "evals", "cases") {
		t.Errorf("expected CasesDir '%s', got '%s'", filepath.Join(skillDir, "evals", "cases"), loader.CasesDir())
	}

	if loader.SkillDir() != skillDir {
		t.Errorf("expected SkillDir '%s', got '%s'", skillDir, loader.SkillDir())
	}

	if loader.FixtureDir() != filepath.Join(skillDir, "evals", "fixtures") {
		t.Errorf("expected FixtureDir '%s', got '%s'", filepath.Join(skillDir, "evals", "fixtures"), loader.FixtureDir())
	}
}

func TestLoader_FixtureDirUsesActualEvalDir(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "sample-skill")
	evalPath := filepath.Join(skillDir, "benchmarks", "eval.yaml")
	if err := os.MkdirAll(filepath.Dir(evalPath), 0o755); err != nil {
		t.Fatalf("failed to create dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# sample skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write SKILL.md: %v", err)
	}
	if err := os.WriteFile(evalPath, []byte("schema_version: v1alpha1\n"), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}

	loader := NewLoader(evalPath)
	want := filepath.Join(filepath.Dir(evalPath), "fixtures")
	if loader.FixtureDir() != want {
		t.Errorf("expected FixtureDir '%s', got '%s'", want, loader.FixtureDir())
	}
}

func TestLoader_FileNotFound(t *testing.T) {
	t.Parallel()
	loader := NewLoader("/nonexistent/eval.yaml")
	_, err := loader.LoadEvalConfig()
	if err == nil {
		t.Error("expected error for nonexistent file")
	}
}

func TestLoader_InvalidYAML(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	evalPath := filepath.Join(tmpDir, "eval.yaml")
	if err := os.WriteFile(evalPath, []byte("invalid: [yaml: content"), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}

	loader := NewLoader(evalPath)
	_, err := loader.LoadEvalConfig()
	if err == nil {
		t.Error("expected error for invalid YAML")
	}
}

func TestLoader_SkillDirFallback(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	evalPath := filepath.Join(tmpDir, "level1", "level2", "evals", "eval.yaml")

	loader := NewLoader(evalPath)

	if loader.SkillDir() != filepath.Dir(filepath.Dir(evalPath)) {
		t.Errorf("expected fallback SkillDir '%s', got '%s'", filepath.Dir(filepath.Dir(evalPath)), loader.SkillDir())
	}
}

func TestLoader_SkillDirSearchDepthLimit(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	rootSkillDir := filepath.Join(tmpDir, "root-skill")
	if err := os.MkdirAll(rootSkillDir, 0o755); err != nil {
		t.Fatalf("failed to create root skill dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rootSkillDir, "SKILL.md"), []byte("# root skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write root SKILL.md: %v", err)
	}

	deepEvalDir := rootSkillDir
	for i := range maxSkillDirSearchDepth + 2 {
		deepEvalDir = filepath.Join(deepEvalDir, fmt.Sprintf("level-%d", i))
	}
	evalPath := filepath.Join(deepEvalDir, "evals", "eval.yaml")

	loader := NewLoader(evalPath)
	want := filepath.Dir(filepath.Dir(evalPath))
	if loader.SkillDir() != want {
		t.Errorf("expected depth-limited fallback SkillDir '%s', got '%s'", want, loader.SkillDir())
	}
}

func TestLoader_SkillName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		skillMD   *string // nil => no SKILL.md file written
		wantName  string
		wantFound bool
	}{
		{
			name:      "frontmatter name differs from dir basename",
			skillMD:   new("---\nname: code-stats\ndescription: stuff\n---\n\n# Body\n"),
			wantName:  "code-stats",
			wantFound: true,
		},
		{
			name:      "frontmatter without name field",
			skillMD:   new("---\ndescription: stuff\n---\n\n# Body\n"),
			wantName:  "",
			wantFound: false,
		},
		{
			name:      "empty name value",
			skillMD:   new("---\nname: \"\"\n---\n"),
			wantName:  "",
			wantFound: false,
		},
		{
			name:      "no frontmatter fence",
			skillMD:   new("# Just a heading\n"),
			wantName:  "",
			wantFound: false,
		},
		{
			name:      "missing SKILL.md",
			skillMD:   nil,
			wantName:  "",
			wantFound: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Use a directory basename that never matches a frontmatter name,
			// so a non-fallback result must come from SKILL.md.
			skillDir := filepath.Join(t.TempDir(), "dir-basename")
			if err := os.MkdirAll(skillDir, 0o755); err != nil {
				t.Fatalf("failed to create skill dir: %v", err)
			}
			if tt.skillMD != nil {
				if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(*tt.skillMD), 0o600); err != nil {
					t.Fatalf("failed to write SKILL.md: %v", err)
				}
			}

			loader := &Loader{skillDir: skillDir}
			gotName, gotFound := loader.SkillName()
			if gotName != tt.wantName || gotFound != tt.wantFound {
				t.Errorf("SkillName() = (%q, %t), want (%q, %t)", gotName, gotFound, tt.wantName, tt.wantFound)
			}
		})
	}
}

// writeUnknownKeySkill lays out a Skill with eval.yaml and one case file and
// returns a loader for it.
func writeUnknownKeySkill(t *testing.T, evalContent, caseContent string) *Loader {
	t.Helper()
	skillDir := filepath.Join(t.TempDir(), "typo-skill")
	casesDir := filepath.Join(skillDir, "evals", "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for path, content := range map[string]string{
		filepath.Join(skillDir, "SKILL.md"):           "# skill\n",
		filepath.Join(skillDir, "evals", "eval.yaml"): evalContent,
		filepath.Join(casesDir, "typo.yaml"):          caseContent,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return NewLoader(filepath.Join(skillDir, "evals", "eval.yaml"))
}

// A misspelled top-level block must fail loading; before, it was dropped and
// the case ran with no judge and passed with zero checks (#365).
func TestLoader_RejectsUnknownTopLevelKeys(t *testing.T) {
	t.Parallel()

	const validEval = "schema_version: v1alpha1\nenvironment:\n  type: none\nengine:\n  name: claude_code\ncases:\n  files: [evals/cases/typo.yaml]\n"
	const validCase = "id: typo\ninput:\n  prompt: hi\n"

	caseErr := func(t *testing.T, caseContent string) error {
		t.Helper()
		cfg, err := writeUnknownKeySkill(t, validEval, caseContent).LoadCaseConfig("evals/cases/typo.yaml")
		if err != nil {
			return err
		}
		return NewValidator().ValidateCaseConfig(cfg)
	}

	t.Run("case file", func(t *testing.T) {
		t.Parallel()
		if err := caseErr(t, validCase+"judgez:\n  type: rule_based\n"); err == nil || !strings.Contains(err.Error(), `line 4: field judgez not found`) {
			t.Fatalf("ValidateCaseConfig error = %v, want unknown field \"judgez\" (line 4)", err)
		}
	})

	t.Run("eval.yaml", func(t *testing.T) {
		t.Parallel()
		_, err := writeUnknownKeySkill(t, validEval+"judgez:\n  type: rule_based\n", validCase).LoadEvalConfig()
		if err == nil || !strings.Contains(err.Error(), `field judgez not found`) {
			t.Fatalf("ValidateEvalConfig error = %v, want unknown field \"judgez\"", err)
		}
	})

	t.Run("typo inside a merge", func(t *testing.T) {
		t.Parallel()
		if err := caseErr(t, validCase+"<<: {judgez: []}\n"); err == nil || !strings.Contains(err.Error(), `field judgez not found`) {
			t.Fatalf("ValidateCaseConfig error = %v, want unknown field \"judgez\" from the merge", err)
		}
	})

	t.Run("typo inside a merged alias", func(t *testing.T) {
		t.Parallel()
		content := "id: typo\ninput: &in\n  prompt: hi\n<<: [*in]\n"
		if err := caseErr(t, content); err == nil || !strings.Contains(err.Error(), `field prompt not found`) {
			t.Fatalf("ValidateCaseConfig error = %v, want unknown field \"prompt\" merged from the alias", err)
		}
	})

	t.Run("valid merge passes", func(t *testing.T) {
		t.Parallel()
		cfg, err := writeUnknownKeySkill(t, validEval, validCase+"<<: {title: from merge}\n").LoadCaseConfig("evals/cases/typo.yaml")
		if err != nil {
			t.Fatalf("LoadCaseConfig with a merge key: %v", err)
		}
		if cfg.Title != "from merge" {
			t.Fatalf("title = %q, want the merged value", cfg.Title)
		}
		if err := NewValidator().ValidateCaseConfig(cfg); err != nil {
			t.Fatalf("ValidateCaseConfig with a valid merge: %v", err)
		}
	})
}

func TestLoader_RepeatedMergedAliasReportedOnce(t *testing.T) {
	t.Parallel()

	const evalContent = "schema_version: v1alpha1\nenvironment:\n  type: none\nengine:\n  name: claude_code\ncases:\n  files: [evals/cases/typo.yaml]\n"
	content := "id: typo\ninput: &in\n  prompt: hi\n<<: [*in, *in]\n"
	_, err := writeUnknownKeySkill(t, evalContent, content).LoadCaseConfig("evals/cases/typo.yaml")
	if err == nil || strings.Count(err.Error(), "field prompt not found") != 1 {
		t.Fatalf("error = %v, want one diagnostic for the twice-merged alias", err)
	}
}

func TestValidator_AliasedCaseKeys(t *testing.T) {
	t.Parallel()
	const evalContent = "schema_version: v1alpha1\nenvironment:\n  type: none\nengine:\n  name: claude_code\ncases:\n  files: [evals/cases/typo.yaml]\n"
	for _, tt := range []struct {
		name    string
		content string
		wantErr string
	}{
		{"unknown key with known anchor", "id: typo\ninput: {prompt: &id judgez}\n*id: []\n", `line 3: field judgez not found`},
		{"known key with unknown anchor", "id: typo\ninput: {prompt: &key title}\n*key: aliased title\n", ""},
		{"unknown key inside merge", "id: typo\ninput: {prompt: &id judgez}\n<<: {*id: []}\n", `line 3: field judgez not found`},
		{"null judges alias", "id: typo\ninput: {prompt: &anchor judges}\n*anchor: null\n", "judges must contain at least one member"},
		{"singular judge alias with judges", "id: typo\ninput: {prompt: &anchor judge}\n*anchor: {}\njudges: null\n", "judge and judges cannot be configured together"},
		{"judge anchor on another field", "id: typo\ninput: {prompt: &judges title}\n*judges: aliased title\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := writeUnknownKeySkill(t, evalContent, tt.content).LoadCaseConfig("evals/cases/typo.yaml")
			if err == nil {
				err = NewValidator().ValidateCaseConfig(cfg)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if cfg.Title != "aliased title" {
					t.Fatalf("title = %q, validation error = %v", cfg.Title, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validation error = %v, want %s", err, tt.wantErr)
			}
		})
	}
}

func TestValidator_AliasedEvalKey(t *testing.T) {
	t.Parallel()
	const evalContent = "schema_version: &cases v1alpha1\nenvironment: {type: none}\nengine: {name: claude_code}\ncases: {files: [evals/cases/typo.yaml]}\n*cases: []\n"
	_, err := writeUnknownKeySkill(t, evalContent, "id: typo\ninput: {prompt: hi}\n").LoadEvalConfig()
	if err == nil || !strings.Contains(err.Error(), `line 5: field v1alpha1 not found`) {
		t.Fatalf("validation error = %v, want unknown aliased key on line 5", err)
	}
}

func TestLoader_StrictNestedFieldsAndMergedPresence(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, content, wantErr string
	}{
		{"nested typo", "input: {promt: hello}\n", "field promt not found"},
		{"nested merge typo", "input: {<<: {promt: hello}}\n", "field promt not found"},
		{"free form files", "input: {prompt: hello}\ncontext: {files: {arbitrary.txt: content}}\n", ""},
		{"merged null judges", "input: {prompt: hello}\n<<: {judges: null}\n", "judges must contain at least one member"},
		{"merged mixed judges", "input: {prompt: hello}\n<<: [{judge: {}}, {judges: null}]\n", "judge and judges cannot be configured together"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := writeUnknownKeySkill(t, "", tt.content).LoadCaseConfig("evals/cases/typo.yaml")
			if err == nil {
				err = NewValidator().ValidateCaseConfig(cfg)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want %s", err, tt.wantErr)
			}
		})
	}
}

func TestLoader_StrictEvalFieldsAndMergedPresence(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, extra, wantErr string }{
		{"nested typo", "report: {formts: [json]}\n", "field formts not found"},
		{"free form kwargs", "engine: {name: codex, kwargs: {arbitrary_option: true}}\n", ""},
		{"merged null judges", "<<: {judges: null}\n", "judges must contain at least one member"},
		{"mixed merged judges", "judge: {}\n<<: {judges: null}\n", "judge and judges cannot be configured together"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			content := "schema_version: v1alpha1\nenvironment: {type: none}\ncases: {files: [evals/cases/typo.yaml]}\n<<: {engine: {name: codex}}\n"
			// Keep one merge key when this row supplies its own merge.
			if strings.Contains(tt.extra, "<<:") {
				content = strings.ReplaceAll(content, "<<: {engine: {name: codex}}", "engine: {name: codex}")
			}
			cfg, err := writeUnknownKeySkill(t, content+tt.extra, "input: {prompt: hi}\n").LoadEvalConfig()
			if err == nil {
				err = NewValidator().ValidateEvalConfig(cfg)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error=%v, want %s", err, tt.wantErr)
			}
		})
	}
}

func TestLoader_SelectedCasesDecodeOnlyMetadataBeforeFiltering(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, content, id string }{
		{"filename fallback", "input: {prompt: hello}\njudgez: []\n", "typo"},
		{"merged ID", "<<: {id: merged}\ninput: {promt: hello}\n", "merged"},
		{"aliased ID", "title: &value aliased\nid: *value\ninput: wrong-type\n", "aliased"},
		{"aliased ID key", "title: &key id\n*key: keyed\ninput: wrong-type\n", "keyed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			loader := writeUnknownKeySkill(t, "", tt.content)
			eval := &EvalConfig{Cases: CasesConfig{Files: []string{"evals/cases/typo.yaml"}}}
			cases, err := loader.LoadSelectedCases(eval, func(id string) bool {
				if id != tt.id {
					t.Errorf("ID = %q, want %q", id, tt.id)
				}
				return false
			})
			if err != nil || len(cases) != 0 {
				t.Fatalf("excluded case: cases=%v, err=%v", cases, err)
			}
			if _, err := loader.LoadSelectedCases(eval, func(string) bool { return true }); err == nil {
				t.Fatal("selected malformed case loaded")
			}
			if _, err := loader.LoadAllCases(eval); err == nil {
				t.Fatal("full-suite load accepted malformed case")
			}
		})
	}
}

func TestValidator_AliasedEvalJudgesCannotBeNull(t *testing.T) {
	t.Parallel()
	const evalContent = "schema_version: v1alpha1\nenvironment: {type: none, metadata: {label: &anchor judges}}\nengine: {name: claude_code}\ncases: {files: [evals/cases/typo.yaml]}\n*anchor: null\n"
	cfg, err := writeUnknownKeySkill(t, evalContent, "id: typo\ninput: {prompt: hi}\n").LoadEvalConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := NewValidator().ValidateEvalConfig(cfg); err == nil || !strings.Contains(err.Error(), "judges must contain at least one member") {
		t.Fatalf("validation error = %v, want explicit-null judges error", err)
	}
}
