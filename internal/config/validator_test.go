package config

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
	"gopkg.in/yaml.v3"

	"github.com/alibaba/skill-up/internal/logging"
)

func TestNegativeCaseExecutionLimits(t *testing.T) {
	t.Parallel()
	for _, value := range []int{-1, 0, 1} {
		cfg := DefaultEvalConfig()
		cfg.Cases.Files = []string{"case.yaml"}
		cfg.Cases.Defaults.MaxTurns, cfg.Cases.Defaults.TimeoutSeconds = value, value
		if err := NewValidator().ValidateEvalConfig(cfg); err != nil {
			t.Errorf("cases.defaults limit %d rejected; -1 must stay the opt-out: %v", value, err)
		}
		c := &CaseConfig{Input: Input{Prompt: "read"}, Constraints: Constraints{MaxTurns: value, TimeoutSeconds: value}}
		err := NewValidator().ValidateCaseConfig(c)
		switch {
		case value >= 0 && err != nil:
			t.Errorf("constraints limit %d rejected: %v", value, err)
		case value < 0 && (err == nil || !strings.Contains(err.Error(), "constraints.max_turns") || !strings.Contains(err.Error(), "constraints.timeout_seconds")):
			t.Errorf("negative constraints accepted or field missing: %v", err)
		}
	}
}

func TestNegativeCaseLimitReportsOnlyItsOwnField(t *testing.T) {
	t.Parallel()
	tests := []struct {
		constraints   Constraints
		want, notWant string
	}{
		{Constraints{MaxTurns: -1, TimeoutSeconds: 30}, "constraints.max_turns", "constraints.timeout_seconds"},
		{Constraints{MaxTurns: 3, TimeoutSeconds: -1}, "constraints.timeout_seconds", "constraints.max_turns"},
	}
	for _, tt := range tests {
		c := &CaseConfig{Input: Input{Prompt: "read"}, Constraints: tt.constraints}
		err := NewValidator().ValidateCaseConfig(c)
		if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), tt.notWant) {
			t.Errorf("constraints %+v: error = %v, want only %s", tt.constraints, err, tt.want)
		}
	}
}

func TestEnvironmentAgentHome(t *testing.T) {
	for _, kind := range []string{runtimeTypeNone, runtimeTypeDocker, runtimeTypeOpenSandbox} {
		for _, mode := range []string{"", "inherited", "temporary", "unknown"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				cfg := &EvalConfig{
					SchemaVersion: "v1alpha1",
					Environment:   Environment{Type: kind, AgentHome: mode, Image: "test-image"},
					Engine:        EngineConfig{Name: "claude_code"},
					Cases:         CasesConfig{Files: []string{"case.yaml"}},
					Judge:         JudgeConfig{Type: "rule_based"},
				}
				err := NewValidator().ValidateEvalConfig(cfg)
				wantErr := mode == "unknown" || (mode == "temporary" && kind != runtimeTypeNone)
				if wantErr && (err == nil || !strings.Contains(err.Error(), "environment.agent_home")) {
					t.Fatalf("error = %v, want agent_home error", err)
				}
				if !wantErr && err != nil {
					t.Fatal(err)
				}
				if got := cfg.Environment.ToRuntimeConfig().AgentHome; got != mode {
					t.Fatalf("runtime agent_home = %q, want %q", got, mode)
				}
			})
		}
	}
}

//nolint:maintidx,funlen // table-driven test cases drive the line count; splitting hurts readability.
func TestValidator_ValidateEvalConfig(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	tests := []struct {
		name    string
		cfg     *EvalConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid config with none runtime",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: false,
		},
		{
			name: "non-exact supported version remains compatible",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine:        EngineConfig{Name: "codex", Version: "latest"},
				Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
			},
			wantErr: false,
		},
		{
			name: "unsupported qoder version remains compatible",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine:        EngineConfig{Name: "qodercli", Version: "latest"},
				Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
			},
			wantErr: false,
		},
		{
			name: "invalid eval-level output_matches regex",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{{
						OutputMatches: &OutputMatchesRule{Not: []string{"["}},
					}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0].output_matches.not[0] is invalid regex",
		},
		{
			name: "empty success rule is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Success: []Rule{{}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0]: assertion has no recognizable matcher field",
		},
		{
			name: "success rule with several matchers is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{{
						OutputContains: &OutputContainsRule{All: []string{"done"}},
						ExitCode:       new(0),
						FilesExist:     []string{"report.md"},
					}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0]: assertion sets more than one matcher (output_contains, exit_code, files_exist); use one matcher per rule item",
		},
		{
			name: "failure rule with several matchers is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Failure: []Rule{{
						OutputContains: &OutputContainsRule{All: []string{"done"}},
						ExitCode:       new(0),
						FilesExist:     []string{"report.md"},
					}},
				},
			},
			wantErr: true,
			errMsg:  "judge.failure[0]: assertion sets more than one matcher (output_contains, exit_code, files_exist)",
		},
		{
			name: "script judge ignores unused rules with several matchers",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:       "script",
					ScriptPath: "evals/judge.sh",
					Success: []Rule{{
						ExitCode:   new(0),
						FilesExist: []string{"report.md"},
					}},
				},
			},
			wantErr: false,
		},
		{
			name: "empty failure rule is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Failure: []Rule{{}},
				},
			},
			wantErr: true,
			errMsg:  "judge.failure[0]: assertion has no recognizable matcher field",
		},
		{
			name: "empty output_contains matcher is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Success: []Rule{{OutputContains: &OutputContainsRule{}}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0].output_contains must include at least one of all, any, or not",
		},
		{
			name: "empty output_matches lists are rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Failure: []Rule{{OutputMatches: &OutputMatchesRule{Any: []string{}}}},
				},
			},
			wantErr: true,
			errMsg:  "judge.failure[0].output_matches must include at least one of all, any, or not",
		},
		{
			name: "empty turn_response_contains matcher is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Success: []Rule{{TurnResponseContains: &TurnResponseContainsRule{Turn: 1}}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0].turn_response_contains must include at least one of contains_all or contains_any",
		},
		{
			name: "empty turn_response_not_contains matcher is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Success: []Rule{{TurnResponseNotContains: &TurnResponseNotContainsRule{Turn: 1}}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0].turn_response_not_contains.not_contains must not be empty",
		},
		{
			name: "blank output_contains entry is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Success: []Rule{{OutputContains: &OutputContainsRule{All: []string{""}}}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0].output_contains.all[0] must not be empty",
		},
		{
			name: "blank turn_response matcher entry is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Success: []Rule{{TurnResponseContains: &TurnResponseContainsRule{Turn: 1, ContainsAll: []string{"ok", ""}}}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0].turn_response_contains.contains_all[1] must not be empty",
		},
		{
			// Whitespace is a matcher: the runtime passes it to strings.Contains
			// and regexp.MatchString as written, so ["\n"] asserts a single-line
			// output and ["  "] rejects a double space.
			name: "whitespace matchers are accepted",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{OutputContains: &OutputContainsRule{Not: []string{"\n"}}},
						{OutputContains: &OutputContainsRule{All: []string{" ", "\t"}}},
						{OutputMatches: &OutputMatchesRule{Not: []string{"  ", "\\s{3}"}}},
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 1, ContainsAny: []string{"\n"}}},
						{TurnResponseNotContains: &TurnResponseNotContainsRule{Turn: 1, NotContains: []string{"  "}}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "matchers with values are accepted",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{OutputContains: &OutputContainsRule{Not: []string{"error"}}},
						{OutputMatches: &OutputMatchesRule{Any: []string{"^ok$"}}},
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 1, ContainsAll: []string{"ok"}}},
						{TurnResponseNotContains: &TurnResponseNotContainsRule{Turn: 1, NotContains: []string{"error"}}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "rules with supported matchers are accepted",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{OutputContains: &OutputContainsRule{All: []string{"ok"}}},
						{OutputMatches: &OutputMatchesRule{All: []string{"ok"}}},
						{ExitCode: new(0)},
						{ToolCalled: &ToolCalledRule{Name: "read"}},
						{FilesExist: []string{"out.txt"}},
						{FilesNotExist: []string{"secret.txt"}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid config with opensandbox runtime image",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:  "opensandbox",
					Image: "ubuntu:24.04",
				},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: false,
		},
		{
			name: "valid config with opensandbox template",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:            "opensandbox",
					SandboxTemplate: "ubuntu:24.04",
				},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: false,
		},
		{
			name: "missing schema_version",
			cfg: &EvalConfig{
				Environment: Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: true,
			errMsg:  "schema_version is required",
		},
		{
			name: "invalid schema_version",
			cfg: &EvalConfig{
				SchemaVersion: "v1beta",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: true,
			errMsg:  "schema_version must be 'v1' (or deprecated 'v1alpha1')",
		},
		{
			name: "missing environment.type",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: true,
			errMsg:  "environment.type is required",
		},
		{
			name: "invalid environment.type",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "invalid"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: true,
			errMsg:  "environment.type must be one of",
		},
		{
			name: "opensandbox without image or template uses runtime default",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "opensandbox"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: false,
		},
		{
			name: "missing engine.name",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: true,
			errMsg:  "engine.name is required",
		},
		{
			name: "missing engine.model.provider is valid",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Name: "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: false,
		},
		{
			name: "missing engine.model.name is valid",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: false,
		},
		{
			name: "missing both engine.model.provider and name is valid",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name:  "claude_code",
					Model: ModelConfig{},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: false,
		},
		{
			name: "empty cases.files",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{Files: []string{}},
				Judge: JudgeConfig{
					Type: "rule_based",
				},
			},
			wantErr: true,
			errMsg:  "cases.files must contain at least one case file",
		},
		{
			name: "no global judge is valid",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{},
			},
			wantErr: false,
		},
		{
			name: "retry policy max_retries above limit",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
					RetryPolicy: RetryPolicy{
						MaxRetries: maxRetryPolicyRetries + 1,
					},
				},
			},
			wantErr: true,
			errMsg:  "cases.retry_policy.max_retries must be <=",
		},
		{
			name: "invalid judge.type at eval level is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "invalid",
				},
			},
			wantErr: true,
			errMsg:  "judge.type must be one of",
		},
		{
			name: "valid judge context at eval level",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Context: &JudgeContextConfig{
						Profile:        "standard",
						Transcript:     "file_ref",
						GeneratedFiles: "index",
						Attachments:    []JudgeContextAttachment{{Path: "fixtures/result.json"}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "invalid judge context at eval level",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Context: &JudgeContextConfig{Profile: "legacy"},
				},
			},
			wantErr: true,
			errMsg:  "judge.context.profile must be one of: minimal, standard",
		},
		{
			name: "script without script_path at eval level is checked by ValidateAll",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "script",
				},
			},
			wantErr: false,
		},
		{
			name: "agent_judge without model at eval level is checked by ValidateAll",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type: "agent_judge",
				},
			},
			wantErr: false,
		},
		{
			name: "agent_judge with zero threshold",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:          "agent_judge",
					Model:         "test-model",
					Criteria:      []string{"criterion"},
					PassThreshold: new(0.0),
				},
			},
			wantErr: false,
		},
		{
			name: "agent_judge with threshold above one at eval level is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine: EngineConfig{
					Name: "claude_code",
					Model: ModelConfig{
						Provider: "anthropic",
						Name:     "claude-sonnet-4-6",
					},
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
				Judge: JudgeConfig{
					Type:          "agent_judge",
					Model:         "test-model",
					Criteria:      []string{"criterion"},
					PassThreshold: new(1.1),
				},
			},
			wantErr: true,
			errMsg:  "judge.pass_threshold must be between",
		},
		{
			name: "valid network_policy deny_all with opensandbox",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "opensandbox",
					NetworkPolicy: "deny_all",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: false,
		},
		{
			name: "valid network_policy allow_declared with opensandbox",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "opensandbox",
					NetworkPolicy: "allow_declared",
					AllowedEgress: []string{"pypi.org", "*.githubusercontent.com"},
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: false,
		},
		{
			name: "allow_declared without allowed_egress is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "opensandbox",
					NetworkPolicy: "allow_declared",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "network_policy: allow_declared requires a non-empty allowed_egress list",
		},
		{
			name: "allowed_egress with deny_all is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "opensandbox",
					NetworkPolicy: "deny_all",
					AllowedEgress: []string{"pypi.org"},
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "allowed_egress is only valid with network_policy: allow_declared",
		},
		{
			name: "allowed_egress without network_policy is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "opensandbox",
					AllowedEgress: []string{"pypi.org"},
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "allowed_egress requires network_policy: allow_declared",
		},
		{
			name: "allowed_egress entry as URL is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "opensandbox",
					NetworkPolicy: "allow_declared",
					AllowedEgress: []string{"https://pypi.org/simple"},
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "must be a bare FQDN or wildcard domain",
		},
		{
			name: "invalid network_policy value",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "opensandbox",
					NetworkPolicy: "allow_all",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "network_policy must be one of: deny_all, allow_declared",
		},
		{
			name: "network_policy with none runtime is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "none",
					NetworkPolicy: "deny_all",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "network_policy requires environment.type opensandbox",
		},
		{
			name: "valid docker runtime type",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:  "docker",
					Image: "alpine:3.20",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: false,
		},
		{
			name: "docker without image is rejected at validation",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type: "docker",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "environment.image is required when environment.type is docker",
		},
		{
			name: "docker with relative workspace_mount is rejected at validation",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:           "docker",
					Image:          "alpine:3.20",
					WorkspaceMount: "rel/path",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "environment.workspace_mount must be absolute when environment.type is docker",
		},
		{
			name: "docker with absolute workspace_mount is valid",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:           "docker",
					Image:          "alpine:3.20",
					WorkspaceMount: "/work",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: false,
		},
		{
			name: "valid docker with deny_all network policy",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "docker",
					Image:         "alpine:3.20",
					NetworkPolicy: "deny_all",
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: false,
		},
		{
			name: "docker with allow_declared is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment: Environment{
					Type:          "docker",
					Image:         "alpine:3.20",
					NetworkPolicy: "allow_declared",
					AllowedEgress: []string{"pypi.org"},
				},
				Engine: EngineConfig{
					Name: "claude_code",
				},
				Cases: CasesConfig{
					Files: []string{"evals/cases/test.yaml"},
				},
			},
			wantErr: true,
			errMsg:  "allow_declared is not supported for environment.type docker",
		},
		{
			name: "supported report formats are accepted",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine:        EngineConfig{Name: "codex"},
				Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
				Report:        ReportConfig{Formats: []string{"json", "junit", "html"}},
			},
			wantErr: false,
		},
		{
			name: "unknown report format is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine:        EngineConfig{Name: "codex"},
				Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
				Report:        ReportConfig{Formats: []string{"json", "bogus"}},
			},
			wantErr: true,
			errMsg:  `report.formats[1] must be one of json, junit, html (got "bogus")`,
		},
		{
			name: "empty report format entry is rejected",
			cfg: &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine:        EngineConfig{Name: "codex"},
				Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
				Report:        ReportConfig{Formats: []string{""}},
			},
			wantErr: true,
			errMsg:  "report.formats[0] must not be empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validator.ValidateEvalConfig(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateEvalConfig() error = %v, wantErr %v", err, tt.wantErr)

				return
			}
			if tt.wantErr && err != nil {
				if tt.errMsg != "" && !contains(err.Error(), tt.errMsg) {
					t.Errorf("ValidateEvalConfig() error = %v, should contain %v", err, tt.errMsg)
				}
			}
		})
	}
}

func TestValidateEvalMCP(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		servers []MCPServer
		want    []string
	}{
		{name: "real and mocked servers", servers: []MCPServer{{Name: "docs", Mode: "real"}, {Name: "shop", Mode: "mocked"}}},
		{name: "no servers"},
		{name: "empty name", servers: []MCPServer{{Mode: "real"}}, want: []string{"mcp.servers[0].name is required"}},
		{name: "blank name", servers: []MCPServer{{Name: "   ", Mode: "real"}}, want: []string{"mcp.servers[0].name is required"}},
		{name: "duplicate name", servers: []MCPServer{{Name: "shop", Mode: "mocked"}, {Name: "shop", Mode: "real"}}, want: []string{`mcp.servers[1].name "shop" is duplicated`}},
		{name: "misspelled mode", servers: []MCPServer{{Name: "shop", Mode: "mock"}}, want: []string{"mcp.servers[0].mode must be one of: mocked, real"}},
		{name: "missing mode", servers: []MCPServer{{Name: "shop"}}, want: []string{"mcp.servers[0].mode must be one of: mocked, real"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := validateEvalMCP(MCPConfig{Servers: tc.servers})
			if !slices.Equal(got, tc.want) {
				t.Fatalf("validateEvalMCP() = %q, want %q", got, tc.want)
			}
		})
	}
}

// The check runs through the public entry point that validate and run use.
func TestValidateEvalConfigRejectsInvalidMCPServers(t *testing.T) {
	t.Parallel()

	cfg := &EvalConfig{
		SchemaVersion: "v1alpha1",
		Environment:   Environment{Type: "none"},
		Engine:        EngineConfig{Name: "claude_code"},
		Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
		MCP:           MCPConfig{Servers: []MCPServer{{Name: "   ", Mode: "mocked", ConfigRef: "evals/mcp.yaml"}}},
	}
	err := NewValidator().ValidateEvalConfig(cfg)
	if err == nil || !strings.Contains(err.Error(), "mcp.servers[0].name is required") {
		t.Fatalf("ValidateEvalConfig() error = %v, want a required-name error", err)
	}
	cfg.MCP.Servers[0] = MCPServer{Name: "shop", Mode: "mock", ConfigRef: "evals/mcp.yaml"}
	err = NewValidator().ValidateEvalConfig(cfg)
	if err == nil || !strings.Contains(err.Error(), "mcp.servers[0].mode must be one of: mocked, real") {
		t.Fatalf("ValidateEvalConfig() error = %v, want an invalid-mode error", err)
	}
}

// nolint:funlen,maintidx // table-driven test cases drive the line count; splitting hurts readability.
func TestValidator_ValidateCaseConfig(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	tests := []struct {
		name    string
		cfg     *CaseConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid case with prompt",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
			},
			wantErr: false,
		},
		{
			name: "valid case with turns",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
						{Role: "user", Content: "How are you?"},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid output_matches rules",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{{
						OutputMatches: &OutputMatchesRule{
							All: []string{`(?m)^## Status$`},
							Any: []string{`(?i)pass`, `(?i)success`},
							Not: []string{`(?i)api[_-]?key\s*=`},
						},
					}},
					Failure: []Rule{{
						OutputMatches: &OutputMatchesRule{Any: []string{`BEGIN PRIVATE KEY`}},
					}},
				},
			},
			wantErr: false,
		},
		{
			name: "invalid output_matches success regex",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{{
						OutputMatches: &OutputMatchesRule{All: []string{"["}},
					}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0].output_matches.all[0] is invalid regex",
		},
		{
			name: "invalid output_matches failure regex",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Failure: []Rule{{
						OutputMatches: &OutputMatchesRule{Any: []string{"["}},
					}},
				},
			},
			wantErr: true,
			errMsg:  "judge.failure[0].output_matches.any[0] is invalid regex",
		},
		{
			name: "empty success rule is rejected",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Success: []Rule{{}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0]: assertion has no recognizable matcher field",
		},
		{
			name: "empty failure rule is rejected",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Failure: []Rule{{}},
				},
			},
			wantErr: true,
			errMsg:  "judge.failure[0]: assertion has no recognizable matcher field",
		},
		{
			name: "empty output_contains matcher is rejected in a case judge",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				Judge: JudgeConfig{
					Type:    "rule_based",
					Success: []Rule{{OutputContains: &OutputContainsRule{All: []string{}, Any: []string{}, Not: []string{}}}},
				},
			},
			wantErr: true,
			errMsg:  "judge.success[0].output_contains must include at least one of all, any, or not",
		},
		{
			name: "turn-level matcher rules with valid turn references are accepted",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
						{Role: "user", Content: "Again"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 1, ContainsAll: []string{"hi"}}},
						{TurnResponseNotContains: &TurnResponseNotContainsRule{Turn: 2, NotContains: []string{"bye"}}},
						{ToolCalledInTurn: &ToolCalledInTurnRule{Turn: 1, Name: "read"}},
						{ToolNotCalledInTurn: &ToolNotCalledInTurnRule{Turn: 2, Name: "bash"}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "missing prompt and turns",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{},
			},
			wantErr: true,
			errMsg:  "input.prompt or input.turns is required",
		},
		{
			name: "prompt and turns are mutually exclusive",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
					Turns:  []Turn{{Role: "user", Content: "Hi"}},
				},
			},
			wantErr: true,
			errMsg:  "input.prompt and input.turns are mutually exclusive",
		},
		{
			name: "turn with missing role",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Turns: []Turn{
						{Content: "Hello"},
					},
				},
			},
			wantErr: true,
			errMsg:  "input.turns[0].role is required",
		},
		{
			name: "turn with non-user role",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Turns: []Turn{
						{Role: "assistant", Content: "Hello"},
					},
				},
			},
			wantErr: true,
			errMsg:  "input.turns[0].role must be \"user\"",
		},
		{
			name: "turn with missing content",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Turns: []Turn{
						{Role: "user"},
					},
				},
			},
			wantErr: true,
			errMsg:  "input.turns[0].content is required",
		},
		{
			name: "turn with negative timeout_seconds",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hi", TimeoutSeconds: -1},
					},
				},
			},
			wantErr: true,
			errMsg:  "input.turns[0].timeout_seconds must be non-negative",
		},
		{
			name: "case-level agent_judge with negative threshold",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type:          "agent_judge",
					Model:         "test-model",
					Criteria:      []string{"criterion"},
					PassThreshold: new(-0.1),
				},
			},
			wantErr: true,
			errMsg:  "judge.pass_threshold must be between 0.0 and 1.0",
		},
		{
			name: "case-level judge with negative timeout_seconds",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type:           "script",
					ScriptPath:     "check.sh",
					TimeoutSeconds: new(-1),
				},
			},
			wantErr: true,
			errMsg:  "judge.timeout_seconds must be non-negative",
		},
		{
			name: "valid case-level mocked MCP override",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				MCP: MCPConfig{Servers: []MCPServer{
					{Name: "project-mgmt", Mode: "mocked", ConfigRef: "evals/fixtures/mcp/open.yaml"},
				}},
			},
			wantErr: false,
		},
		{
			name: "valid case-level filesystem mocked MCP override without config_ref",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				MCP: MCPConfig{Servers: []MCPServer{
					{Name: "filesystem", Mode: "mocked"},
				}},
			},
			wantErr: false,
		},
		{
			name: "case-level agent_judge with valid context",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type:     "agent_judge",
					Model:    "test-model",
					Criteria: []string{"criterion"},
					Context: &JudgeContextConfig{
						Profile:        "minimal",
						FinalMessage:   "truncate",
						Transcript:     "omit",
						WorkspaceDiff:  "file_ref",
						GeneratedFiles: "index",
						Limits:         &JudgeContextLimits{MaxBytes: 1024},
						Attachments:    []JudgeContextAttachment{{Path: "fixtures/result.json"}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "case-level real MCP rejected",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				MCP: MCPConfig{Servers: []MCPServer{
					{Name: "project-mgmt", Mode: "real"},
				}},
			},
			wantErr: true,
			errMsg:  "must use mode: mocked",
		},
		{
			name: "case-level MCP missing name",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				MCP: MCPConfig{Servers: []MCPServer{
					{Mode: "mocked"},
				}},
			},
			wantErr: true,
			errMsg:  "mcp.servers[0].name is required",
		},
		{
			name: "case-level MCP missing config_ref",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				MCP: MCPConfig{Servers: []MCPServer{
					{Name: "svc", Mode: "mocked"},
				}},
			},
			wantErr: true,
			errMsg:  "mocked mode requires config_ref",
		},
		{
			name: "case-level MCP duplicate names",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				MCP: MCPConfig{Servers: []MCPServer{
					{Name: "svc", Mode: "mocked", ConfigRef: "evals/fixtures/mcp/open.yaml"},
					{Name: "svc", Mode: "mocked", ConfigRef: "evals/fixtures/mcp/closed.yaml"},
				}},
			},
			wantErr: true,
			errMsg:  "is duplicated",
		},
		{
			name: "case-level MCP with endpoint rejected",
			cfg: &CaseConfig{
				ID:    "test-case",
				Input: Input{Prompt: "Say hello"},
				MCP: MCPConfig{Servers: []MCPServer{
					{Name: "svc", Mode: "mocked", Endpoint: "http://localhost:1234"},
				}},
			},
			wantErr: true,
			errMsg:  "does not support endpoint",
		},
		{
			name: "case-level agent_judge with invalid context profile",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type:     "agent_judge",
					Model:    "test-model",
					Criteria: []string{"criterion"},
					Context:  &JudgeContextConfig{Profile: "legacy"},
				},
			},
			wantErr: true,
			errMsg:  "judge.context.profile must be one of: minimal, standard",
		},
		{
			name: "case-level agent_judge with invalid context mode",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type:     "agent_judge",
					Model:    "test-model",
					Criteria: []string{"criterion"},
					Context:  &JudgeContextConfig{Transcript: "inline"},
				},
			},
			wantErr: true,
			errMsg:  "judge.context.transcript must be one of: include, omit, truncate, file_ref",
		},
		{
			name: "case-level agent_judge with empty attachment path",
			cfg: &CaseConfig{
				ID: "test-case",
				Input: Input{
					Prompt: "Say hello",
				},
				Judge: JudgeConfig{
					Type:     "agent_judge",
					Model:    "test-model",
					Criteria: []string{"criterion"},
					Context:  &JudgeContextConfig{Attachments: []JudgeContextAttachment{{}}},
				},
			},
			wantErr: true,
			errMsg:  "judge.context.attachments[0].path must not be empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validator.ValidateCaseConfig(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateCaseConfig() error = %v, wantErr %v", err, tt.wantErr)

				return
			}
			if tt.wantErr && err != nil {
				if tt.errMsg != "" && !contains(err.Error(), tt.errMsg) {
					t.Errorf("ValidateCaseConfig() error = %v, should contain %v", err, tt.errMsg)
				}
			}
		})
	}
}

func TestValidator_CaseIDPathSafety(t *testing.T) {
	t.Parallel()

	validLongID := "a" + strings.Repeat("b", 63)
	tests := []struct {
		name    string
		id      string
		wantErr bool
	}{
		{name: "empty is resolved by loader", id: ""},
		{name: "ascii letters and digits", id: "Case01"},
		{name: "underscore and hyphen", id: "case_01-prod"},
		{name: "maximum length", id: validLongID},
		{name: "parent traversal", id: "../victim", wantErr: true},
		{name: "cleaned traversal", id: "a/../b", wantErr: true},
		{name: "absolute path", id: "/tmp/victim", wantErr: true},
		{name: "backslash traversal", id: `..\victim`, wantErr: true},
		{name: "leading punctuation", id: "-case", wantErr: true},
		{name: "too long", id: "a" + strings.Repeat("b", 64), wantErr: true},
		{name: "space", id: "case id", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := &CaseConfig{ID: tt.id, Input: Input{Prompt: "hello"}}
			err := NewValidator().ValidateCaseConfig(cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateCaseConfig(%q) error = %v, wantErr %t", tt.id, err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), "id must start with an ASCII letter or digit") {
				t.Fatalf("ValidateCaseConfig(%q) error = %v, want case ID safety diagnostic", tt.id, err)
			}
		})
	}
}

func TestValidator_ValidateAll(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	validEval := &EvalConfig{
		SchemaVersion: "v1alpha1",
		Environment:   Environment{Type: "none"},
		Engine: EngineConfig{
			Name: "claude_code",
			Model: ModelConfig{
				Provider: "anthropic",
				Name:     "claude-sonnet-4-6",
			},
		},
		Cases: CasesConfig{
			Files: []string{"evals/cases/test.yaml"},
		},
		Judge: JudgeConfig{
			Type: "rule_based",
		},
	}

	t.Run("valid eval and cases", func(t *testing.T) {
		t.Parallel()
		result := &EvalResult{
			Eval: validEval,
			Cases: []*CaseConfig{
				{ID: "test", Input: Input{Prompt: "test"}},
			},
		}
		if err := validator.ValidateAll(result); err != nil {
			t.Errorf("ValidateAll() error = %v, want nil", err)
		}
	})

	t.Run("invalid case", func(t *testing.T) {
		t.Parallel()
		result := &EvalResult{
			Eval: validEval,
			Cases: []*CaseConfig{
				{ID: "test", Input: Input{}}, // missing prompt and turns
			},
		}
		if err := validator.ValidateAll(result); err == nil {
			t.Error("ValidateAll() expected error for invalid case")
		}
	})
}

func TestValidateEvalConfigRejectsNaNPassThreshold(t *testing.T) {
	t.Parallel()
	cfg := DefaultEvalConfig()
	cfg.Cases.Files = []string{"case.yaml"}
	cfg.Judge = JudgeConfig{Type: judgeTypeAgentJudge, Model: "test-model", Criteria: []string{"check"}}
	if err := yaml.Unmarshal([]byte("pass_threshold: .nan"), &cfg.Judge); err != nil {
		t.Fatal(err)
	}
	err := NewValidator().ValidateEvalConfig(cfg)
	if err == nil || !strings.Contains(err.Error(), "judge.pass_threshold") {
		t.Fatalf("ValidateEvalConfig() error = %v, want invalid pass_threshold", err)
	}
}

func TestValidator_JudgeSkills(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	base := func(judge JudgeConfig) *EvalConfig {
		return &EvalConfig{
			SchemaVersion: "v1alpha1",
			Environment:   Environment{Type: "none"},
			Engine:        EngineConfig{Name: "claude_code"},
			Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
			Judge:         judge,
		}
	}

	tests := []struct {
		name   string
		judge  JudgeConfig
		errMsg string
	}{
		{
			name: "agent_judge accepts skills",
			judge: JudgeConfig{
				Type:     "agent_judge",
				Model:    "test-model",
				Criteria: []string{"criterion"},
				Skills:   []SkillRef{{Source: "local_path", Path: "evals/fixtures/judge-skill"}},
			},
		},
		{
			name: "rule_based rejects skills",
			judge: JudgeConfig{
				Type:   "rule_based",
				Skills: []SkillRef{{Source: "local_path", Path: "evals/fixtures/judge-skill"}},
			},
			errMsg: "judge.skills is only supported",
		},
		{
			name: "local_path requires path",
			judge: JudgeConfig{
				Type:     "agent_judge",
				Model:    "test-model",
				Criteria: []string{"criterion"},
				Skills:   []SkillRef{{Source: "local_path"}},
			},
			errMsg: "judge.skills[0].path is required",
		},
		{
			name: "non local source requires path",
			judge: JudgeConfig{
				Type:     "agent_judge",
				Model:    "test-model",
				Criteria: []string{"criterion"},
				Skills:   []SkillRef{{Source: "registry"}},
			},
			errMsg: "judge.skills[0].path is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validator.ValidateEvalConfig(base(tt.judge))
			if tt.errMsg == "" {
				if err != nil {
					t.Fatalf("ValidateEvalConfig() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.errMsg) {
				t.Fatalf("ValidateEvalConfig() error = %v, want containing %q", err, tt.errMsg)
			}
		})
	}
}

func TestValidator_JudgeSkillPatterns(t *testing.T) {
	t.Parallel()

	cfg := &EvalConfig{
		SchemaVersion: "v1alpha1",
		Environment:   Environment{Type: "none"},
		Engine:        EngineConfig{Name: "claude_code"},
		Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
		Judge: JudgeConfig{
			Type:     "agent_judge",
			Model:    "test-model",
			Criteria: []string{"criterion"},
			Skills: []SkillRef{{
				Source:  "local_path",
				Path:    "evals/fixtures/judge-skill",
				Exclude: []string{"["},
			}},
		},
	}
	err := NewValidator().ValidateEvalConfig(cfg)
	want := "judge.skills[0].exclude[0] is not a valid glob pattern"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("ValidateEvalConfig() error = %v, want containing %q", err, want)
	}
}

func TestValidator_SkillPatterns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		include []string
		exclude []string
		errMsg  string
	}{
		{name: "valid", include: []string{"SKILL.md", "references/**"}, exclude: []string{"references/drafts/**"}},
		{name: "empty", include: []string{""}, errMsg: "skills[0].include[0] must not be empty"},
		{name: "invalid glob", exclude: []string{"["}, errMsg: "skills[0].exclude[0] is not a valid glob pattern"},
		{name: "absolute", exclude: []string{"/tmp/**"}, errMsg: "skills[0].exclude[0] must be relative to the skill path"},
		{name: "backslash", exclude: []string{`.qoder\repowiki\**`}, errMsg: "skills[0].exclude[0] must use '/' as the path separator"},
		{name: "parent segment", include: []string{"../SKILL.md"}, errMsg: "skills[0].include[0] must not contain a parent-directory segment"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine:        EngineConfig{Name: "claude_code"},
				Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
				Skills: []SkillRef{{
					Source:  "local_path",
					Path:    ".",
					Include: tt.include,
					Exclude: tt.exclude,
				}},
			}
			err := NewValidator().ValidateEvalConfig(cfg)
			if tt.errMsg == "" {
				if err != nil {
					t.Fatalf("ValidateEvalConfig() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.errMsg) {
				t.Fatalf("ValidateEvalConfig() error = %v, want containing %q", err, tt.errMsg)
			}
		})
	}
}

// caseIDSrc pairs an effective case ID with the cases.files entry it was
// loaded from, as the loader populates CaseConfig.ID / CaseConfig.SourceFile.
type caseIDSrc struct {
	id  string
	src string
}

// TestValidator_ValidateCases_Duplicates covers rejection of duplicate case IDs
// (explicit and filename-derived) and duplicate cases.files references, keyed
// off each case's ID and SourceFile so it holds for any subset.
func TestValidator_ValidateCases_Duplicates(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	buildCases := func(pairs ...caseIDSrc) []*CaseConfig {
		cases := make([]*CaseConfig, len(pairs))
		for i, p := range pairs {
			cases[i] = &CaseConfig{ID: p.id, SourceFile: p.src, Input: Input{Prompt: "x"}}
		}
		return cases
	}

	tests := []struct {
		name      string
		cases     []caseIDSrc
		wantParts []string // non-empty means expect an error containing every part
	}{
		{
			name:      "duplicate explicit id names both files",
			cases:     []caseIDSrc{{"dup", "evals/cases/a.yaml"}, {"dup", "evals/cases/b.yaml"}},
			wantParts: []string{`duplicate case id "dup"`, "evals/cases/a.yaml", "evals/cases/b.yaml"},
		},
		{
			name:      "duplicate filename-derived id",
			cases:     []caseIDSrc{{"smoke", "evals/cases/smoke.yaml"}, {"smoke", "evals/full/smoke.yaml"}},
			wantParts: []string{`duplicate case id "smoke"`},
		},
		{
			name:      "duplicate file reference after normalization",
			cases:     []caseIDSrc{{"a", "evals/cases/a.yaml"}, {"a", "./evals/cases/a.yaml"}},
			wantParts: []string{"cases.files lists"},
		},
		{
			name:      "unique ids and files pass",
			cases:     []caseIDSrc{{"a", "evals/cases/a.yaml"}, {"b", "evals/cases/b.yaml"}},
			wantParts: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validator.ValidateCases(buildCases(tt.cases...))
			if len(tt.wantParts) == 0 {
				if err != nil {
					t.Fatalf("ValidateCases() error = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %v, got nil", tt.wantParts)
			}
			for _, part := range tt.wantParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("error %q missing expected substring %q", err.Error(), part)
				}
			}
		})
	}
}

func TestValidator_ValidateAll_CaseAgentJudgeInheritsGlobalModel(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	result := &EvalResult{
		Eval: &EvalConfig{
			SchemaVersion: "v1alpha1",
			Environment:   Environment{Type: "none"},
			Engine:        EngineConfig{Name: "claude_code"},
			Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
			Judge: JudgeConfig{
				Type:     "agent_judge",
				Model:    "global-model",
				Criteria: []string{"global criterion"},
			},
		},
		Cases: []*CaseConfig{
			{
				ID:    "case-agent-judge",
				Input: Input{Prompt: "test"},
				Judge: JudgeConfig{
					Type:     "agent_judge",
					Criteria: []string{"case criterion"},
					Skills:   []SkillRef{{Source: "local_path", Path: "evals/fixtures/case-judge"}},
				},
			},
		},
	}

	if err := validator.ValidateAll(result); err != nil {
		t.Fatalf("ValidateAll() error = %v, want nil", err)
	}
}

func TestValidator_ValidateAll_EffectiveAgentJudgeRequiresCriteria(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	result := &EvalResult{
		Eval: &EvalConfig{
			SchemaVersion: "v1alpha1",
			Environment:   Environment{Type: "none"},
			Engine:        EngineConfig{Name: "claude_code"},
			Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
			Judge: JudgeConfig{
				Type:  "agent_judge",
				Model: "global-model",
			},
		},
		Cases: []*CaseConfig{
			{ID: "case-agent-judge", Input: Input{Prompt: "test"}},
		},
	}

	err := validator.ValidateAll(result)
	if err == nil || !strings.Contains(err.Error(), "judge.criteria is required") {
		t.Fatalf("ValidateAll() error = %v, want missing criteria", err)
	}
}

// TestValidator_ValidateCases_OnlyChecksGivenCases confirms ValidateCases
// validates just the cases passed to it: an invalid case omitted from the slice
// does not cause a failure, while passing the invalid case still catches it.
func TestValidator_ValidateCases_OnlyChecksGivenCases(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	valid := &CaseConfig{ID: "smoke", SourceFile: "evals/cases/smoke.yaml", Input: Input{Prompt: "hi"}}
	invalid := &CaseConfig{ID: "full", SourceFile: "evals/cases/full.yaml"} // missing prompt and turns

	if err := validator.ValidateCases([]*CaseConfig{valid}); err != nil {
		t.Fatalf("ValidateCases([valid]) = %v, want nil", err)
	}
	if err := validator.ValidateCases([]*CaseConfig{valid, invalid}); err == nil {
		t.Fatal("ValidateCases([valid, invalid]) = nil, want error for the invalid case")
	}
}

func TestValidator_ValidateCasesWithEvalDefaults_AllowsLoadedCasesWithoutCaseFiles(t *testing.T) {
	t.Parallel()
	validator := NewValidator()
	eval := DefaultEvalConfig()
	eval.Cases.Files = nil

	valid := &CaseConfig{ID: "anthropic-case", Input: Input{Prompt: "hi"}}
	if err := validator.ValidateCasesWithEvalDefaults(eval, []*CaseConfig{valid}); err != nil {
		t.Fatalf("ValidateCasesWithEvalDefaults() error = %v, want nil", err)
	}
	if err := validator.ValidateAll(&EvalResult{Eval: eval, Cases: []*CaseConfig{valid}}); err == nil {
		t.Fatal("ValidateAll() error = nil, want missing cases.files error")
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsHelper(s, substr))
}

func containsHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}

	return false
}

func TestValidator_CollectArtifacts(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	t.Run("valid globs on eval config", func(t *testing.T) {
		t.Parallel()
		cfg := &EvalConfig{
			SchemaVersion: "v1alpha1",
			Environment:   Environment{Type: "none"},
			Engine:        EngineConfig{Name: "claude_code"},
			Cases: CasesConfig{
				Files:    []string{"evals/cases/a.yaml"},
				Defaults: CaseDefaults{CollectArtifacts: []string{"**/*.json", "docs/*.md", "out/**"}},
			},
		}
		if err := validator.ValidateEvalConfig(cfg); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("empty glob on eval config", func(t *testing.T) {
		t.Parallel()
		cfg := &EvalConfig{
			SchemaVersion: "v1alpha1",
			Environment:   Environment{Type: "none"},
			Engine:        EngineConfig{Name: "claude_code"},
			Cases: CasesConfig{
				Files:    []string{"evals/cases/a.yaml"},
				Defaults: CaseDefaults{CollectArtifacts: []string{"  "}},
			},
		}
		err := validator.ValidateEvalConfig(cfg)
		if err == nil || !strings.Contains(err.Error(), "cases.defaults.collect_artifacts[0] must not be empty") {
			t.Fatalf("expected empty-glob error, got %v", err)
		}
	})

	t.Run("invalid glob on case config", func(t *testing.T) {
		t.Parallel()
		cfg := &CaseConfig{
			ID:               "c1",
			Input:            Input{Prompt: "hi"},
			CollectArtifacts: []string{"[unterminated"},
		}
		err := validator.ValidateCaseConfig(cfg)
		if err == nil || !strings.Contains(err.Error(), "collect_artifacts[0] is not a valid glob pattern") {
			t.Fatalf("expected invalid-glob error, got %v", err)
		}
	})

	t.Run("patterns outside the workspace", func(t *testing.T) {
		t.Parallel()
		for _, p := range []string{"/workspace/out/report.md", "../out/*.md", "out/../../a.json", " /out/*.md"} {
			evalCfg := &EvalConfig{
				SchemaVersion: "v1alpha1",
				Environment:   Environment{Type: "none"},
				Engine:        EngineConfig{Name: "claude_code"},
				Cases: CasesConfig{
					Files:    []string{"evals/cases/a.yaml"},
					Defaults: CaseDefaults{CollectArtifacts: []string{p}},
				},
			}
			err := validator.ValidateEvalConfig(evalCfg)
			if err == nil || !strings.Contains(err.Error(), "cases.defaults.collect_artifacts[0]") || !strings.Contains(err.Error(), "must be relative to the workspace root") {
				t.Errorf("ValidateEvalConfig(%q) error = %v, want workspace-root error", p, err)
			}
			caseCfg := &CaseConfig{ID: "c1", Input: Input{Prompt: "hi"}, CollectArtifacts: []string{p}}
			err = validator.ValidateCaseConfig(caseCfg)
			if err == nil || !strings.Contains(err.Error(), "collect_artifacts[0]") || !strings.Contains(err.Error(), "must be relative to the workspace root") {
				t.Errorf("ValidateCaseConfig(%q) error = %v, want workspace-root error", p, err)
			}
		}
	})

	t.Run("leading dot slash is accepted", func(t *testing.T) {
		t.Parallel()
		cfg := &CaseConfig{ID: "c1", Input: Input{Prompt: "hi"}, CollectArtifacts: []string{"./out/*.md", "./**"}}
		if err := validator.ValidateCaseConfig(cfg); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

// Before the workspace-root rule, the first alternative alone could match
// out/report.md. The grammar is strict on purpose: one ".." segment rejects
// the whole pattern.
func TestValidator_CollectArtifactsBraceParentSegment(t *testing.T) {
	t.Parallel()
	validator := NewValidator()
	const p = "{out,tmp/../out}/*.md"
	if ok, err := doublestar.Match(p, "out/report.md"); err != nil || !ok {
		t.Fatalf("doublestar.Match(%q, out/report.md) = %v, %v; want a match", p, ok, err)
	}
	cfg := &CaseConfig{ID: "c1", Input: Input{Prompt: "hi"}, CollectArtifacts: []string{p}}
	err := validator.ValidateCaseConfig(cfg)
	if err == nil || !strings.Contains(err.Error(), "collect_artifacts[0]") || !strings.Contains(err.Error(), "must be relative to the workspace root") {
		t.Fatalf("ValidateCaseConfig(%q) error = %v, want workspace-root error", p, err)
	}
	cfg.CollectArtifacts = []string{"{out,tmp}/*.md"}
	if err := validator.ValidateCaseConfig(cfg); err != nil {
		t.Fatalf("in-workspace brace alternatives should validate: %v", err)
	}
}

func TestValidator_Expect(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	evalCfg := &EvalConfig{
		SchemaVersion: "v1alpha1",
		Environment:   Environment{Type: "none"},
		Engine:        EngineConfig{Name: "claude_code"},
		Cases: CasesConfig{
			Files: []string{"evals/cases/a.yaml"},
			Defaults: CaseDefaults{
				Expect: Expect{
					MustContain:  []string{" "},
					FileContains: []FileContainsCheck{{Content: "ready"}},
				},
			},
		},
	}
	err := validator.ValidateEvalConfig(evalCfg)
	if err == nil ||
		!strings.Contains(err.Error(), "cases.defaults.expect.must_contain[0] must not be empty") ||
		!strings.Contains(err.Error(), "cases.defaults.expect.file_contains[0].path is required") {
		t.Fatalf("expected default expect validation errors, got %v", err)
	}

	caseCfg := &CaseConfig{
		Input: Input{Prompt: "hi"},
		Expect: Expect{
			FilesExist:   []string{""},
			FileContains: []FileContainsCheck{{Path: "result.json"}},
		},
	}
	err = validator.ValidateCaseConfig(caseCfg)
	if err == nil ||
		!strings.Contains(err.Error(), "expect.files_exist[0] must not be empty") ||
		!strings.Contains(err.Error(), "expect.file_contains[0].content is required") {
		t.Fatalf("expected case expect validation errors, got %v", err)
	}
}

//nolint:funlen // table-driven test
func TestValidator_PostCondition(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	tests := []struct {
		name    string
		cfg     *CaseConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid post_condition with must_contain_any",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", PostCondition: &PostCondition{
							MustContainAny: []string{"hi", "hello"},
						}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid post_condition with must_contain_all",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", PostCondition: &PostCondition{
							MustContainAll: []string{"greeting", "response"},
						}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid post_condition with must_not_contain",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", PostCondition: &PostCondition{
							MustNotContain: []string{"error"},
						}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid post_condition with on_fail=fail",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", PostCondition: &PostCondition{
							MustContainAny: []string{"ok"},
							OnFail:         "fail",
						}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid post_condition with on_fail=skip_remaining",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", PostCondition: &PostCondition{
							MustContainAny: []string{"ok"},
							OnFail:         "skip_remaining",
						}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "post_condition with invalid on_fail",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", PostCondition: &PostCondition{
							MustContainAny: []string{"ok"},
							OnFail:         "abort",
						}},
					},
				},
			},
			wantErr: true,
			errMsg:  "on_fail must be empty",
		},
		{
			name: "post_condition with no check fields",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", PostCondition: &PostCondition{
							OnFail: "fail",
						}},
					},
				},
			},
			wantErr: true,
			errMsg:  "must include at least one of must_contain_any, must_contain_all, or must_not_contain",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validator.ValidateCaseConfig(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr && err != nil && tt.errMsg != "" && !strings.Contains(err.Error(), tt.errMsg) {
				t.Errorf("error = %v, should contain %q", err, tt.errMsg)
			}
		})
	}
}

//nolint:funlen // table-driven test
func TestValidator_CaptureRules(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	tests := []struct {
		name    string
		cfg     *CaseConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid capture with pattern",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", Capture: []CaptureRule{
							{Variable: "session_id", Pattern: `id:\s*(?P<value>[a-f0-9]+)`},
						}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid capture with jsonpath",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", Capture: []CaptureRule{
							{Variable: "name", JSONPath: "$.result.name"},
						}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "capture with empty variable",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", Capture: []CaptureRule{
							{Variable: "", Pattern: `id:\s+(\w+)`},
						}},
					},
				},
			},
			wantErr: true,
			errMsg:  "variable is required",
		},
		{
			name: "capture with invalid variable name",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", Capture: []CaptureRule{
							{Variable: "123invalid", Pattern: `id:\s+(\w+)`},
						}},
					},
				},
			},
			wantErr: true,
			errMsg:  "must match pattern",
		},
		{
			name: "capture with no extractor",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", Capture: []CaptureRule{
							{Variable: "myvar"},
						}},
					},
				},
			},
			wantErr: true,
			errMsg:  "must specify exactly one extractor",
		},
		{
			name: "capture with both extractors",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", Capture: []CaptureRule{
							{Variable: "myvar", Pattern: `(\w+)`, JSONPath: "$.x"},
						}},
					},
				},
			},
			wantErr: true,
			errMsg:  "must specify exactly one extractor: pattern or jsonpath (both set)",
		},
		{
			name: "capture with invalid regex pattern",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello", Capture: []CaptureRule{
							{Variable: "myvar", Pattern: `[invalid`},
						}},
					},
				},
			},
			wantErr: true,
			errMsg:  "pattern is invalid regex",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validator.ValidateCaseConfig(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr && err != nil && tt.errMsg != "" && !strings.Contains(err.Error(), tt.errMsg) {
				t.Errorf("error = %v, should contain %q", err, tt.errMsg)
			}
		})
	}
}

//nolint:funlen // table-driven test
func TestValidator_PerTurnJudgeRules(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	tests := []struct {
		name    string
		cfg     *CaseConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid turn_response_contains",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
						{Role: "user", Content: "How are you?"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 1, ContainsAll: []string{"hello"}}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "turn_response_contains with turn < 1",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 0, ContainsAll: []string{"x"}}},
					},
				},
			},
			wantErr: true,
			errMsg:  "turn_response_contains.turn must be >= 1",
		},
		{
			name: "turn_response_contains exceeds total turns",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 5, ContainsAll: []string{"x"}}},
					},
				},
			},
			wantErr: true,
			errMsg:  "exceeds total turns",
		},
		{
			name: "turn_response_contains without contains_all or contains_any",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 1}},
					},
				},
			},
			wantErr: true,
			errMsg:  "must specify contains_all or contains_any",
		},
		{
			name: "turn_response_not_contains without not_contains",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{TurnResponseNotContains: &TurnResponseNotContainsRule{Turn: 1}},
					},
				},
			},
			wantErr: true,
			errMsg:  "turn_response_not_contains.not_contains is required",
		},
		{
			name: "tool_called_in_turn without name",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{ToolCalledInTurn: &ToolCalledInTurnRule{Turn: 1}},
					},
				},
			},
			wantErr: true,
			errMsg:  "tool_called_in_turn.name is required",
		},
		{
			name: "tool_not_called_in_turn without name",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{ToolNotCalledInTurn: &ToolNotCalledInTurnRule{Turn: 1}},
					},
				},
			},
			wantErr: true,
			errMsg:  "tool_not_called_in_turn.name is required",
		},
		{
			name: "tool_called_in_turn with turn < 1",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{ToolCalledInTurn: &ToolCalledInTurnRule{Turn: 0, Name: "write_file"}},
					},
				},
			},
			wantErr: true,
			errMsg:  "tool_called_in_turn.turn must be >= 1",
		},
		{
			name: "valid per-turn rules in failure list",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Turns: []Turn{
						{Role: "user", Content: "Hello"},
						{Role: "user", Content: "Bye"},
					},
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Failure: []Rule{
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 2, ContainsAny: []string{"error"}}},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "per-turn turn number has no upper bound when no turns are defined",
			cfg: &CaseConfig{
				ID: "test",
				Input: Input{
					Prompt: "Hello",
				},
				Judge: JudgeConfig{
					Type: "rule_based",
					Success: []Rule{
						{TurnResponseContains: &TurnResponseContainsRule{Turn: 1, ContainsAll: []string{"x"}}},
					},
				},
			},
			wantErr: false, // no turns defined means turnsTotal=0, skip upper-bound check
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validator.ValidateCaseConfig(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr && err != nil && tt.errMsg != "" && !strings.Contains(err.Error(), tt.errMsg) {
				t.Errorf("error = %v, should contain %q", err, tt.errMsg)
			}
		})
	}
}

// A case records turn results only when it runs through the multi-turn engine:
// scripted input.turns, or a case-level user_simulator. On a prompt-only case a
// per-turn failure rule can never match, so it would pass whatever the agent did.
//
//nolint:funlen // table-driven coverage of case shapes, judge placements and rule positions.
func TestValidator_PerTurnRulesRequireTurnResults(t *testing.T) {
	t.Parallel()
	const needsTurnResults = " requires input.turns or user_simulator.scenario"
	validator := NewValidator()
	simulatorModel := UserSimulatorModel{Provider: "simulation", Protocol: "openai", Model: "test"}
	scenario := &UserSimulatorScenario{Scenario: "ask one follow-up"}

	rules := []struct {
		name string
		rule Rule
	}{
		{"turn_response_contains", Rule{TurnResponseContains: &TurnResponseContainsRule{Turn: 1, ContainsAny: []string{"FORBIDDEN"}}}},
		{"turn_response_not_contains", Rule{TurnResponseNotContains: &TurnResponseNotContainsRule{Turn: 2, NotContains: []string{"done"}}}},
		{"tool_called_in_turn", Rule{ToolCalledInTurn: &ToolCalledInTurnRule{Turn: 1, Name: "delete_file"}}},
		{"tool_not_called_in_turn", Rule{ToolNotCalledInTurn: &ToolNotCalledInTurnRule{Turn: 2, Name: "write_file"}}},
	}
	positions := []struct {
		name  string
		judge func(Rule) JudgeConfig
	}{
		{"success", func(r Rule) JudgeConfig { return JudgeConfig{ID: "turns", Type: "rule_based", Success: []Rule{r}} }},
		{"failure", func(r Rule) JudgeConfig { return JudgeConfig{ID: "turns", Type: "rule_based", Failure: []Rule{r}} }},
	}
	shapes := []struct {
		name          string
		input         Input
		simulator     *UserSimulatorScenario
		evalSimulator bool
		wantErr       string
	}{
		{name: "prompt only", input: Input{Prompt: "start"}, wantErr: needsTurnResults},
		{name: "prompt with only the eval-level simulator model", input: Input{Prompt: "start"}, evalSimulator: true, wantErr: needsTurnResults},
		{name: "scripted turns", input: Input{Turns: []Turn{{Role: "user", Content: "start"}, {Role: "user", Content: "continue"}}}},
		{
			name:          "scripted turns with a simulated reply",
			input:         Input{Turns: []Turn{{Role: "user", Content: "start"}, {Role: "user", Respond: "agree"}}},
			simulator:     scenario,
			evalSimulator: true,
		},
		{name: "prompt with a user simulator", input: Input{Prompt: "start"}, simulator: scenario, evalSimulator: true},
	}
	placements := []struct {
		name  string
		apply func(eval *EvalConfig, c *CaseConfig, judge JudgeConfig)
	}{
		{"case judge", func(_ *EvalConfig, c *CaseConfig, judge JudgeConfig) { c.Judge = judge }},
		{"case judges", func(_ *EvalConfig, c *CaseConfig, judge JudgeConfig) { c.Judges = &[]JudgeConfig{judge} }},
		{"eval judge", func(eval *EvalConfig, _ *CaseConfig, judge JudgeConfig) { eval.Judge = judge }},
		{"eval judges", func(eval *EvalConfig, _ *CaseConfig, judge JudgeConfig) { eval.Judges = &[]JudgeConfig{judge} }},
	}

	for _, shape := range shapes {
		for _, placement := range placements {
			for _, position := range positions {
				for _, r := range rules {
					t.Run(shape.name+"/"+placement.name+"/"+position.name+"/"+r.name, func(t *testing.T) {
						t.Parallel()
						eval := &EvalConfig{}
						if shape.evalSimulator {
							eval.UserSimulator = simulatorModel
						}
						c := &CaseConfig{ID: "case", Input: shape.input, UserSimulator: shape.simulator}
						placement.apply(eval, c, position.judge(r.rule))

						err := validator.ValidateCasesWithEvalDefaults(eval, []*CaseConfig{c})
						assertRuleError(t, err, r.name, shape.wantErr)
					})
				}
			}
		}
	}
}

// assertRuleError expects an error that names the rule followed by wantErr, or
// no error when wantErr is empty.
func assertRuleError(t *testing.T, err error, rule, wantErr string) {
	t.Helper()
	if wantErr == "" {
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), rule+wantErr) {
		t.Fatalf("expected error containing %q, got %v", rule+wantErr, err)
	}
}

// The requirement applies to the judge that runs. A per-turn rule that the
// resolved judge never evaluates must not fail a prompt-only case.
func TestValidator_PerTurnRulesIgnoredByTheResolvedJudge(t *testing.T) {
	t.Parallel()
	validator := NewValidator()
	perTurn := []Rule{{ToolCalledInTurn: &ToolCalledInTurnRule{Turn: 1, Name: "delete_file"}}}
	plain := JudgeConfig{Type: "rule_based", Success: []Rule{{OutputContains: &OutputContainsRule{All: []string{"done"}}}}}

	tests := []struct {
		name      string
		evalJudge JudgeConfig
		caseJudge JudgeConfig
	}{
		{
			name:      "case judge without a type is ignored and the eval judge runs",
			evalJudge: plain,
			caseJudge: JudgeConfig{Failure: perTurn},
		},
		{
			name:      "case judge replaces an eval judge that has per-turn rules",
			evalJudge: JudgeConfig{Type: "rule_based", Failure: perTurn},
			caseJudge: plain,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			eval := &EvalConfig{Judge: tt.evalJudge}
			c := &CaseConfig{ID: "case", Input: Input{Prompt: "start"}, Judge: tt.caseJudge}
			if err := validator.ValidateCasesWithEvalDefaults(eval, []*CaseConfig{c}); err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
		})
	}
}

//nolint:funlen // table-driven coverage for blank input and mutual-exclusion semantics.
func TestValidator_RejectsWhitespaceOnlyInput(t *testing.T) {
	t.Parallel()
	validator := NewValidator()

	tests := []struct {
		name      string
		input     Input
		simulator *UserSimulatorScenario
		wantErr   string
	}{
		{
			name:    "space-only prompt is rejected",
			input:   Input{Prompt: " "},
			wantErr: "input.prompt or input.turns is required",
		},
		{
			name:    "tab and newline prompt is rejected",
			input:   Input{Prompt: "\t\n"},
			wantErr: "input.prompt or input.turns is required",
		},
		{
			name:    "valid prompt keeps surrounding whitespace",
			input:   Input{Prompt: "  real task\n"},
			wantErr: "",
		},
		{
			name: "blank prompt with valid turns remains mutually exclusive",
			input: Input{
				Prompt: " ",
				Turns:  []Turn{{Role: "user", Content: "valid turn"}},
			},
			wantErr: "input.prompt and input.turns are mutually exclusive",
		},
		{
			name:    "space-only turn content is rejected",
			input:   Input{Turns: []Turn{{Role: "user", Content: " "}}},
			wantErr: "input.turns[0].content is required unless respond is set",
		},
		{
			name:    "tab and newline turn content is rejected",
			input:   Input{Turns: []Turn{{Role: "user", Content: "\t\n"}}},
			wantErr: "input.turns[0].content is required unless respond is set",
		},
		{
			name:    "valid turn content keeps surrounding whitespace",
			input:   Input{Turns: []Turn{{Role: "user", Content: "  real turn\n"}}},
			wantErr: "",
		},
		{
			name: "blank content with respond remains mutually exclusive",
			input: Input{
				Turns: []Turn{{Role: "user", Content: " ", Respond: "generated"}},
			},
			simulator: &UserSimulatorScenario{Scenario: "test"},
			wantErr:   "input.turns[0].content and respond are mutually exclusive",
		},
		{
			name: "empty content with respond is allowed",
			input: Input{
				Turns: []Turn{{Role: "user", Respond: "generated"}},
			},
			simulator: &UserSimulatorScenario{Scenario: "test"},
			wantErr:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validator.ValidateCaseConfig(&CaseConfig{ID: "test-case", Input: tt.input, UserSimulator: tt.simulator})
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestValidatorReservedVariant(t *testing.T) {
	for _, value := range []string{"", "with_skill", "without_skill", "v1.0"} {
		t.Run(value, func(t *testing.T) {
			cfg := &EvalConfig{SchemaVersion: "v1alpha1", Environment: Environment{Type: "none", Env: map[string]string{"SKILL_UP_VARIANT": value}}, Engine: EngineConfig{Name: "qodercli"}, Cases: CasesConfig{Files: []string{"case.yaml"}}}
			err := NewValidator().ValidateEvalConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), "environment.env.SKILL_UP_VARIANT is reserved") {
				t.Fatalf("expected reserved-name error, got %v", err)
			}
		})
	}
}

func TestValidateRetryOn(t *testing.T) {
	t.Parallel()

	base := func() *EvalConfig {
		return &EvalConfig{
			SchemaVersion: "v1alpha1",
			Environment:   Environment{Type: "none"},
			Engine:        EngineConfig{Name: "claude_code"},
			Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
		}
	}
	for _, tc := range []struct {
		name    string
		edit    func(*EvalConfig)
		wantErr string
	}{
		{name: "defaults", edit: func(*EvalConfig) {}},
		{name: "known retry reasons in any case", edit: func(c *EvalConfig) {
			c.Cases.RetryPolicy = RetryPolicy{MaxRetries: 1, RetryOn: []string{"timeout", "ERROR"}}
		}},
		{name: "misspelled retry reason", edit: func(c *EvalConfig) {
			c.Cases.RetryPolicy = RetryPolicy{MaxRetries: 1, RetryOn: []string{"timeout", "timeouts"}}
		}, wantErr: `cases.retry_policy.retry_on[1] "timeouts" must be one of: timeout, error`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := base()
			tc.edit(cfg)
			err := NewValidator().ValidateEvalConfig(cfg)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateEvalConfig() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateEvalConfig() error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateCasesParallelism(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		parallelism int
		wantErr     bool
	}{{0, false}, {1, false}, {256, false}, {257, true}, {-3, true}} {
		err := ValidateCasesParallelism(tc.parallelism)
		if (err != nil) != tc.wantErr {
			t.Errorf("ValidateCasesParallelism(%d) error = %v, wantErr %t", tc.parallelism, err, tc.wantErr)
		}
	}
	// validate checks the file value through ValidateAll.
	result := &EvalResult{Eval: &EvalConfig{
		SchemaVersion: "v1alpha1",
		Environment:   Environment{Type: "none"},
		Engine:        EngineConfig{Name: "claude_code"},
		Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}, Parallelism: 5000},
	}}
	if err := NewValidator().ValidateAll(result); err == nil || !strings.Contains(err.Error(), "cases.parallelism must be between 1 and 256, got 5000") {
		t.Fatalf("ValidateAll() error = %v, want a parallelism error", err)
	}
}

func TestValidateEvalConfig_SchemaVersion(t *testing.T) {
	const deprecateMsg = "schema_version 'v1alpha1' is deprecated; migrate to 'v1'"

	tests := []struct {
		name     string
		version  string
		wantErr  string
		wantWarn bool
	}{
		{name: "v1 current", version: SchemaVersionV1},
		{name: "v1alpha1 deprecated compat", version: SchemaVersionV1Alpha1, wantWarn: true},
		{name: "missing", version: "", wantErr: "schema_version is required"},
		{name: "unsupported", version: "v2", wantErr: "schema_version must be 'v1' (or deprecated 'v1alpha1'), got 'v2'"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &EvalConfig{
				SchemaVersion: tt.version,
				Environment:   Environment{Type: "none"},
				Engine:        EngineConfig{Name: "claude_code"},
				Cases:         CasesConfig{Files: []string{"evals/cases/test.yaml"}},
			}
			var logs bytes.Buffer
			restore := logging.SetOutputForTest(&logs)
			t.Cleanup(restore)

			err := NewValidator().ValidateEvalConfig(cfg)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ValidateEvalConfig() error = %v, want substring %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("ValidateEvalConfig() unexpected error = %v", err)
			}

			gotWarn := strings.Contains(logs.String(), deprecateMsg)
			if gotWarn != tt.wantWarn {
				t.Fatalf("deprecation warning present = %t, want %t; logs: %s", gotWarn, tt.wantWarn, logs.String())
			}
		})
	}
}

func TestValidateCaseConfig_ContextHostPaths(t *testing.T) {
	tests := []struct {
		name    string
		ctx     Context
		wantErr string
	}{
		{
			name: "valid relative repo_fixture and apply_diff",
			ctx: Context{
				RepoFixture: "evals/fixtures/workspace",
				Git:         &GitContext{ApplyDiff: "evals/fixtures/fix.patch"},
			},
		},
		{
			name:    "repo_fixture parent traversal",
			ctx:     Context{RepoFixture: "../../.ssh"},
			wantErr: "context.repo_fixture",
		},
		{
			name:    "repo_fixture absolute path",
			ctx:     Context{RepoFixture: "/etc/passwd"},
			wantErr: "context.repo_fixture",
		},
		{
			name:    "repo_fixture windows drive path",
			ctx:     Context{RepoFixture: `C:\Users\victim\.ssh`},
			wantErr: "context.repo_fixture",
		},
		{
			name:    "repo_fixture backslash traversal",
			ctx:     Context{RepoFixture: `..\outside`},
			wantErr: "context.repo_fixture",
		},
		{
			name:    "apply_diff parent traversal",
			ctx:     Context{Git: &GitContext{ApplyDiff: "../secret.patch"}},
			wantErr: "context.git.apply_diff",
		},
		{
			name:    "apply_diff absolute path",
			ctx:     Context{Git: &GitContext{ApplyDiff: "/tmp/secret.patch"}},
			wantErr: "context.git.apply_diff",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &CaseConfig{
				ID:      "case-1",
				Input:   Input{Prompt: "hello"},
				Context: tt.ctx,
			}
			err := NewValidator().ValidateCaseConfig(cfg)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateCaseConfig() unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ValidateCaseConfig() error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}
