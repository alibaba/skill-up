package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/evaluator"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/ui"
	"github.com/alibaba/skill-up/internal/userconfig"
)

const (
	agentJudgeType         = "agent_judge"
	testEngineClaudeCode   = "claude_code"
	testRuntimeOpenSandbox = "opensandbox"
	testFlagBoolTrue       = "true"
)

func TestRunCommand_UsesUsageAwareArgs(t *testing.T) {
	t.Parallel()

	if runCmd.Args == nil {
		t.Fatal("expected run command args validator to be configured")
	}
}

func TestLoadRunInputsRejectsMalformedCasePatterns(t *testing.T) {
	for _, flag := range []string{"include-case-name", "exclude-case-name"} {
		for _, auto := range []bool{false, true} {
			for _, pattern := range []string{"[abc", "trailing\\", "[z-a", "[]"} {
				t.Run(fmt.Sprintf("%s/auto=%t/%s", flag, auto, pattern), func(t *testing.T) {
					cmd := newRunPhaseTestCommand(t)
					for _, value := range []string{"*", pattern} {
						if err := cmd.Flags().Set(flag, value); err != nil {
							t.Fatal(err)
						}
					}
					if err := cmd.Flags().Set("auto", strconv.FormatBool(auto)); err != nil {
						t.Fatal(err)
					}
					_, _, _, err := loadRunInputs(cmd.Context(), cmd, []string{filepath.Join(t.TempDir(), "missing.yaml")})
					want := fmt.Sprintf("invalid --%s pattern %q", flag, pattern)
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("error = %v, want %s before reading any files", err, want)
					}
				})
			}
		}
	}
}

func newRunPhaseTestCommand(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: "run"}
	cmd.SetContext(userconfig.WithContext(context.Background(), userconfig.Config{}, nil))
	cmd.Flags().StringArray("include-case-name", nil, "")
	cmd.Flags().StringArray("exclude-case-name", nil, "")
	cmd.Flags().Bool("auto", false, "")
	cmd.Flags().StringArray("format", nil, "")
	cmd.Flags().String("output-dir", "", "")
	cmd.Flags().String("workspace", "", "")
	cmd.Flags().String("engine", "", "")
	cmd.Flags().String(runtimeFlagName, "", "")
	cmd.Flags().String("provider", "", "")
	cmd.Flags().String("model", "", "")
	cmd.Flags().String("api-key", "", "")
	cmd.Flags().Int("parallelism", 0, "")
	cmd.Flags().Bool("baseline", false, "")
	cmd.Flags().SetNormalizeFunc(normalizeRunFlagName)
	cmd.Flags().StringArray(runtimeKwargFlagName, nil, "")
	var verbose verbosityValue
	cmd.Flags().VarP(&verbose, "verbose", "v", "")
	cmd.Flags().Lookup("verbose").NoOptDefVal = testFlagBoolTrue
	cmd.Flags().Int("iteration", 0, "")
	cmd.Flags().Bool("no-delete", false, "")
	cmd.Flags().Bool("dry-run", false, "")
	cmd.Flags().String(eventLogFlagName, "", "")
	cmd.Flags().StringArray(eventAttributeFlagName, nil, "")
	return cmd
}

// Exercise the run command path with the same input for both selections,
// without starting an agent or making a paid model call.
func TestRunAutoDuplicateEvalIDs(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeSkillFile(t, root, "evals/evals.json", makeEvalsJSON(t, "example", []int{1, 2, 2}))

	run := func(t *testing.T, caseID string) (string, error) {
		t.Helper()
		outputDir := filepath.Join(t.TempDir(), "output")
		cmd := newRunPhaseTestCommand(t)
		cmd.RunE = runCmd.RunE
		cmd.SetArgs([]string{"--auto", "--dry-run", "--include-case-name", caseID, "--output-dir", outputDir, root})

		stdout, err := captureStdout(t, cmd.Execute)
		if _, statErr := os.Stat(outputDir); !os.IsNotExist(statErr) {
			t.Fatalf("dry run created output directory or could not check it: %v", statErr)
		}
		return stdout, err
	}

	t.Run("selected duplicate", func(t *testing.T) {
		const wantErr = "duplicate eval ID 2: both entries map to case-2"
		stdout, err := run(t, "case-2")
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("run --auto error = %v, want %q", err, wantErr)
		}
		if strings.Contains(stdout, "Would run") {
			t.Fatalf("run --auto planned cases after rejecting a duplicate: %q", stdout)
		}
	})
	t.Run("unselected duplicate", func(t *testing.T) {
		stdout, err := run(t, "case-1")
		if err != nil {
			t.Fatalf("run --auto with only a unique case selected: %v", err)
		}
		if !strings.Contains(stdout, "Would run 1 case(s)") ||
			!strings.Contains(stdout, "  - case-1\n") || strings.Contains(stdout, "  - case-2\n") {
			t.Fatalf("run --auto plan = %q, want only case-1", stdout)
		}
	})
}

func TestRunEvalDryRunLoadsFiltersAndSkipsAgentSetup(t *testing.T) {
	cmd := newRunPhaseTestCommand(t)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Flags().Set("dry-run", testFlagBoolTrue); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("include-case-name", "analyze-*"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("engine", "codex"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("model", "openai/gpt-5"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("parallelism", "1"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set(runtimeFlagName, "none"); err != nil {
		t.Fatal(err)
	}

	var uiOut bytes.Buffer
	origUIOutput := ui.Output
	ui.Output = &uiOut
	t.Cleanup(func() { ui.Output = origUIOutput })

	stdout, err := captureStdout(t, func() error {
		return runEval(cmd, []string{testEvalPath})
	})
	if err != nil {
		t.Fatalf("runEval dry-run returned error: %v", err)
	}
	if !strings.Contains(uiOut.String(), "Loaded 1 case(s) | engine: codex | model: openai/gpt-5") {
		t.Fatalf("UI output = %q, want loaded dry-run summary", uiOut.String())
	}
	if !strings.Contains(stdout, "Would run 1 case(s) with agent codex") ||
		!strings.Contains(stdout, "  - analyze-directory") {
		t.Fatalf("stdout = %q, want dry-run case list", stdout)
	}
	// The example enables benchmark mode, so each case also runs without the skill.
	if want := "Planned case executions: 2 (1 case(s) x 2 configuration(s) [with_skill, without_skill] x 1 iteration(s))"; !strings.Contains(stdout, want) {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
}

func TestRunEvalDryRunCountsPlannedCaseExecutions(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	casesDir := filepath.Join(root, "evals", "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalYAML := `schema_version: v1alpha1
environment:
  type: none
engine:
  name: codex
  model:
    provider: openai
    name: gpt-5
cases:
  files:
    - evals/cases/one.yaml
    - evals/cases/two.yaml
    - evals/cases/three.yaml
`
	if err := os.WriteFile(filepath.Join(root, "evals", "eval.yaml"), []byte(evalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"one", "two", "three"} {
		if err := os.WriteFile(filepath.Join(casesDir, id+".yaml"), []byte("id: "+id+"\ninput:\n  prompt: hello\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	origUIOutput := ui.Output
	ui.Output = io.Discard
	t.Cleanup(func() { ui.Output = origUIOutput })

	for _, tc := range []struct {
		name    string
		flags   map[string]string
		want    string
		wantErr string
	}{
		{name: "default", want: "Planned case executions: 3 (3 case(s) x 1 configuration(s) [with_skill] x 1 iteration(s))"},
		{name: "baseline", flags: map[string]string{"baseline": testFlagBoolTrue}, want: "Planned case executions: 6 (3 case(s) x 2 configuration(s) [with_skill, without_skill] x 1 iteration(s))"},
		{name: "iterations", flags: map[string]string{"iteration": "5"}, want: "Planned case executions: 15 (3 case(s) x 1 configuration(s) [with_skill] x 5 iteration(s))"},
		{name: "baseline and iterations", flags: map[string]string{"baseline": testFlagBoolTrue, "iteration": "5"}, want: "Planned case executions: 30 (3 case(s) x 2 configuration(s) [with_skill, without_skill] x 5 iteration(s))"},
		{name: "filtered cases", flags: map[string]string{"include-case-name": "t*", "iteration": "2"}, want: "Planned case executions: 4 (2 case(s) x 1 configuration(s) [with_skill] x 2 iteration(s))"},
		{name: "negative iteration", flags: map[string]string{"iteration": "-1"}, wantErr: "invalid --iteration -1: must be >= 0"},
		{name: "unsupported format", flags: map[string]string{"format": "typo"}, wantErr: `unsupported --format "typo"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newRunPhaseTestCommand(t)
			if err := cmd.Flags().Set("dry-run", testFlagBoolTrue); err != nil {
				t.Fatal(err)
			}
			for name, value := range tc.flags {
				if err := cmd.Flags().Set(name, value); err != nil {
					t.Fatal(err)
				}
			}
			stdout, err := captureStdout(t, func() error { return runEval(cmd, []string{root}) })
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("runEval error = %v, want %q", err, tc.wantErr)
				}
				if strings.Contains(stdout, "Would run") {
					t.Fatalf("stdout = %q, want no plan for an invalid flag", stdout)
				}
				return
			}
			if err != nil {
				t.Fatalf("runEval dry-run returned error: %v", err)
			}
			if !strings.Contains(stdout, tc.want) {
				t.Fatalf("stdout = %q, want %q", stdout, tc.want)
			}
		})
	}
}

func TestRunEvalKeepsNonExactVersionCompatibleAfterEngineOverride(t *testing.T) {
	tests := []struct {
		name       string
		yamlEngine string
		cliEngine  string
	}{
		{
			name:       "supported YAML engine overridden by unsupported engine",
			yamlEngine: "codex",
			cliEngine:  "qodercli",
		},
		{
			name:       "unsupported YAML engine overridden by supported engine",
			yamlEngine: "qodercli",
			cliEngine:  "codex",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeAutoModeSkill(t, root)
			evalsDir := filepath.Join(root, "evals")
			casesDir := filepath.Join(evalsDir, "cases")
			if err := os.MkdirAll(casesDir, 0o755); err != nil {
				t.Fatal(err)
			}
			evalYAML := fmt.Sprintf(`schema_version: v1alpha1
environment:
  type: none
engine:
  name: %s
  version: latest
cases:
  files:
    - evals/cases/basic.yaml
`, tt.yamlEngine)
			if err := os.WriteFile(filepath.Join(evalsDir, "eval.yaml"), []byte(evalYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(casesDir, "basic.yaml"), []byte("id: basic\ninput:\n  prompt: hello\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			cmd := newRunPhaseTestCommand(t)
			if err := cmd.Flags().Set("dry-run", testFlagBoolTrue); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Flags().Set("engine", tt.cliEngine); err != nil {
				t.Fatal(err)
			}
			if _, err := captureStdout(t, func() error { return runEval(cmd, []string{root}) }); err != nil {
				t.Fatalf("runEval() error = %v, want non-exact version compatibility", err)
			}
		})
	}
}

func TestRunEvalCLIModelSkipsSupersededYAMLModelReference(t *testing.T) {
	t.Setenv("MISSING_MODEL", "")
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	evalsDir := filepath.Join(root, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalYAML := `schema_version: v1alpha1
environment:
  type: none
engine:
  name: claude_code
  model:
    provider: anthropic
    name: "${MISSING_MODEL:?must set}"
cases:
  files:
    - evals/cases/basic.yaml
`
	if err := os.WriteFile(filepath.Join(evalsDir, "eval.yaml"), []byte(evalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(casesDir, "basic.yaml"), []byte("id: basic\ninput:\n  prompt: hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := newRunPhaseTestCommand(t)
	if err := cmd.Flags().Set("dry-run", testFlagBoolTrue); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("model", "claude-sonnet-4-6"); err != nil {
		t.Fatal(err)
	}

	if _, err := captureStdout(t, func() error { return runEval(cmd, []string{root}) }); err != nil {
		t.Fatalf("explicit --model should bypass stale YAML model reference: %v", err)
	}
}

func TestRunEvalCLIProviderSkipsOnlySupersededYAMLProviderReference(t *testing.T) {
	t.Setenv("MISSING_PROVIDER", "")
	t.Setenv("MODEL_NAME", "resolved-model")
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	evalsDir := filepath.Join(root, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalYAML := `schema_version: v1alpha1
environment:
  type: none
engine:
  name: claude_code
  model:
    provider: "${MISSING_PROVIDER:?must set}"
    name: "${MODEL_NAME}"
cases:
  files:
    - evals/cases/basic.yaml
`
	if err := os.WriteFile(filepath.Join(evalsDir, "eval.yaml"), []byte(evalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(casesDir, "basic.yaml"), []byte("id: basic\ninput:\n  prompt: hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := newRunPhaseTestCommand(t)
	if err := cmd.Flags().Set("dry-run", testFlagBoolTrue); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("provider", "dashscope"); err != nil {
		t.Fatal(err)
	}

	var uiOut bytes.Buffer
	origUIOutput := ui.Output
	ui.Output = &uiOut
	t.Cleanup(func() { ui.Output = origUIOutput })
	if _, err := captureStdout(t, func() error { return runEval(cmd, []string{root}) }); err != nil {
		t.Fatalf("explicit --provider should bypass stale YAML provider resolution: %v", err)
	}
	if !strings.Contains(uiOut.String(), "model: dashscope/resolved-model") {
		t.Fatalf("UI output = %q, want resolved provider/model", uiOut.String())
	}
}

func TestRunEvalValidatesOnlySelectedCases(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeSmokeAndFullEval(t, root)

	dryRunCmd := func() *cobra.Command {
		cmd := newRunPhaseTestCommand(t)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		for name, val := range map[string]string{"dry-run": testFlagBoolTrue, runtimeFlagName: "none"} {
			if err := cmd.Flags().Set(name, val); err != nil {
				t.Fatal(err)
			}
		}
		return cmd
	}

	// Filtering to the valid smoke case must succeed even though the full case
	// is invalid — run validates only the selected cases.
	okCmd := dryRunCmd()
	if err := okCmd.Flags().Set("include-case-name", "smoke"); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runEval(okCmd, []string{root}) }); err != nil {
		t.Fatalf("filtered run over the valid smoke case should succeed, got %v", err)
	}

	// An unfiltered run selects the invalid full case and must fail validation.
	_, err := captureStdout(t, func() error { return runEval(dryRunCmd(), []string{root}) })
	if err == nil {
		t.Fatal("unfiltered run should fail validation on the invalid full case")
	}
	if !strings.Contains(err.Error(), "script_path") {
		t.Fatalf("error = %v, want script_path validation failure", err)
	}
}

// An unknown top-level key in a filtered-out case must not block the run, but
// it must fail validation once that case is selected (#365).
func TestRunEvalReportsUnknownKeysOnlyForSelectedCases(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeSmokeAndFullEval(t, root)
	typo := "id: full\ninput:\n  prompt: Do full\njudgez:\n  type: rule_based\n"
	if err := os.WriteFile(filepath.Join(root, "evals", "cases", "full.yaml"), []byte(typo), 0o600); err != nil {
		t.Fatalf("failed to write full.yaml: %v", err)
	}

	dryRunCmd := func() *cobra.Command {
		cmd := newRunPhaseTestCommand(t)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		for name, val := range map[string]string{"dry-run": testFlagBoolTrue, runtimeFlagName: "none"} {
			if err := cmd.Flags().Set(name, val); err != nil {
				t.Fatal(err)
			}
		}
		return cmd
	}

	okCmd := dryRunCmd()
	if err := okCmd.Flags().Set("include-case-name", "smoke"); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runEval(okCmd, []string{root}) }); err != nil {
		t.Fatalf("filtered run over the valid smoke case should succeed, got %v", err)
	}

	_, err := captureStdout(t, func() error { return runEval(dryRunCmd(), []string{root}) })
	if err == nil || !strings.Contains(err.Error(), `field judgez not found`) {
		t.Fatalf("unfiltered run error = %v, want unknown field \"judgez\"", err)
	}
}

func TestLoadRunInputsFiltersBeforeStrictYAMLDecode(t *testing.T) {
	for _, auto := range []bool{false, true} {
		for _, invalid := range []string{"input: {promt: typo}\n", "input: wrong-type\n"} {
			t.Run(fmt.Sprintf("auto=%t/%s", auto, invalid), func(t *testing.T) {
				root := t.TempDir()
				writeAutoModeSkill(t, root)
				writeSmokeAndFullEval(t, root)
				if err := os.WriteFile(filepath.Join(root, "evals", "cases", "full.yaml"), []byte("id: full\n"+invalid), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := newRunPhaseTestCommand(t)
				if err := cmd.Flags().Set("auto", strconv.FormatBool(auto)); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Flags().Set("exclude-case-name", "full"); err != nil {
					t.Fatal(err)
				}
				cases, _, _, err := loadRunInputs(t.Context(), cmd, []string{root})
				if err != nil || len(cases) != 1 || cases[0].ID != "smoke" {
					t.Fatalf("filtered cases=%v, error=%v", cases, err)
				}
				allCmd := newRunPhaseTestCommand(t)
				if err := allCmd.Flags().Set("auto", strconv.FormatBool(auto)); err != nil {
					t.Fatal(err)
				}
				if _, _, _, err := loadRunInputs(t.Context(), allCmd, []string{root}); err == nil {
					t.Fatal("unfiltered load accepted malformed case")
				}
			})
		}
	}
}

func TestCountResultStatusBenchmark(t *testing.T) {
	results := []evaluator.EvalResult{
		{CaseID: "pass", Configuration: "without_skill", Status: judge.StatusFail},
		{CaseID: "pass", Configuration: "with_skill", Status: judge.StatusPass},
		{CaseID: "fail", Configuration: "with_skill", Status: judge.StatusFail},
		{CaseID: "fail", Configuration: "without_skill", Status: judge.StatusPass},
		{CaseID: "error", Configuration: "with_skill", Status: judge.StatusError},
		{CaseID: "skip", Configuration: "with_skill", Status: judge.StatusSkip},
		{CaseID: "skip", Configuration: "without_skill", Status: judge.StatusError},
		{CaseID: "baseline-only", Configuration: "without_skill", Status: judge.StatusError},
	}
	passed, failed, errored := countResultStatus(results)
	if passed != 1 || failed != 1 || errored != 1 {
		t.Fatalf("counts = %d/%d/%d, want 1/1/1", passed, failed, errored)
	}
}

func TestCountResultStatusPreservesTrials(t *testing.T) {
	for _, configuration := range []string{"", evaluator.ConfigurationWithSkill} {
		t.Run(configuration, func(t *testing.T) {
			results := []evaluator.EvalResult{
				{CaseID: "repeated", Configuration: configuration, Status: judge.StatusFail},
				{CaseID: "repeated", Configuration: configuration, Status: judge.StatusError},
				{CaseID: "repeated", Configuration: configuration, Status: judge.StatusPass},
				{CaseID: "repeated", Configuration: configuration, Status: judge.StatusSkip},
			}
			if configuration != "" {
				for _, result := range results {
					result.Configuration = evaluator.ConfigurationWithoutSkill
					results = append(results, result)
				}
			}
			passed, failed, errored := countResultStatus(results)
			if passed != 1 || failed != 1 || errored != 1 {
				t.Fatalf("counts = %d/%d/%d, want 1/1/1", passed, failed, errored)
			}
			if err := exitStatusError(io.Discard, results); err == nil {
				t.Fatal("earlier failed trials must still fail the run")
			}
		})
	}
}

func TestRunPhaseHelpers(t *testing.T) {
	var out bytes.Buffer
	observer := &uiProgressObserver{}
	origUIOutput := ui.Output
	ui.Output = &out
	t.Cleanup(func() { ui.Output = origUIOutput })

	observer.OnCaseStart(1, 2, "case-a", "Case A")
	observer.OnCaseComplete(1, 2, "case-a", judge.StatusPass, 1)
	if got := out.String(); !strings.Contains(got, "case-a: Case A") || !strings.Contains(got, "PASS (100.0%)") {
		t.Fatalf("observer output = %q", got)
	}

	results := []evaluator.EvalResult{
		{CaseID: "pass", Status: judge.StatusPass},
		{CaseID: "fail", Status: judge.StatusFail},
		{CaseID: "error", Status: judge.StatusError},
		{CaseID: "skip", Status: judge.StatusSkip},
	}
	passed, failed, errored := countResultStatus(results)
	if passed != 1 || failed != 1 || errored != 1 {
		t.Fatalf("countResultStatus = %d/%d/%d, want 1/1/1", passed, failed, errored)
	}

	if got := formatModelRef("openai", "gpt-5"); got != "openai/gpt-5" {
		t.Fatalf("formatModelRef provider/name = %q", got)
	}
	if got := formatModelRef("", "gpt-5"); got != "gpt-5" {
		t.Fatalf("formatModelRef name = %q", got)
	}
	if got := formatModelRef("openai", ""); got != "openai" {
		t.Fatalf("formatModelRef provider = %q", got)
	}
	if got := formatModelRef("", ""); got != "<unset>" {
		t.Fatalf("formatModelRef empty = %q", got)
	}

	var verbose verbosityValue
	if verbose.Type() != "verbosity" {
		t.Fatalf("verbosity Type() = %q, want verbosity", verbose.Type())
	}
}

func TestLoadCredentialsAndAgentAppliesCLIModelAndAPIKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cmd := newRunPhaseTestCommand(t)
	if err := cmd.Flags().Set("model", "openai/gpt-5"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("api-key", "sk-test"); err != nil {
		t.Fatal(err)
	}
	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{Name: "codex"}}
	ag, resolver, params, err := loadCredentialsAndAgent(cmd, evalCfg)
	if err != nil {
		t.Fatalf("loadCredentialsAndAgent returned error: %v", err)
	}
	if ag == nil || resolver == nil {
		t.Fatalf("agent/resolver = %v/%v, want non-nil", ag, resolver)
	}
	if params.Model != "gpt-5" || params.Provider != "openai" || params.APIKey != "sk-test" {
		t.Fatalf("runner params = %+v, want resolved openai/gpt-5 with cli API key", params)
	}
}

func TestLoadCredentialsAndAgentPreservesOpaqueModelWithExplicitProvider(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cmd := newRunPhaseTestCommand(t)
	if err := cmd.Flags().Set("provider", "dashscope"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("model", "org/model"); err != nil {
		t.Fatal(err)
	}
	evalCfg := &config.EvalConfig{Engine: config.EngineConfig{
		Name:  "codex",
		Model: config.ModelConfig{Provider: "openai", Name: "yaml-model"},
	}}
	_, _, params, err := loadCredentialsAndAgent(cmd, evalCfg)
	if err != nil {
		t.Fatalf("loadCredentialsAndAgent returned error: %v", err)
	}
	if params.Provider != "dashscope" || params.Model != "org/model" {
		t.Fatalf("runner params = %+v, want dashscope with opaque org/model", params)
	}
}

func TestLoadUserConfigHonorsInitAndExplicitFailures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")

	badPath := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(badPath, []byte("telemetry: : :\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err := loadUserConfig([]string{"--config", badPath, "run"})
	if err == nil {
		t.Fatal("loadUserConfig for run with corrupt explicit config returned nil error")
	}

	cfg, sources, err := loadUserConfig([]string{"--config", badPath, "init"})
	if err != nil {
		t.Fatalf("loadUserConfig for init should ignore explicit load path, got %v", err)
	}
	if cfg.Kind != "" {
		t.Fatalf("config = %+v, want empty", cfg)
	}
	for _, source := range sources {
		if source.Kind == "explicit" {
			t.Fatalf("init load should not include explicit source: %+v", sources)
		}
	}
}

func TestGetVerbosity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "default", args: nil, want: 0},
		{name: "short once", args: []string{"-v"}, want: 1},
		{name: "short twice", args: []string{"-vv"}, want: 2},
		{name: "long bool true", args: []string{"--verbose=true"}, want: 1},
		{name: "long bool false", args: []string{"--verbose=false"}, want: 0},
		{name: "long numeric", args: []string{"--verbose=2"}, want: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cmd := &cobra.Command{Use: "test"}
			var verbose verbosityValue
			cmd.Flags().VarP(&verbose, "verbose", "v", "")
			cmd.Flags().Lookup("verbose").NoOptDefVal = testFlagBoolTrue

			if err := cmd.Flags().Parse(tt.args); err != nil {
				t.Fatalf("parse flags: %v", err)
			}

			got, err := getVerbosity(cmd)
			if err != nil {
				t.Fatalf("getVerbosity: %v", err)
			}
			if got != tt.want {
				t.Fatalf("verbosity: got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestRunCommand_ValidConfig(t *testing.T) {
	if _, err := os.Stat(testEvalPath); os.IsNotExist(err) {
		t.Skip("examples/code-stats/evals/eval.yaml not found")
	}

	t.Parallel()

	loader := config.NewLoader(testEvalPath)
	result, err := loader.LoadAll()
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	validator := config.NewValidator()
	err = validator.ValidateAll(result)
	if err != nil {
		t.Errorf("unexpected validation error: %v", err)
	}

	if len(result.Cases) == 0 {
		t.Error("expected at least one case")
	}
}

func TestRunCommand_EngineConfig(t *testing.T) {
	if _, err := os.Stat(testEvalPath); os.IsNotExist(err) {
		t.Skip("examples/code-stats/evals/eval.yaml not found")
	}

	t.Parallel()

	loader := config.NewLoader(testEvalPath)
	result, err := loader.LoadAll()
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	if result.Eval.Engine.Name == "" {
		t.Error("engine name should not be empty")
	}
	// engine.model.provider and engine.model.name are optional;
	// when omitted, the engine uses its local default model configuration.
}

func TestRunCommand_RuntimeConfig(t *testing.T) {
	if _, err := os.Stat(testEvalPath); os.IsNotExist(err) {
		t.Skip("examples/code-stats/evals/eval.yaml not found")
	}

	t.Parallel()

	loader := config.NewLoader(testEvalPath)
	result, err := loader.LoadAll()
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	runtimeType := result.Eval.Environment.Type
	if runtimeType == "" {
		t.Error("runtime type should not be empty")
	}
}

func TestRunCommand_NonexistentPath(t *testing.T) {
	t.Parallel()

	evalPath := "/nonexistent/path/eval.yaml"
	loader := config.NewLoader(evalPath)
	_, err := loader.LoadAll()
	if err == nil {
		t.Error("expected error for nonexistent path")
	}
}

func TestRunCommand_CaseFilter(t *testing.T) {
	if _, err := os.Stat(testEvalPath); os.IsNotExist(err) {
		t.Skip("examples/code-stats/evals/eval.yaml not found")
	}

	t.Parallel()

	loader := config.NewLoader(testEvalPath)
	result, err := loader.LoadAll()
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	if len(result.Cases) == 0 {
		t.Skip("no cases to filter")
	}

	// Test case filter logic
	caseID := result.Cases[0].ID
	var filtered []*config.CaseConfig
	for _, c := range result.Cases {
		if c.ID == caseID {
			filtered = append(filtered, c)

			break
		}
	}

	if len(filtered) != 1 {
		t.Errorf("expected 1 filtered case, got %d", len(filtered))
	}
	if filtered[0].ID != caseID {
		t.Errorf("expected case ID %s, got %s", caseID, filtered[0].ID)
	}
}

func TestRunCommand_CaseNotFound(t *testing.T) {
	if _, err := os.Stat(testEvalPath); os.IsNotExist(err) {
		t.Skip("examples/code-stats/evals/eval.yaml not found")
	}

	t.Parallel()

	loader := config.NewLoader(testEvalPath)
	result, err := loader.LoadAll()
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	// Test case not found
	caseFilter := "nonexistent-case-id"
	var filtered []*config.CaseConfig
	for _, c := range result.Cases {
		if c.ID == caseFilter {
			filtered = append(filtered, c)

			break
		}
	}

	if len(filtered) != 0 {
		t.Errorf("expected 0 filtered cases for nonexistent ID, got %d", len(filtered))
	}
}

func TestLoadAnthropicEvals(t *testing.T) {
	t.Parallel()

	// Create a temp evals.json
	evalsJSON := `{
		"skill_name": "test-skill",
		"evals": [
			{
				"id": 1,
				"prompt": "Do something",
				"expected_output": "Something done",
				"expectations": ["output is correct", "format is valid"]
			},
			{
				"id": 2,
				"prompt": "Do another thing",
				"expected_output": "Another thing done",
				"expectations": ["result is accurate"]
			}
		]
	}`

	tmpFile, err := os.CreateTemp(t.TempDir(), "evals-*.json")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	if _, err := tmpFile.WriteString(evalsJSON); err != nil {
		t.Fatalf("failed to write: %v", err)
	}
	if err := tmpFile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}

	cases, err := loadAnthropicEvals(tmpFile.Name(), nil)
	if err != nil {
		t.Fatalf("loadAnthropicEvals failed: %v", err)
	}

	if len(cases) != 2 {
		t.Fatalf("expected 2 cases, got %d", len(cases))
	}

	// Check first case
	if cases[0].ID != "case-1" {
		t.Errorf("expected case-1, got %s", cases[0].ID)
	}
	if cases[0].Input.Prompt != "Do something" {
		t.Errorf("unexpected prompt: %s", cases[0].Input.Prompt)
	}
	if cases[0].Judge.Type != agentJudgeType {
		t.Errorf("expected agent_judge, got %s", cases[0].Judge.Type)
	}
	if len(cases[0].Judge.Criteria) != 2 {
		t.Errorf("expected 2 criteria, got %d", len(cases[0].Judge.Criteria))
	}
}

func TestLoadAutoModeEvaluation_EvalsJSONInstallsLocalSkill(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	evalsDir := filepath.Join(root, "evals")
	if err := os.MkdirAll(evalsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("# Test Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	evalsJSON := `{
		"skill_name": "test-skill",
		"evals": [
			{
				"id": 1,
				"prompt": "Do something",
				"expected_output": "Something done",
				"expectations": ["output is correct"]
			}
		]
	}`
	if err := os.WriteFile(filepath.Join(evalsDir, "evals.json"), []byte(evalsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	cases, evalCfg, loader, err := loadAutoModeEvaluation(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("loadAutoModeEvaluation failed: %v", err)
	}
	if len(cases) != 1 {
		t.Fatalf("expected 1 case, got %d", len(cases))
	}
	if len(evalCfg.Skills) != 1 {
		t.Fatalf("expected auto mode to install local skill, got %d skills", len(evalCfg.Skills))
	}
	if got := evalCfg.Skills[0]; got.Source != localPathSkillSource || got.Path != currentDirectorySkill {
		t.Fatalf("unexpected skill ref: %+v", got)
	}
	if loader.SkillDir() != root {
		t.Fatalf("expected loader skill dir %q, got %q", root, loader.SkillDir())
	}
}

func TestLoadAutoModeEvaluation_EvalsJSONReadsFilesFromSkillRoot(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeSkillFile(t, root, "SKILL.md", "# Test Skill")
	writeSkillFile(t, root, "evals/files/data.csv", "a,b\n1,2\n")
	writeSkillFile(t, root, "evals/evals.json", `{"skill_name":"test-skill","evals":[{"id":1,"prompt":"Summarize the csv","files":["evals/files/data.csv"],"expectations":["Mentions the csv"]}]}`)

	cases, _, _, err := loadAutoModeEvaluation(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("loadAutoModeEvaluation failed: %v", err)
	}
	if len(cases) != 1 {
		t.Fatalf("expected 1 case, got %d", len(cases))
	}
	if got := cases[0].Context.Files["evals/files/data.csv"]; got != "a,b\n1,2\n" {
		t.Fatalf("data.csv content = %q, want the file's bytes", got)
	}
}

func TestLoadAutoModeEvaluation_PrefersEvalYAML(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeAutoModeEvalYAML(t, root, "yaml-case")
	writeAutoModeEvalsJSON(t, root)

	cases, _, _, err := loadAutoModeEvaluation(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("loadAutoModeEvaluation failed: %v", err)
	}

	if len(cases) != 1 {
		t.Fatalf("expected 1 case from eval.yaml, got %d", len(cases))
	}
	if cases[0].ID != "yaml-case" {
		t.Fatalf("case ID = %q, want yaml-case", cases[0].ID)
	}
}

func TestLoadAutoModeEvaluation_FallsBackToEvalsJSON(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeAutoModeEvalsJSON(t, root)

	cases, _, _, err := loadAutoModeEvaluation(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("loadAutoModeEvaluation failed: %v", err)
	}

	if len(cases) != 1 {
		t.Fatalf("expected 1 case from evals.json, got %d", len(cases))
	}
	if cases[0].ID != "case-1" {
		t.Fatalf("case ID = %q, want case-1", cases[0].ID)
	}
}

func TestRunAutoHonorsExplicitEvalFile(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeAutoModeEvalYAML(t, root, "yaml-case")
	writeAutoModeEvalsJSON(t, root)
	if err := os.WriteFile(filepath.Join(root, "evals", "notes.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		arg    string
		wantID string
	}{
		{"evals.json path", filepath.Join(root, "evals", "evals.json"), "case-1"},
		{"eval.yaml path", filepath.Join(root, "evals", "eval.yaml"), "yaml-case"},
		{"skill directory prefers eval.yaml", root, "yaml-case"},
		{"other file keeps detection", filepath.Join(root, "evals", "notes.json"), "yaml-case"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newRunPhaseTestCommand(t)
			cmd.RunE = runCmd.RunE
			cmd.SetArgs([]string{"--auto", "--dry-run", "--output-dir", filepath.Join(t.TempDir(), "output"), tc.arg})

			stdout, err := captureStdout(t, cmd.Execute)
			if err != nil {
				t.Fatalf("run --auto %s: %v", tc.arg, err)
			}
			if !strings.Contains(stdout, "Would run 1 case(s)") || !strings.Contains(stdout, "  - "+tc.wantID+"\n") {
				t.Fatalf("run --auto plan = %q, want only %s", stdout, tc.wantID)
			}
		})
	}
}

func TestLoadManualModeEvaluationAcceptsSkillRootOrEvalFile(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeAutoModeEvalYAML(t, root, "manual-case")
	evalPath := filepath.Join(root, "evals", "eval.yaml")

	gotPath, cases, evalCfg, loader, err := loadManualModeEvaluation(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("loadManualModeEvaluation(root) returned error: %v", err)
	}
	if gotPath != evalPath || len(cases) != 1 || cases[0].ID != "manual-case" {
		t.Fatalf("root load path/cases = %q/%#v, want manual-case", gotPath, cases)
	}
	if evalCfg.Engine.Name != testEngineClaudeCode || loader.SkillDir() != root {
		t.Fatalf("root eval/loader = %+v/%s", evalCfg.Engine, loader.SkillDir())
	}

	gotPath, cases, _, _, err = loadManualModeEvaluation(t.Context(), evalPath, nil)
	if err != nil {
		t.Fatalf("loadManualModeEvaluation(file) returned error: %v", err)
	}
	if gotPath != evalPath || len(cases) != 1 {
		t.Fatalf("file load path/cases = %q/%d", gotPath, len(cases))
	}

	if _, _, _, _, err := loadManualModeEvaluation(t.Context(), filepath.Join(root, "missing"), nil); err == nil {
		t.Fatal("expected error for missing eval.yaml")
	}
}

func TestLoadRunInputsManualMode(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeAutoModeEvalYAML(t, root, "manual-input")

	cmd := newRunPhaseTestCommand(t)
	cases, evalCfg, loader, err := loadRunInputs(t.Context(), cmd, []string{root})
	if err != nil {
		t.Fatalf("loadRunInputs manual returned error: %v", err)
	}
	if len(cases) != 1 || cases[0].ID != "manual-input" {
		t.Fatalf("cases = %#v, want manual-input", cases)
	}
	if evalCfg.Engine.Name != testEngineClaudeCode {
		t.Fatalf("engine = %q, want claude_code", evalCfg.Engine.Name)
	}
	if loader.SkillDir() != root {
		t.Fatalf("loader.SkillDir() = %q, want %q", loader.SkillDir(), root)
	}
}

func writeAutoModeSkill(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("# test skill\n"), 0o600); err != nil {
		t.Fatalf("failed to write SKILL.md: %v", err)
	}
}

func writeAutoModeEvalYAML(t *testing.T, root, caseID string) {
	t.Helper()
	evalsDir := filepath.Join(root, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatalf("failed to create evals/cases: %v", err)
	}

	evalYAML := fmt.Sprintf(`schema_version: v1alpha1
environment:
  type: none
engine:
  name: claude_code
  model:
    provider: dashscope
    name: qwen3.6-plus
cases:
  files:
    - evals/cases/%s.yaml
`, caseID)
	if err := os.WriteFile(filepath.Join(evalsDir, "eval.yaml"), []byte(evalYAML), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}

	caseYAML := fmt.Sprintf("id: %s\ninput:\n  prompt: Say hi\n", caseID)
	if err := os.WriteFile(filepath.Join(casesDir, caseID+".yaml"), []byte(caseYAML), 0o600); err != nil {
		t.Fatalf("failed to write case yaml: %v", err)
	}
}

// writeSmokeAndFullEval writes a skill whose eval lists two cases: a valid
// `smoke` case and a `full` case that is intentionally invalid (a script judge
// with no script_path). Used to verify that a filtered run validates only the
// selected cases while an unfiltered run (and `skill-up validate`) still fails.
func writeSmokeAndFullEval(t *testing.T, root string) {
	t.Helper()
	evalsDir := filepath.Join(root, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatalf("failed to create evals/cases: %v", err)
	}
	evalYAML := `schema_version: v1alpha1
environment:
  type: none
engine:
  name: claude_code
  model:
    provider: dashscope
    name: qwen3.6-plus
cases:
  files:
    - evals/cases/smoke.yaml
    - evals/cases/full.yaml
`
	if err := os.WriteFile(filepath.Join(evalsDir, "eval.yaml"), []byte(evalYAML), 0o600); err != nil {
		t.Fatalf("failed to write eval.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(casesDir, "smoke.yaml"), []byte("id: smoke\ninput:\n  prompt: Say hi\n"), 0o600); err != nil {
		t.Fatalf("failed to write smoke.yaml: %v", err)
	}
	// script judge without script_path ⇒ ValidateCaseConfig rejects this case.
	if err := os.WriteFile(filepath.Join(casesDir, "full.yaml"), []byte("id: full\ninput:\n  prompt: Do full\njudge:\n  type: script\n"), 0o600); err != nil {
		t.Fatalf("failed to write full.yaml: %v", err)
	}
}

func writeAutoModeEvalsJSON(t *testing.T, root string) {
	t.Helper()
	evalsDir := filepath.Join(root, "evals")
	if err := os.MkdirAll(evalsDir, 0o755); err != nil {
		t.Fatalf("failed to create evals dir: %v", err)
	}
	evalsJSON := `{
  "skill_name": "test-skill",
  "evals": [
    {
      "id": 1,
      "prompt": "Use the skill",
      "expectations": ["works"]
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(evalsDir, "evals.json"), []byte(evalsJSON), 0o600); err != nil {
		t.Fatalf("failed to write evals.json: %v", err)
	}
}

func TestDiscoverEvalYAMLFromSkillTree(t *testing.T) {
	root := t.TempDir()
	inner := filepath.Join(root, "inner")
	deep := filepath.Join(inner, "deep")
	evalRel := filepath.Join("evals", "eval.yaml")
	if err := os.MkdirAll(filepath.Join(inner, "evals"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "SKILL.md"), []byte("skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, evalRel), []byte("eval: {}\ncases: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(deep)

	want, err := filepath.Abs(filepath.Join(inner, evalRel))
	if err != nil {
		t.Fatal(err)
	}
	got, err := discoverEvalYAMLFromSkillTree()
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	gotAbs, err := filepath.Abs(got)
	if err != nil {
		t.Fatal(err)
	}
	if gotAbs != want {
		t.Fatalf("got %q, want %q", gotAbs, want)
	}
}

func TestDiscoverEvalYAMLFromSkillTree_notFound(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	_, err := discoverEvalYAMLFromSkillTree()
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestDiscoverAutoEvalRootFromSkillTree(t *testing.T) {
	root := t.TempDir()
	inner := filepath.Join(root, "inner")
	deep := filepath.Join(inner, "deep")
	if err := os.MkdirAll(filepath.Join(inner, "evals"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "SKILL.md"), []byte("skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "evals", "evals.json"), []byte(`{"skill_name":"x","evals":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(deep)

	want, err := filepath.Abs(inner)
	if err != nil {
		t.Fatal(err)
	}
	got, err := discoverAutoEvalRootFromSkillTree()
	if err != nil {
		t.Fatalf("discover auto root: %v", err)
	}
	gotAbs, err := filepath.Abs(got)
	if err != nil {
		t.Fatal(err)
	}
	if gotAbs != want {
		t.Fatalf("got %q, want %q", gotAbs, want)
	}
}

func TestDiscoverAutoEvalRootFromSkillTree_notFound(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	_, err := discoverAutoEvalRootFromSkillTree()
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestNormalizeAutoEvalRoot(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	evalsDir := filepath.Join(root, "evals")
	if err := os.MkdirAll(evalsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalPath := filepath.Join(evalsDir, "eval.yaml")
	if err := os.WriteFile(evalPath, []byte("eval: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gotDir, err := normalizeAutoEvalRoot(root)
	if err != nil {
		t.Fatalf("normalize dir: %v", err)
	}
	if gotDir != root {
		t.Fatalf("normalize dir got %q, want %q", gotDir, root)
	}

	gotFile, err := normalizeAutoEvalRoot(evalPath)
	if err != nil {
		t.Fatalf("normalize file: %v", err)
	}
	if gotFile != root {
		t.Fatalf("normalize file got %q, want %q", gotFile, root)
	}

	_, err = normalizeAutoEvalRoot(filepath.Join(root, "missing"))
	if err == nil {
		t.Fatal("expected error for missing path")
	}

	looseFile := filepath.Join(root, "eval.yaml")
	if err := os.WriteFile(looseFile, []byte("eval: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = normalizeAutoEvalRoot(looseFile)
	if err == nil {
		t.Fatal("expected error for file outside evals directory")
	}
}

func TestResolveAutoEvalRootUsesExplicitPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	got, err := resolveAutoEvalRoot(t.Context(), []string{root})
	if err != nil {
		t.Fatalf("resolveAutoEvalRoot returned error: %v", err)
	}
	if got != root {
		t.Fatalf("resolveAutoEvalRoot = %q, want %q", got, root)
	}

	if _, err := resolveAutoEvalRoot(t.Context(), []string{filepath.Join(root, "missing")}); err == nil {
		t.Fatal("expected error for missing explicit auto root")
	}
}

func TestResolveAutoEvalRootDiscoversFromWorkingTree(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	writeAutoModeEvalsJSON(t, root)
	deep := filepath.Join(root, "nested", "deep")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(deep)

	got, err := resolveAutoEvalRoot(t.Context(), nil)
	if err != nil {
		t.Fatalf("resolveAutoEvalRoot discovery returned error: %v", err)
	}
	if got != root {
		t.Fatalf("resolveAutoEvalRoot discovery = %q, want %q", got, root)
	}
}

func TestResolveEvalPathUsesExplicitArg(t *testing.T) {
	t.Parallel()

	got, err := resolveEvalPath(t.Context(), []string{testEvalPath})
	if err != nil {
		t.Fatalf("resolveEvalPath returned error: %v", err)
	}
	if got != testEvalPath {
		t.Fatalf("resolveEvalPath = %q, want %q", got, testEvalPath)
	}
}

func TestLoadAutoModeEvaluation_AddsLocalSkillWhenSkillFileExists(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evalsDir := filepath.Join(root, "evals")
	if err := os.MkdirAll(evalsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalsJSON := `{"skill_name":"x","evals":[{"id":1,"prompt":"hi","expected_output":"hi","expectations":["hi"]}]}`
	if err := os.WriteFile(filepath.Join(evalsDir, "evals.json"), []byte(evalsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	cases, evalCfg, loader, err := loadAutoModeEvaluation(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("loadAutoModeEvaluation: %v", err)
	}
	if len(cases) != 1 {
		t.Fatalf("expected 1 case, got %d", len(cases))
	}
	if loader == nil {
		t.Fatal("expected loader")
	}
	if got := loader.SkillDir(); got != root {
		t.Fatalf("loader.SkillDir() = %q, want %q", got, root)
	}
	if len(evalCfg.Skills) != 1 {
		t.Fatalf("expected 1 auto skill, got %d", len(evalCfg.Skills))
	}
	if evalCfg.Skills[0].Source != localPathSkillSource || evalCfg.Skills[0].Path != currentDirectorySkill {
		t.Fatalf("unexpected auto skill: %+v", evalCfg.Skills[0])
	}
}

func TestLoadAutoModeEvaluation_DoesNotAddLocalSkillWithoutSkillFile(t *testing.T) {
	root := t.TempDir()
	evalsDir := filepath.Join(root, "evals")
	if err := os.MkdirAll(evalsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalsJSON := `{"skill_name":"x","evals":[{"id":1,"prompt":"hi","expected_output":"hi","expectations":["hi"]}]}`
	if err := os.WriteFile(filepath.Join(evalsDir, "evals.json"), []byte(evalsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	cases, evalCfg, loader, err := loadAutoModeEvaluation(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("loadAutoModeEvaluation: %v", err)
	}
	if len(cases) != 1 {
		t.Fatalf("expected 1 case, got %d", len(cases))
	}
	if loader == nil {
		t.Fatal("expected loader")
	}
	if len(evalCfg.Skills) != 0 {
		t.Fatalf("expected 0 auto skills, got %d", len(evalCfg.Skills))
	}
}

func TestLoadFromEvalYAML_AddsImplicitLocalSkillWhenSkillsOmitted(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evalsDir := filepath.Join(root, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalYAML := `schema_version: v1alpha1
environment:
  type: none
engine:
  name: qoder-cli
cases:
  files:
    - evals/cases/case.yaml
`
	if err := os.WriteFile(filepath.Join(evalsDir, "eval.yaml"), []byte(evalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	caseYAML := `id: case-1
input:
  prompt: hi
expect:
  must_contain:
    - hi
`
	if err := os.WriteFile(filepath.Join(casesDir, "case.yaml"), []byte(caseYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, evalCfg, loader, err := loadFromEvalYAML(filepath.Join(evalsDir, "eval.yaml"), nil)
	if err != nil {
		t.Fatalf("loadFromEvalYAML: %v", err)
	}
	if loader == nil {
		t.Fatal("expected loader")
	}
	if len(evalCfg.Skills) != 1 {
		t.Fatalf("expected 1 implicit skill, got %d", len(evalCfg.Skills))
	}
	if evalCfg.Skills[0].Source != localPathSkillSource || evalCfg.Skills[0].Path != currentDirectorySkill {
		t.Fatalf("unexpected implicit skill: %+v", evalCfg.Skills[0])
	}
}

func TestLoadFromEvalYAML_RespectsExplicitEmptySkills(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("# skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evalsDir := filepath.Join(root, "evals")
	casesDir := filepath.Join(evalsDir, "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalYAML := `schema_version: v1alpha1
environment:
  type: none
skills: []
engine:
  name: qoder-cli
cases:
  files:
    - evals/cases/case.yaml
`
	if err := os.WriteFile(filepath.Join(evalsDir, "eval.yaml"), []byte(evalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	caseYAML := `id: case-1
input:
  prompt: hi
expect:
  must_contain:
    - hi
`
	if err := os.WriteFile(filepath.Join(casesDir, "case.yaml"), []byte(caseYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	evalPath := filepath.Join(evalsDir, "eval.yaml")
	gotEvalPath, cases, evalCfg, loader, err := loadFromEvalYAML(evalPath, nil)
	if err != nil {
		t.Fatalf("loadFromEvalYAML: %v", err)
	}
	if gotEvalPath != evalPath {
		t.Fatalf("got eval path %q, want %q", gotEvalPath, evalPath)
	}
	if len(cases) != 1 {
		t.Fatalf("expected 1 case, got %d", len(cases))
	}
	if loader == nil {
		t.Fatal("expected loader")
	}
	if len(evalCfg.Skills) != 0 {
		t.Fatalf("expected explicit empty skills to stay empty, got %d", len(evalCfg.Skills))
	}
}

func TestExitStatusError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		results []evaluator.EvalResult
		wantErr string
	}{
		{
			name: "all pass returns nil",
			results: []evaluator.EvalResult{
				{Status: judge.StatusPass},
				{Status: judge.StatusSkip},
			},
		},
		{
			name: "fail returns error",
			results: []evaluator.EvalResult{
				{Status: judge.StatusPass},
				{Status: judge.StatusFail},
			},
			wantErr: "one or more cases failed",
		},
		{
			name: "error returns error",
			results: []evaluator.EvalResult{
				{Status: judge.StatusPass},
				{Status: judge.StatusError},
			},
			wantErr: "one or more cases errored",
		},
		{
			name: "error takes precedence over fail",
			results: []evaluator.EvalResult{
				{Status: judge.StatusFail},
				{Status: judge.StatusError},
			},
			wantErr: "one or more cases errored",
		},
		{
			name: "without_skill fail does not affect exit status",
			results: []evaluator.EvalResult{
				{Configuration: "with_skill", Status: judge.StatusPass},
				{Configuration: "without_skill", Status: judge.StatusFail},
			},
		},
		{
			name: "without_skill error does not affect exit status",
			results: []evaluator.EvalResult{
				{Configuration: "with_skill", Status: judge.StatusPass},
				{Configuration: "without_skill", Status: judge.StatusError},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := exitStatusError(nil, tc.results)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}

				return
			}
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("expected error %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestExitStatusError_PrintsCaseErrors(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	err := exitStatusError(&stderr, []evaluator.EvalResult{
		{CaseID: "case-pass", Status: judge.StatusPass},
		{CaseID: "baseline-error", Configuration: "without_skill", Status: judge.StatusError, Error: errors.New("baseline error")},
		{CaseID: "case-1", Status: judge.StatusError, Error: errors.New("judge evaluation failed: API Error: 400")},
		{CaseID: "", Status: judge.StatusError},
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if got, want := err.Error(), "one or more cases errored"; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}

	got := stderr.String()
	if !strings.Contains(got, "[ERROR] case case-1: judge evaluation failed: API Error: 400") {
		t.Fatalf("stderr missing case-specific error, got %q", got)
	}
	if !strings.Contains(got, "[ERROR] case <unknown>: <nil>") {
		t.Fatalf("stderr missing fallback error formatting, got %q", got)
	}
	if strings.Contains(got, "baseline-error") {
		t.Fatalf("stderr should ignore without_skill errors, got %q", got)
	}
}

func TestEvaluateOptionsFromFlags(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().Bool("no-delete", false, "")
	cmd.Flags().Bool("cleanup-sessions", false, "")
	cmd.Flags().String("output-dir", "", "")
	cmd.Flags().String("workspace", "", "")
	cmd.Flags().Int("iteration", 1, "")
	cmd.Flags().StringArray("format", nil, "")

	if err := cmd.Flags().Set("no-delete", testFlagBoolTrue); err != nil {
		t.Fatalf("set no-delete: %v", err)
	}
	if err := cmd.Flags().Set("cleanup-sessions", testFlagBoolTrue); err != nil {
		t.Fatalf("set cleanup-sessions: %v", err)
	}
	if err := cmd.Flags().Set("output-dir", "/tmp/custom-output"); err != nil {
		t.Fatalf("set output-dir: %v", err)
	}
	workspace := t.TempDir()
	if err := cmd.Flags().Set("workspace", workspace); err != nil {
		t.Fatalf("set workspace: %v", err)
	}
	if err := cmd.Flags().Set("iteration", "99"); err != nil {
		t.Fatalf("set iteration: %v", err)
	}

	opts, err := evaluateOptionsFromFlags(cmd)
	if err != nil {
		t.Fatalf("evaluateOptionsFromFlags failed: %v", err)
	}

	if opts.DeleteWorkspace {
		t.Fatal("DeleteWorkspace = true, want false when --no-delete is set")
	}
	if !opts.CleanupSessions {
		t.Fatal("CleanupSessions = false, want true when --cleanup-sessions is set; --no-delete precedence applies where the workspace is deleted")
	}
	if !opts.CleanupSessionsSet {
		t.Fatal("CleanupSessionsSet = false, want true when the flag is given")
	}
	if opts.OutputDir != "/tmp/custom-output" {
		t.Fatalf("OutputDir = %q, want /tmp/custom-output", opts.OutputDir)
	}
	wantWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if opts.WorkspaceDir != wantWorkspace {
		t.Fatalf("WorkspaceDir = %q, want %q", opts.WorkspaceDir, wantWorkspace)
	}
	if opts.Iteration != 99 {
		t.Fatalf("Iteration = %d, want 99", opts.Iteration)
	}
	if len(opts.Formats) != 0 {
		t.Fatalf("Formats = %v, want empty", opts.Formats)
	}
}

func TestApplyRunConfigOverrides_Workspace(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	tests := []struct {
		name        string
		runtimeType string
		parallelism int
		benchmark   bool
		workspace   string
		wantError   string
	}{
		{name: "local single concurrency", runtimeType: "none", parallelism: 1, workspace: workspace},
		{name: "remote runtime", runtimeType: "opensandbox", parallelism: 1, workspace: workspace, wantError: "--workspace requires runtime none"},
		{name: "parallel cases", runtimeType: "none", parallelism: 2, workspace: workspace, wantError: "--workspace requires cases.parallelism 1"},
		{name: "benchmark", runtimeType: "none", parallelism: 1, benchmark: true, workspace: workspace, wantError: "--workspace cannot be used with benchmark.enabled"},
		{name: "missing directory", runtimeType: "none", parallelism: 1, workspace: filepath.Join(workspace, "missing"), wantError: "access --workspace"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			cmd.Flags().String("workspace", "", "")
			if err := cmd.Flags().Set("workspace", tt.workspace); err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultEvalConfig()
			cfg.Environment.Type = tt.runtimeType
			cfg.Cases.Parallelism = tt.parallelism
			cfg.Benchmark.Enabled = tt.benchmark

			err := applyRunConfigOverrides(cfg, cmd)
			if tt.wantError == "" {
				if err != nil {
					t.Fatalf("applyRunConfigOverrides: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("error = %v, want substring %q", err, tt.wantError)
			}
		})
	}
}

// run checks the parallelism it will use: a valid --parallelism replaces an
// out-of-range file value, and without one the file value is rejected.
func TestApplyRunConfigOverrides_ChecksEffectiveParallelism(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name      string
		flag      string
		wantError string
	}{
		{name: "override replaces the file value", flag: "4"},
		{name: "file value without override", wantError: "cases.parallelism must be between 1 and 256, got 257"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			cmd.Flags().Int("parallelism", 0, "")
			if tt.flag != "" {
				if err := cmd.Flags().Set("parallelism", tt.flag); err != nil {
					t.Fatal(err)
				}
			}
			cfg := config.DefaultEvalConfig()
			cfg.Cases.Parallelism = 257

			err := applyRunConfigOverrides(cfg, cmd)
			if tt.wantError == "" {
				if err != nil || cfg.Cases.Parallelism != 4 {
					t.Fatalf("applyRunConfigOverrides: err=%v parallelism=%d", err, cfg.Cases.Parallelism)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("error = %v, want substring %q", err, tt.wantError)
			}
		})
	}
}

// One eval file with cases.parallelism 257 through the real commands: validate
// checks the file value, and run checks the value left after --parallelism.
func TestCommandsCheckParallelismFromOutOfRangeFile(t *testing.T) {
	root := t.TempDir()
	writeAutoModeSkill(t, root)
	casesDir := filepath.Join(root, "evals", "cases")
	if err := os.MkdirAll(casesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evalPath := filepath.Join(root, "evals", "eval.yaml")
	evalYAML := "schema_version: v1alpha1\nenvironment: {type: none}\nengine: {name: claude_code}\ncases:\n  parallelism: 257\n  files: [evals/cases/basic.yaml]\n"
	if err := os.WriteFile(evalPath, []byte(evalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(casesDir, "basic.yaml"), []byte("id: basic\ninput:\n  prompt: hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origUIOutput := ui.Output
	ui.Output = io.Discard
	t.Cleanup(func() { ui.Output = origUIOutput })

	const rangeError = "cases.parallelism must be between 1 and 256, got 257"
	for _, tc := range []struct {
		name        string
		run         func(*cobra.Command) error
		parallelism string
		wantErr     string
	}{
		{name: "validate", run: func(cmd *cobra.Command) error { return validateCmd.RunE(cmd, []string{evalPath}) }, wantErr: rangeError},
		{name: "run without override", run: func(cmd *cobra.Command) error { return runEval(cmd, []string{root}) }, wantErr: rangeError},
		{name: "run with override", run: func(cmd *cobra.Command) error { return runEval(cmd, []string{root}) }, parallelism: "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newRunPhaseTestCommand(t)
			// --dry-run stops run after config preparation, before any agent is built.
			if err := cmd.Flags().Set("dry-run", testFlagBoolTrue); err != nil {
				t.Fatal(err)
			}
			if tc.parallelism != "" {
				if err := cmd.Flags().Set("parallelism", tc.parallelism); err != nil {
					t.Fatal(err)
				}
			}
			stdout, err := captureStdout(t, func() error { return tc.run(cmd) })
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v, want config preparation to pass", err)
			}
			if !strings.Contains(stdout, "Would run 1 case(s)") {
				t.Fatalf("stdout = %q, want the dry-run plan", stdout)
			}
		})
	}
}

func TestEvaluateOptionsFromFlags_RejectsNegativeIteration(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().Bool("no-delete", false, "")
	cmd.Flags().Bool("cleanup-sessions", false, "")
	cmd.Flags().String("output-dir", "", "")
	cmd.Flags().String("workspace", "", "")
	cmd.Flags().Int("iteration", 0, "")
	cmd.Flags().StringArray("format", nil, "")

	if err := cmd.Flags().Set("iteration", "-1"); err != nil {
		t.Fatalf("set iteration: %v", err)
	}

	_, err := evaluateOptionsFromFlags(cmd)
	if err == nil {
		t.Fatal("expected error for iteration=-1")
	}
	if got := err.Error(); got != "invalid --iteration -1: must be >= 0" {
		t.Fatalf("unexpected error: %q", got)
	}
}

func TestKiroCustomNameCollision(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"kiro", "kiro-cli"} {
		engine := config.EngineConfig{
			Name: name, Model: config.ModelConfig{Provider: "example", Name: "example-model"},
			Custom: &config.CustomEngineConfig{Transport: "local", Local: &config.CustomLocalConfig{Command: "wrapper"}},
		}
		cfg := &config.EvalConfig{Engine: engine}
		if err := config.ResolveCustomEngineConfig(cfg); err == nil || !strings.Contains(err.Error(), "rename") {
			t.Errorf("%s runner: %v", name, err)
		}
		if _, err := config.ResolveJudgeEngineConfig(config.JudgeConfig{Type: agentJudgeType, Engine: &engine}); err == nil || !strings.Contains(err.Error(), "rename") {
			t.Errorf("%s judge: %v", name, err)
		}
		cfg.Engine.Name = "other-wrapper"
		if err := config.ResolveCustomEngineConfig(resolveEvalConfig(cfg, name)); err != nil {
			t.Errorf("%s override: %v", name, err)
		}
	}
}

func TestCopilotCustomNameCollision(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"copilot", "copilot-cli"} {
		engine := config.EngineConfig{
			Name: name, Model: config.ModelConfig{Provider: "example", Name: "example-model"},
			Custom: &config.CustomEngineConfig{Transport: "local", Local: &config.CustomLocalConfig{Command: "wrapper"}},
		}
		cfg := &config.EvalConfig{Engine: engine}
		if err := config.ResolveCustomEngineConfig(cfg); err == nil || !strings.Contains(err.Error(), agentkind.CopilotCustomConflict) {
			t.Errorf("%s runner: got %v, want %q", name, err, agentkind.CopilotCustomConflict)
		}
		if _, err := config.ResolveJudgeEngineConfig(config.JudgeConfig{Type: agentJudgeType, Engine: &engine}); err == nil || !strings.Contains(err.Error(), agentkind.CopilotCustomConflict) {
			t.Errorf("%s judge: got %v, want %q", name, err, agentkind.CopilotCustomConflict)
		}
		cfg.Engine.Name = "other-wrapper"
		if err := config.ResolveCustomEngineConfig(resolveEvalConfig(cfg, name)); err != nil {
			t.Errorf("%s override: %v", name, err)
		}
	}
}

func TestResolveEvalConfig_OnlyResolvesEngine(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultEvalConfig()
	cfg.Engine.Model = config.ModelConfig{Provider: "configured", Name: "model"}
	resolved := resolveEvalConfig(cfg, "codex")
	if resolved.Engine.Name != "codex" {
		t.Fatalf("Engine.Name = %q, want codex", resolved.Engine.Name)
	}
	if resolved.Engine.Model.Provider != "configured" || resolved.Engine.Model.Name != "model" {
		t.Fatalf("resolveEvalConfig mutated model config: %#v", resolved.Engine.Model)
	}
}

func TestApplyRunConfigOverrides_Parallelism(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().Int("parallelism", 0, "")
	if err := cmd.Flags().Set("parallelism", "4"); err != nil {
		t.Fatalf("set parallelism: %v", err)
	}

	cfg := config.DefaultEvalConfig()
	cfg.Cases.Parallelism = 1
	if err := applyRunConfigOverrides(cfg, cmd); err != nil {
		t.Fatalf("applyRunConfigOverrides: %v", err)
	}
	if got := cfg.Cases.Parallelism; got != 4 {
		t.Fatalf("Cases.Parallelism = %d, want 4", got)
	}
}

func TestApplyRunConfigOverrides_ParallelismUnsetPreservesConfig(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().Int("parallelism", 0, "")

	cfg := config.DefaultEvalConfig()
	cfg.Cases.Parallelism = 3
	if err := applyRunConfigOverrides(cfg, cmd); err != nil {
		t.Fatalf("applyRunConfigOverrides: %v", err)
	}
	if got := cfg.Cases.Parallelism; got != 3 {
		t.Fatalf("Cases.Parallelism = %d, want 3", got)
	}
}

func TestApplyRunConfigOverrides_BaselineEnablesBenchmark(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().Bool("baseline", false, "")
	if err := cmd.Flags().Set("baseline", testFlagBoolTrue); err != nil {
		t.Fatalf("set baseline: %v", err)
	}

	cfg := config.DefaultEvalConfig()
	cfg.Benchmark.Enabled = false
	if err := applyRunConfigOverrides(cfg, cmd); err != nil {
		t.Fatalf("applyRunConfigOverrides: %v", err)
	}
	if !cfg.Benchmark.Enabled {
		t.Fatal("Benchmark.Enabled = false, want true")
	}
}

func TestApplyRunConfigOverrides_BaselineUnsetPreservesConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		initial bool
	}{
		{name: "disabled", initial: false},
		{name: "enabled", initial: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cmd := &cobra.Command{}
			cmd.Flags().Bool("baseline", false, "")

			cfg := config.DefaultEvalConfig()
			cfg.Benchmark.Enabled = tt.initial
			if err := applyRunConfigOverrides(cfg, cmd); err != nil {
				t.Fatalf("applyRunConfigOverrides: %v", err)
			}
			if got := cfg.Benchmark.Enabled; got != tt.initial {
				t.Fatalf("Benchmark.Enabled = %t, want %t", got, tt.initial)
			}
		})
	}
}

func TestApplyRunConfigOverrides_BaselineFalsePreservesConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		initial bool
	}{
		{name: "disabled", initial: false},
		{name: "enabled", initial: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cmd := &cobra.Command{}
			cmd.Flags().Bool("baseline", false, "")
			if err := cmd.Flags().Set("baseline", "false"); err != nil {
				t.Fatalf("set baseline: %v", err)
			}

			cfg := config.DefaultEvalConfig()
			cfg.Benchmark.Enabled = tt.initial
			if err := applyRunConfigOverrides(cfg, cmd); err != nil {
				t.Fatalf("applyRunConfigOverrides: %v", err)
			}
			if got := cfg.Benchmark.Enabled; got != tt.initial {
				t.Fatalf("Benchmark.Enabled = %t, want %t", got, tt.initial)
			}
		})
	}
}

func TestApplyRunConfigOverrides_RuntimeKwargs(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().SetNormalizeFunc(normalizeRunFlagName)
	cmd.Flags().StringArray(runtimeKwargFlagName, nil, "")
	if err := cmd.Flags().Set("runtime-kwarg", "base_url=https://sandbox.example.test"); err != nil {
		t.Fatalf("set runtime-kwarg: %v", err)
	}
	if err := cmd.Flags().Set("rk", `extensions={"profile":"ci"}`); err != nil {
		t.Fatalf("set rk: %v", err)
	}

	cfg := config.DefaultEvalConfig()
	cfg.Environment.Kwargs = map[string]string{"base_url": "https://old.example.test"}
	if err := applyRunConfigOverrides(cfg, cmd); err != nil {
		t.Fatalf("applyRunConfigOverrides: %v", err)
	}
	if got := cfg.Environment.Kwargs["base_url"]; got != "https://sandbox.example.test" {
		t.Fatalf("base_url kwarg = %q, want CLI override", got)
	}
	if got := cfg.Environment.Kwargs["extensions"]; got != `{"profile":"ci"}` {
		t.Fatalf("extensions kwarg = %q, want CLI value", got)
	}
}

func TestApplyRunConfigOverrides_EngineKwargs(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().SetNormalizeFunc(normalizeRunFlagName)
	cmd.Flags().StringArray(runtimeKwargFlagName, nil, "")
	cmd.Flags().StringArray(engineKwargFlagName, nil, "")
	if err := cmd.Flags().Set("engine-kwarg", "bypass_sandbox=1"); err != nil {
		t.Fatalf("set engine-kwarg: %v", err)
	}
	if err := cmd.Flags().Set("ek", "future_key=abc"); err != nil {
		t.Fatalf("set ek: %v", err)
	}

	cfg := config.DefaultEvalConfig()
	cfg.Engine.Kwargs = map[string]string{"bypass_sandbox": "0"}
	if err := applyRunConfigOverrides(cfg, cmd); err != nil {
		t.Fatalf("applyRunConfigOverrides: %v", err)
	}
	if got := cfg.Engine.Kwargs["bypass_sandbox"]; got != "1" {
		t.Fatalf("bypass_sandbox kwarg = %q, want CLI override %q", got, "1")
	}
	if got := cfg.Engine.Kwargs["future_key"]; got != "abc" {
		t.Fatalf("future_key kwarg = %q, want CLI value abc", got)
	}
}

func TestApplyRunConfigOverrides_EngineKwargInvalid(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().SetNormalizeFunc(normalizeRunFlagName)
	cmd.Flags().StringArray(runtimeKwargFlagName, nil, "")
	cmd.Flags().StringArray(engineKwargFlagName, nil, "")
	if err := cmd.Flags().Set("engine-kwarg", "no_equals_sign"); err != nil {
		t.Fatalf("set engine-kwarg: %v", err)
	}

	cfg := config.DefaultEvalConfig()
	if err := applyRunConfigOverrides(cfg, cmd); err == nil {
		t.Fatal("expected error for malformed --engine-kwarg")
	}
}

func TestApplyRunConfigOverrides_RuntimeType(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().String(runtimeFlagName, "", "")
	if err := cmd.Flags().Set(runtimeFlagName, testRuntimeOpenSandbox); err != nil {
		t.Fatalf("set runtime: %v", err)
	}

	cfg := config.DefaultEvalConfig()
	cfg.Environment.Type = "none"
	if err := applyRunConfigOverrides(cfg, cmd); err != nil {
		t.Fatalf("applyRunConfigOverrides: %v", err)
	}
	if got := cfg.Environment.Type; got != testRuntimeOpenSandbox {
		t.Fatalf("Environment.Type = %q, want opensandbox", got)
	}
}

func TestApplyRunConfigOverrides_RuntimeTypeUnsetPreservesConfig(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().String(runtimeFlagName, "", "")

	cfg := config.DefaultEvalConfig()
	cfg.Environment.Type = testRuntimeOpenSandbox
	if err := applyRunConfigOverrides(cfg, cmd); err != nil {
		t.Fatalf("applyRunConfigOverrides: %v", err)
	}
	if got := cfg.Environment.Type; got != testRuntimeOpenSandbox {
		t.Fatalf("Environment.Type = %q, want opensandbox", got)
	}
}

func TestApplyRunConfigOverrides_RuntimeTypeRejectsInvalid(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().String(runtimeFlagName, "", "")
	if err := cmd.Flags().Set(runtimeFlagName, "podman"); err != nil {
		t.Fatalf("set runtime: %v", err)
	}

	cfg := config.DefaultEvalConfig()
	if err := applyRunConfigOverrides(cfg, cmd); err == nil {
		t.Fatal("applyRunConfigOverrides: want error for invalid --runtime, got nil")
	}
}

func TestApplyRunConfigOverrides_RuntimeTypeRejectsTemporaryAgentHome(t *testing.T) {
	t.Parallel()

	for _, runtimeType := range []string{"docker", testRuntimeOpenSandbox, runtimeTypeNone} {
		cmd := &cobra.Command{}
		cmd.Flags().String(runtimeFlagName, "", "")
		if err := cmd.Flags().Set(runtimeFlagName, runtimeType); err != nil {
			t.Fatalf("set runtime: %v", err)
		}
		cfg := config.DefaultEvalConfig()
		cfg.Environment.Type = runtimeTypeNone
		cfg.Environment.AgentHome = "temporary"
		cfg.Environment.Image = "alpine:latest"
		err := applyRunConfigOverrides(cfg, cmd)
		if runtimeType == runtimeTypeNone {
			if err != nil {
				t.Errorf("--runtime none with agent_home temporary: %v", err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "agent_home: temporary") {
			t.Errorf("--runtime %s with agent_home temporary: error = %v, want agent_home rejection", runtimeType, err)
		}
	}
}

func TestApplyRunConfigOverrides_RuntimeTypeNoneRejectsNetworkPolicy(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().String(runtimeFlagName, "", "")
	if err := cmd.Flags().Set(runtimeFlagName, "none"); err != nil {
		t.Fatalf("set runtime: %v", err)
	}

	cfg := config.DefaultEvalConfig()
	cfg.Environment.Type = testRuntimeOpenSandbox
	cfg.Environment.NetworkPolicy = "deny_all"
	if err := applyRunConfigOverrides(cfg, cmd); err == nil {
		t.Fatal("applyRunConfigOverrides: want error for --runtime none with network_policy, got nil")
	}
	if got := cfg.Environment.Type; got != testRuntimeOpenSandbox {
		t.Fatalf("Environment.Type = %q, want unchanged after rejected override", got)
	}
}

func TestApplyRunConfigOverrides_UserConfigKwargs(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().SetNormalizeFunc(normalizeRunFlagName)
	cmd.Flags().StringArray(runtimeKwargFlagName, nil, "")
	if err := cmd.Flags().Set("runtime-kwarg", "base_url=https://cli.example.test"); err != nil {
		t.Fatalf("set runtime-kwarg: %v", err)
	}

	userCfg := userconfig.Config{
		RuntimeKwargs: map[string]userconfig.Kwargs{
			"opensandbox": {
				"base_url":   "https://userconfig.example.test",
				"extensions": "from-userconfig",
				"new_key":    "from-userconfig",
			},
		},
	}
	ctx := userconfig.WithContext(context.Background(), userCfg, nil)
	cmd.SetContext(ctx)

	cfg := config.DefaultEvalConfig()
	cfg.Environment.Type = "opensandbox"
	cfg.Environment.Kwargs = map[string]string{"extensions": "from-eval"}

	if err := applyRunConfigOverrides(cfg, cmd); err != nil {
		t.Fatalf("applyRunConfigOverrides: %v", err)
	}
	if got := cfg.Environment.Kwargs["base_url"]; got != "https://cli.example.test" {
		t.Fatalf("base_url = %q, want CLI override", got)
	}
	if got := cfg.Environment.Kwargs["extensions"]; got != "from-eval" {
		t.Fatalf("extensions = %q, want eval.yaml value (userconfig should NOT override)", got)
	}
	if got := cfg.Environment.Kwargs["new_key"]; got != "from-userconfig" {
		t.Fatalf("new_key = %q, want userconfig fill-in", got)
	}
}

func TestApplyRunConfigOverrides_RuntimeKwargRejectsInvalidFormat(t *testing.T) {
	t.Parallel()

	cmd := &cobra.Command{}
	cmd.Flags().SetNormalizeFunc(normalizeRunFlagName)
	cmd.Flags().StringArray(runtimeKwargFlagName, nil, "")
	if err := cmd.Flags().Set("runtime-kwarg", "base_url"); err != nil {
		t.Fatalf("set runtime-kwarg: %v", err)
	}

	err := applyRunConfigOverrides(config.DefaultEvalConfig(), cmd)
	if err == nil {
		t.Fatal("expected error for invalid runtime kwarg")
	}
	if got, want := err.Error(), `invalid --runtime-kwarg "base_url": expected key=value`; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func TestApplyRunConfigOverrides_RejectsInvalidParallelism(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		value     string
		wantError string
	}{
		{
			name:      "zero",
			value:     "0",
			wantError: "invalid --parallelism 0: must be >= 1",
		},
		{
			name:      "negative",
			value:     "-1",
			wantError: "invalid --parallelism -1: must be >= 1",
		},
		{
			name:      "too high",
			value:     "257",
			wantError: "invalid --parallelism 257: must be <= 256",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cmd := &cobra.Command{}
			cmd.Flags().Int("parallelism", 0, "")
			if err := cmd.Flags().Set("parallelism", tt.value); err != nil {
				t.Fatalf("set parallelism: %v", err)
			}

			err := applyRunConfigOverrides(config.DefaultEvalConfig(), cmd)
			if err == nil {
				t.Fatalf("expected error for parallelism=%s", tt.value)
			}
			if got := err.Error(); got != tt.wantError {
				t.Fatalf("unexpected error: %q", got)
			}
		})
	}
}

func TestRequestedModelRef_PrefersRawCLIValue(t *testing.T) {
	t.Parallel()
	model := config.ModelConfig{Provider: "yaml-provider", Name: "yaml-model"}
	if got := requestedModelRef(model, "", "opaque/model"); got != "opaque/model" {
		t.Fatalf("requestedModelRef() = %q, want opaque/model", got)
	}
	if got := requestedModelRef(model, "dashscope", "opaque/model"); got != "dashscope/opaque/model" {
		t.Fatalf("requestedModelRef() = %q, want dashscope/opaque/model", got)
	}
	if got := requestedModelRef(model, "dashscope", ""); got != "dashscope/yaml-model" {
		t.Fatalf("requestedModelRef() = %q, want dashscope/yaml-model", got)
	}
}

func TestFilterCases(t *testing.T) {
	t.Parallel()

	cases := []*config.CaseConfig{
		{ID: "basic-hello"},
		{ID: "basic-world"},
		{ID: "advanced-feature"},
	}

	// Include filter
	filtered := filterCases(cases, []string{"basic-*"}, nil)
	if len(filtered) != 2 {
		t.Errorf("include filter: expected 2, got %d", len(filtered))
	}

	// Exclude filter
	filtered = filterCases(cases, nil, []string{"basic-*"})
	if len(filtered) != 1 {
		t.Errorf("exclude filter: expected 1, got %d", len(filtered))
	}
	if filtered[0].ID != "advanced-feature" {
		t.Errorf("expected advanced-feature, got %s", filtered[0].ID)
	}
}
