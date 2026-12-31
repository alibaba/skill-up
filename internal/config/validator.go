package config

import (
	"fmt"
	"math"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/customengine"
	"github.com/alibaba/skill-up/internal/logging"
)

// Judge type constants.
const (
	judgeTypeRuleBased    = "rule_based"
	judgeTypeScript       = "script"
	judgeTypeAgentJudge   = "agent_judge"
	maxRetryPolicyRetries = 10
)

var caseIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Runtime type constants.
const (
	runtimeTypeNone        = "none"
	runtimeTypeOpenSandbox = "opensandbox"
	runtimeTypeDocker      = "docker"
)

// Custom engine transport constants.
const (
	customTransportLocal = "local"
	customTransportHTTP  = "http"
)

// IsBuiltinEngineName reports whether name matches a built-in agent. The set of names is
// defined once in internal/agentkind so the agent factory and config
// validator share a single source of truth (no more "keep in sync" lists).
func IsBuiltinEngineName(name string) bool {
	return agentkind.IsBuiltin(name)
}

// Validator checks eval and case documents against the eval schema (v1, with v1alpha1 compatibility).
type Validator struct{}

// NewValidator creates a new Validator.
func NewValidator() *Validator {
	return &Validator{}
}

func validateSchemaVersion(version string) []string {
	switch version {
	case "":
		return []string{"schema_version is required"}
	case SchemaVersionV1:
		return nil
	case SchemaVersionV1Alpha1:
		logging.Warnf("schema_version 'v1alpha1' is deprecated; migrate to 'v1'")
		return nil
	default:
		return []string{fmt.Sprintf("schema_version must be 'v1' (or deprecated 'v1alpha1'), got '%s'", version)}
	}
}

// ValidateEvalConfig validates an eval configuration.
func (v *Validator) ValidateEvalConfig(cfg *EvalConfig) error {
	var errs []string

	errs = append(errs, validateSchemaVersion(cfg.SchemaVersion)...)

	// environment.type is required
	if cfg.Environment.Type == "" {
		errs = append(errs, "environment.type is required (none, opensandbox, docker)")
	} else if !isValidRuntimeType(cfg.Environment.Type) {
		errs = append(errs, "environment.type must be one of: none, opensandbox, docker")
	}

	errs = append(errs, validateReservedEnvironment(cfg.Environment)...)
	errs = append(errs, validateHomeIsolation(cfg.Environment)...)

	// Docker-runtime fields that would otherwise silently pass `skill-up
	// validate` and only fail later when NewDockerRuntime constructs the
	// container — catch them at the preflight gate.
	if cfg.Environment.Type == runtimeTypeDocker {
		errs = append(errs, validateDockerEnvironment(cfg.Environment)...)
	}

	errs = append(errs, validateNetworkPolicy(cfg.Environment)...)

	// engine.name is required
	if cfg.Engine.Name == "" {
		errs = append(errs, "engine.name is required")
	}
	// engine.custom validation is deferred to ResolveCustomEngineConfig, which
	// runs after CLI overrides settle the final engine name.

	// engine.model.provider and engine.model.name are optional.
	// When omitted, the engine uses its local default model configuration.

	errs = append(errs, validateReportFormats(cfg.Report.Formats)...)

	// cases.files is required and must have at least one file
	if len(cfg.Cases.Files) == 0 {
		errs = append(errs, "cases.files must contain at least one case file")
	}
	errs = append(errs, validateCasesExecution(cfg.Cases)...)

	errs = append(errs, validateCollectArtifacts("cases.defaults.collect_artifacts", cfg.Cases.Defaults.CollectArtifacts)...)
	errs = append(errs, validateExpect("cases.defaults.expect", cfg.Cases.Defaults.Expect)...)
	errs = append(errs, validateSkillRefs("skills", cfg.Skills)...)
	errs = append(errs, validateEvalMCP(cfg.MCP)...)
	errs = append(errs, validateConfiguredJudges(judgeFields{single: cfg.Judge, singleSet: cfg.JudgeSet, members: cfg.Judges, membersSet: cfg.JudgesSet})...)
	if cfg.UserSimulator != (UserSimulatorModel{}) {
		if strings.TrimSpace(cfg.UserSimulator.Provider) == "" || strings.TrimSpace(cfg.UserSimulator.Model) == "" {
			errs = append(errs, "user_simulator.provider and user_simulator.model are required")
		}
		if !validUserSimulatorProtocol(cfg.UserSimulator.Protocol) {
			errs = append(errs, "user_simulator.protocol must be openai or anthropic")
		}
		if cfg.UserSimulator.TimeoutSeconds < 0 {
			errs = append(errs, "user_simulator.timeout_seconds must be non-negative")
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("validation errors:\n  - %s", strings.Join(errs, "\n  - "))
	}

	return nil
}

// ValidateCaseConfig validates a case configuration.
func (v *Validator) ValidateCaseConfig(cfg *CaseConfig) error {
	var errs []string

	// id is optional here because Loader auto-generates it from the filename
	// when it is not specified. Any non-empty effective ID must be safe to use
	// as a path component before the evaluator creates or removes output dirs.
	if cfg.ID != "" && !caseIDPattern.MatchString(cfg.ID) {
		errs = append(errs, "id must start with an ASCII letter or digit and contain only ASCII letters, digits, '_' or '-' with a maximum length of 64")
	}

	// input.prompt or input.turns is required, but not both. Presence for
	// mutual exclusion deliberately stays byte-based so a whitespace-only
	// prompt alongside turns cannot silently become a turns-only case.
	if strings.TrimSpace(cfg.Input.Prompt) == "" && len(cfg.Input.Turns) == 0 {
		errs = append(errs, "input.prompt or input.turns is required")
	}
	if cfg.Input.Prompt != "" && len(cfg.Input.Turns) > 0 {
		errs = append(errs, "input.prompt and input.turns are mutually exclusive")
	}
	if cfg.UserSimulator != nil && strings.TrimSpace(cfg.UserSimulator.Scenario) == "" {
		errs = append(errs, "user_simulator.scenario is required")
	}

	// if turns is specified, each turn must have role=user and content
	for i, turn := range cfg.Input.Turns {
		errs = append(errs, validateTurnFields(i, turn, cfg.UserSimulator)...)
		if turn.PostCondition != nil {
			errs = append(errs, validatePostCondition(i, turn.PostCondition)...)
		}
		for j, cr := range turn.Capture {
			errs = append(errs, validateCaptureRule(i, j, cr)...)
		}
	}

	// validate per-turn judge rules reference valid turn numbers
	turnsTotal := len(cfg.Input.Turns)
	errs = append(errs, validateConfiguredJudges(judgeFields{single: cfg.Judge, singleSet: cfg.JudgeSet, members: cfg.Judges, membersSet: cfg.JudgesSet})...)
	var allRules []Rule
	allRules = append(allRules, cfg.Judge.Success...)
	allRules = append(allRules, cfg.Judge.Failure...)
	errs = append(errs, validatePerTurnRules(allRules, turnsTotal)...)
	if cfg.Judges != nil {
		errs = append(errs, validateJudgeTurnRules(*cfg.Judges, turnsTotal)...)
	}

	errs = append(errs, validateCollectArtifacts("collect_artifacts", cfg.CollectArtifacts)...)
	errs = append(errs, validateExpect("expect", cfg.Expect)...)
	errs = append(errs, validateCaseContext(cfg.Context)...)

	errs = append(errs, validateCaseMCP(cfg.MCP)...)
	errs = append(errs, validateConstraintLimits(cfg.Constraints)...)

	if len(errs) > 0 {
		return fmt.Errorf("validation errors:\n  - %s", strings.Join(errs, "\n  - "))
	}

	return nil
}

func validateTurnFields(i int, turn Turn, scenario *UserSimulatorScenario) []string {
	var errs []string
	if turn.Role == "" {
		errs = append(errs, fmt.Sprintf("input.turns[%d].role is required", i))
	} else if turn.Role != "user" {
		errs = append(errs, fmt.Sprintf("input.turns[%d].role must be \"user\", got %q", i, turn.Role))
	}
	if strings.TrimSpace(turn.Content) == "" && turn.Respond == "" {
		errs = append(errs, fmt.Sprintf("input.turns[%d].content is required unless respond is set", i))
	}
	if turn.Content != "" && turn.Respond != "" {
		errs = append(errs, fmt.Sprintf("input.turns[%d].content and respond are mutually exclusive", i))
	}
	if turn.Respond != "" && scenario == nil {
		errs = append(errs, fmt.Sprintf("input.turns[%d].respond requires user_simulator.scenario", i))
	}
	if turn.TimeoutSeconds < 0 {
		errs = append(errs, fmt.Sprintf("input.turns[%d].timeout_seconds must be non-negative", i))
	}
	return errs
}

func validateExpect(prefix string, expect Expect) []string {
	var errs []string
	validateStrings := func(field string, values []string) {
		for i, value := range values {
			if strings.TrimSpace(value) == "" {
				errs = append(errs, fmt.Sprintf("%s.%s[%d] must not be empty", prefix, field, i))
			}
		}
	}

	validateStrings("must_contain", expect.MustContain)
	validateStrings("must_not_contain", expect.MustNotContain)
	validateStrings("files_exist", expect.FilesExist)
	validateStrings("files_not_exist", expect.FilesNotExist)

	if expect.GoldenFile != "" && strings.TrimSpace(expect.GoldenFile) == "" {
		errs = append(errs, prefix+".golden_file must not be empty")
	}

	for i, check := range expect.FileContains {
		if strings.TrimSpace(check.Path) == "" {
			errs = append(errs, fmt.Sprintf("%s.file_contains[%d].path is required", prefix, i))
		}
		if strings.TrimSpace(check.Content) == "" {
			errs = append(errs, fmt.Sprintf("%s.file_contains[%d].content is required", prefix, i))
		}
	}

	return errs
}

func validateCaseContext(ctx Context) []string {
	var errs []string
	if ctx.RepoFixture != "" {
		if msg := validateRelativeSkillPath("context.repo_fixture", ctx.RepoFixture); msg != "" {
			errs = append(errs, msg)
		}
	}
	if ctx.Git != nil && ctx.Git.ApplyDiff != "" {
		if msg := validateRelativeSkillPath("context.git.apply_diff", ctx.Git.ApplyDiff); msg != "" {
			errs = append(errs, msg)
		}
	}
	return errs
}

func validateRelativeSkillPath(field, p string) string {
	if strings.TrimSpace(p) == "" {
		return field + " must be a relative path within the skill directory"
	}
	normalized := strings.ReplaceAll(p, `\`, "/")
	if isAbsoluteCaseFilePath(p, normalized) {
		return fmt.Sprintf("%s %q must be a relative path within the skill directory", field, p)
	}
	if slices.Contains(strings.Split(normalized, "/"), "..") {
		return fmt.Sprintf("%s %q must stay within the skill directory", field, p)
	}
	return ""
}

// validateCasesExecution checks the retry policy of a suite.
func validateCasesExecution(cases CasesConfig) []string {
	var errs []string
	if cases.RetryPolicy.MaxRetries > maxRetryPolicyRetries {
		errs = append(errs, fmt.Sprintf("cases.retry_policy.max_retries must be <= %d", maxRetryPolicyRetries))
	}
	errs = append(errs, validateRetryOn(cases.RetryPolicy.RetryOn)...)
	return errs
}

// MaxCasesParallelism is the highest cases.parallelism and run --parallelism
// value.
const MaxCasesParallelism = 256

// ValidateCasesParallelism checks the parallelism a run will use. It is not
// part of ValidateEvalConfig because run --parallelism replaces the file
// value: run checks the effective value after its overrides, and validate
// checks the file value. 0 means unset; the loader fills in the default.
func ValidateCasesParallelism(parallelism int) error {
	if parallelism < 0 || parallelism > MaxCasesParallelism {
		return fmt.Errorf("cases.parallelism must be between 1 and %d, got %d", MaxCasesParallelism, parallelism)
	}
	return nil
}

// validateRetryOn rejects retry reasons the evaluator never produces. It
// matches reasons without case, so a misspelled entry ("timeouts") never
// matches anything.
func validateRetryOn(reasons []string) []string {
	var errs []string
	for i, reason := range reasons {
		if !strings.EqualFold(reason, "timeout") && !strings.EqualFold(reason, "error") {
			errs = append(errs, fmt.Sprintf("cases.retry_policy.retry_on[%d] %q must be one of: timeout, error", i, reason))
		}
	}
	return errs
}

// validateCaseMCP validates case-level MCP overrides. The MVP restricts
// case-level servers to mocked fixture variation: every server needs a name,
// must use mode: mocked, must be unique within the case, and must not declare
// real-server transport fields (transport: http, endpoint, command, args).
func validateCaseMCP(mcpCfg MCPConfig) []string {
	var errs []string
	seen := make(map[string]struct{}, len(mcpCfg.Servers))
	for i, server := range mcpCfg.Servers {
		if server.Name == "" {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d].name is required", i))
			continue
		}
		if _, dup := seen[server.Name]; dup {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d].name %q is duplicated", i, server.Name))
			continue
		}
		seen[server.Name] = struct{}{}

		if server.Mode != mcpModeMocked {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d] (%q) must use mode: mocked at case level", i, server.Name))
		}
		if server.Mode == mcpModeMocked && server.Name != builtinFilesystemMCPServer && strings.TrimSpace(server.ConfigRef) == "" {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d] (%q) mocked mode requires config_ref", i, server.Name))
		}
		if server.Transport != "" && server.Transport != "stdio" {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d] (%q) mocked mode only supports stdio transport", i, server.Name))
		}
		if server.Endpoint != "" {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d] (%q) mocked mode does not support endpoint", i, server.Name))
		}
		if server.Command != "" || len(server.Args) > 0 {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d] (%q) mocked mode does not support command/args", i, server.Name))
		}
	}
	return errs
}

// validateEvalMCP checks the eval-level server list. Servers are installed
// and merged with case overrides by name: without a case override, duplicate
// entries reach the agent adapter, and with one, the merge rejects them and
// blank names. The mode check matches the one MCP provisioning applies when a
// run starts.
func validateEvalMCP(mcpCfg MCPConfig) []string {
	var errs []string
	seen := make(map[string]struct{}, len(mcpCfg.Servers))
	for i, server := range mcpCfg.Servers {
		if strings.TrimSpace(server.Name) == "" {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d].name is required", i))
		} else if _, dup := seen[server.Name]; dup {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d].name %q is duplicated", i, server.Name))
		} else {
			seen[server.Name] = struct{}{}
		}
		if server.Mode != mcpModeMocked && server.Mode != mcpModeReal {
			errs = append(errs, fmt.Sprintf("mcp.servers[%d].mode must be one of: mocked, real", i))
		}
	}
	return errs
}

// validateJudgeTypeAndLocalFields validates judge fields that do not depend on inheritance.
func validateJudgeTypeAndLocalFields(judge JudgeConfig) []string {
	var errs []string

	if judge.Type != "" && !isValidJudgeType(judge.Type) {
		errs = append(errs, "judge.type must be one of: rule_based, script, agent_judge")
	}
	if len(judge.Skills) > 0 && judge.Type != judgeTypeAgentJudge {
		errs = append(errs, "judge.skills is only supported when judge.type is agent_judge")
	}
	errs = append(errs, validateSkillRefs("judge.skills", judge.Skills)...)
	errs = append(errs, validateJudgeEngine(judge)...)
	if judge.Output != nil {
		if judge.Type != "" && judge.Type != judgeTypeAgentJudge {
			errs = append(errs, "judge.output is only supported when judge.type is agent_judge")
		}
		if mode := judge.Output.Mode; mode != "" && mode != "file" && mode != "final_message" {
			errs = append(errs, "judge.output.mode must be one of: final_message, file")
		}
	}

	errs = append(errs, validatePassThreshold(judge.PassThreshold)...)
	errs = append(errs, validateJudgeMetrics("judge.metrics", judge.Metrics)...)
	errs = append(errs, validateJudgeContext(judge.Context)...)

	if judge.TimeoutSeconds != nil && *judge.TimeoutSeconds < 0 {
		errs = append(errs, "judge.timeout_seconds must be non-negative")
	}
	errs = append(errs, validateOutputMatchesRules("judge.success", judge.Success)...)
	errs = append(errs, validateOutputMatchesRules("judge.failure", judge.Failure)...)
	errs = append(errs, validateRecognizableRules("judge.success", judge.Success)...)
	errs = append(errs, validateRecognizableRules("judge.failure", judge.Failure)...)
	// Only the rule_based judge evaluates these rules; other judge types
	// ignore them, so their matcher count does not matter.
	if judge.Type == judgeTypeRuleBased {
		errs = append(errs, validateSingleMatcherRules("judge.success", judge.Success)...)
		errs = append(errs, validateSingleMatcherRules("judge.failure", judge.Failure)...)
	}
	errs = append(errs, validateNonVacuousRules("judge.success", judge.Success)...)
	errs = append(errs, validateNonVacuousRules("judge.failure", judge.Failure)...)

	return errs
}

func validateJudgeEngine(judge JudgeConfig) []string {
	if judge.Engine == nil {
		return nil
	}
	var errs []string
	if judge.Type != judgeTypeAgentJudge {
		errs = append(errs, "judge.engine is only supported when judge.type is agent_judge")
	}
	if judge.Model != "" {
		errs = append(errs, "judge.model and judge.engine are mutually exclusive")
	}
	engine := *judge.Engine
	engine.Custom = customengine.CloneConfig(engine.Custom)
	resolved := EvalConfig{Engine: engine}
	if err := ResolveCustomEngineConfig(&resolved); err != nil {
		errs = append(errs, "judge.engine: "+err.Error())
	}
	if strings.TrimSpace(resolved.Engine.Name) == "" {
		errs = append(errs, "judge.engine.name is required")
	}
	if strings.TrimSpace(resolved.Engine.Model.Provider) == "" || strings.TrimSpace(resolved.Engine.Model.Name) == "" {
		errs = append(errs, "judge.engine.model.provider and judge.engine.model.name are required")
	}
	return errs
}

// validateRecognizableRules rejects assertions that set none of the supported
// matcher fields. Case files are parsed with non-strict YAML unmarshalling, so
// an unknown matcher key (for example the frequently assumed but unsupported
// output_not_contains) is silently dropped and the rule decodes to all zero
// values. Such an empty rule passes validation and then misbehaves at runtime:
// in success position it fails late with "unknown_rule", and in failure
// position it no-ops, letting the case pass with zero assertions evaluated.
func validateRecognizableRules(field string, rules []Rule) []string {
	var errs []string
	for i, rule := range rules {
		if ruleHasRecognizableField(rule) {
			continue
		}
		errs = append(errs, fmt.Sprintf(
			"%s[%d]: assertion has no recognizable matcher field; supported matchers: output_contains, output_matches, exit_code, tool_called, files_exist, files_not_exist, turn_response_contains, turn_response_not_contains, tool_called_in_turn, tool_not_called_in_turn. Unknown matcher keys are silently dropped during YAML parsing, so this is likely a typo (there is no output_not_contains matcher; use output_contains.not for negation)",
			field, i))
	}
	return errs
}

// validateSingleMatcherRules rejects a rule that sets more than one matcher.
// The rule_based judge evaluates exactly one matcher per rule and ignores the
// rest, so an item holding output_contains, exit_code and files_exist checks
// only the output and can pass with a failed exit and a missing file.
func validateSingleMatcherRules(field string, rules []Rule) []string {
	var errs []string
	for i, rule := range rules {
		if matchers := ruleMatcherNames(rule); len(matchers) > 1 {
			errs = append(errs, fmt.Sprintf(
				"%s[%d]: assertion sets more than one matcher (%s); use one matcher per rule item",
				field, i, strings.Join(matchers, ", ")))
		}
	}
	return errs
}

// ruleMatcherNames lists the matcher fields a rule sets, in the order the
// runtime dispatcher checks them.
func ruleMatcherNames(rule Rule) []string {
	var names []string
	for _, matcher := range []struct {
		name string
		set  bool
	}{
		{"output_contains", rule.OutputContains != nil},
		{"output_matches", rule.OutputMatches != nil},
		{"exit_code", rule.ExitCode != nil},
		{"tool_called", rule.ToolCalled != nil},
		{"files_exist", len(rule.FilesExist) > 0},
		{"files_not_exist", len(rule.FilesNotExist) > 0},
		{"turn_response_contains", rule.TurnResponseContains != nil},
		{"turn_response_not_contains", rule.TurnResponseNotContains != nil},
		{"tool_called_in_turn", rule.ToolCalledInTurn != nil},
		{"tool_not_called_in_turn", rule.ToolNotCalledInTurn != nil},
	} {
		if matcher.set {
			names = append(names, matcher.name)
		}
	}
	return names
}

// ruleHasRecognizableField reports whether the rule sets at least one matcher
// field that the runtime dispatcher in internal/judge can evaluate. The empty
// collections (for example files_exist: []) mirror the runtime dispatch, which
// treats them the same as absent fields.
func ruleHasRecognizableField(rule Rule) bool {
	return len(ruleMatcherNames(rule)) > 0
}

// validateNonVacuousRules rejects matchers that are present but hold no values
// to match. The runtime evaluates an empty matcher as "nothing to check" and
// reports the assertion as passed, so a half-filled rule such as
//
//	success:
//	  - output_contains:
//	      all: []
//
// turns into a silent pass with zero checks (see #294 for the same class of
// bug with unknown matcher names). validateRecognizableRules only catches rules
// that name no matcher at all.
//
// The same reasoning covers an empty entry (""), which is a substring of every
// response and, as a regular expression, matches every response: it would
// preserve the false-positive pass without checking the output. Whitespace is
// left alone — ["\n"] or ["  "] checks the output for real, and the runtime
// compares the value as written.
func validateNonVacuousRules(field string, rules []Rule) []string {
	var errs []string
	for i, rule := range rules {
		prefix := fmt.Sprintf("%s[%d]", field, i)
		if oc := rule.OutputContains; oc != nil {
			if len(oc.All)+len(oc.Any)+len(oc.Not) == 0 {
				errs = append(errs, prefix+".output_contains must include at least one of all, any, or not")
			}
			errs = append(errs, validateNonBlankMatcherValues(prefix+".output_contains.all", oc.All)...)
			errs = append(errs, validateNonBlankMatcherValues(prefix+".output_contains.any", oc.Any)...)
			errs = append(errs, validateNonBlankMatcherValues(prefix+".output_contains.not", oc.Not)...)
		}
		if om := rule.OutputMatches; om != nil {
			if len(om.All)+len(om.Any)+len(om.Not) == 0 {
				errs = append(errs, prefix+".output_matches must include at least one of all, any, or not")
			}
			errs = append(errs, validateNonBlankMatcherValues(prefix+".output_matches.all", om.All)...)
			errs = append(errs, validateNonBlankMatcherValues(prefix+".output_matches.any", om.Any)...)
			errs = append(errs, validateNonBlankMatcherValues(prefix+".output_matches.not", om.Not)...)
		}
		if trc := rule.TurnResponseContains; trc != nil {
			if len(trc.ContainsAll)+len(trc.ContainsAny) == 0 {
				errs = append(errs, prefix+".turn_response_contains must include at least one of contains_all or contains_any")
			}
			errs = append(errs, validateNonBlankMatcherValues(prefix+".turn_response_contains.contains_all", trc.ContainsAll)...)
			errs = append(errs, validateNonBlankMatcherValues(prefix+".turn_response_contains.contains_any", trc.ContainsAny)...)
		}
		if trn := rule.TurnResponseNotContains; trn != nil {
			if len(trn.NotContains) == 0 {
				errs = append(errs, prefix+".turn_response_not_contains.not_contains must not be empty")
			}
			errs = append(errs, validateNonBlankMatcherValues(prefix+".turn_response_not_contains.not_contains", trn.NotContains)...)
		}
	}
	return errs
}

// validateNonBlankMatcherValues rejects the empty entry in a matcher list. An
// empty literal is a substring of every response and an empty regular
// expression matches every response, so it would keep the vacuous pass this
// validation exists to remove. Whitespace is a matcher like any other: the
// runtime passes it to strings.Contains or regexp.MatchString untrimmed, so
// ["\n"] can assert a single-line output and ["  "] can reject a double space.
func validateNonBlankMatcherValues(field string, values []string) []string {
	var errs []string
	for i, value := range values {
		if value == "" {
			errs = append(errs, fmt.Sprintf("%s[%d] must not be empty", field, i))
		}
	}
	return errs
}

func validateOutputMatchesRules(field string, rules []Rule) []string {
	var errs []string
	for i, rule := range rules {
		if rule.OutputMatches == nil {
			continue
		}
		prefix := fmt.Sprintf("%s[%d].output_matches", field, i)
		errs = append(errs, validateRegexList(prefix+".all", rule.OutputMatches.All)...)
		errs = append(errs, validateRegexList(prefix+".any", rule.OutputMatches.Any)...)
		errs = append(errs, validateRegexList(prefix+".not", rule.OutputMatches.Not)...)
	}
	return errs
}

func validateRegexList(field string, patterns []string) []string {
	var errs []string
	for i, pattern := range patterns {
		if _, err := regexp.Compile(pattern); err != nil {
			errs = append(errs, fmt.Sprintf("%s[%d] is invalid regex %q: %v", field, i, pattern, err))
		}
	}
	return errs
}

func validateJudgeTypeAndRequiredFields(judge JudgeConfig) []string {
	errs := validateJudgeTypeAndLocalFields(judge)
	if judge.Type == judgeTypeScript && judge.ScriptPath == "" {
		errs = append(errs, "judge.script_path is required when judge.type is script")
	}
	if judge.Type == judgeTypeAgentJudge && judge.Model == "" && judge.Engine == nil {
		errs = append(errs, "judge.model is required when judge.type is agent_judge")
	}
	if judge.Type == judgeTypeAgentJudge && len(judge.Criteria) == 0 {
		errs = append(errs, "judge.criteria is required when judge.type is agent_judge")
	}
	return errs
}

func validateSkillRefs(field string, refs []SkillRef) []string {
	var errs []string
	for i, ref := range refs {
		if strings.TrimSpace(ref.Source) == "" {
			errs = append(errs, fmt.Sprintf("%s[%d].source is required", field, i))
		}
		if strings.TrimSpace(ref.Path) == "" {
			errs = append(errs, fmt.Sprintf("%s[%d].path is required", field, i))
		}
		errs = append(errs, validateSkillPatterns(fmt.Sprintf("%s[%d].include", field, i), ref.Include)...)
		errs = append(errs, validateSkillPatterns(fmt.Sprintf("%s[%d].exclude", field, i), ref.Exclude)...)
	}
	return errs
}

func validateSkillPatterns(field string, patterns []string) []string {
	var errs []string
	for i, pattern := range patterns {
		if strings.TrimSpace(pattern) == "" {
			errs = append(errs, fmt.Sprintf("%s[%d] must not be empty", field, i))
			continue
		}
		if path.IsAbs(pattern) {
			errs = append(errs, fmt.Sprintf("%s[%d] must be relative to the skill path", field, i))
			continue
		}
		if strings.Contains(pattern, `\`) {
			errs = append(errs, fmt.Sprintf("%s[%d] must use '/' as the path separator", field, i))
			continue
		}
		if slices.Contains(strings.Split(pattern, "/"), "..") {
			errs = append(errs, fmt.Sprintf("%s[%d] must not contain a parent-directory segment", field, i))
		}
		if !doublestar.ValidatePattern(pattern) {
			errs = append(errs, fmt.Sprintf("%s[%d] is not a valid glob pattern: %q", field, i, pattern))
		}
	}
	return errs
}

// validateReportFormats rejects report.formats values that both the runner and
// the offline report command would otherwise ignore. An unknown value used to
// pass validation and then produce no report at all, so a typo looked like a
// successful run.
func validateReportFormats(formats []string) []string {
	var errs []string
	for i, format := range formats {
		if strings.TrimSpace(format) == "" {
			errs = append(errs, fmt.Sprintf("report.formats[%d] must not be empty", i))
			continue
		}
		switch format {
		case "json", "junit", "html":
		default:
			errs = append(errs, fmt.Sprintf("report.formats[%d] must be one of json, junit, html (got %q)", i, format))
		}
	}
	return errs
}

// validateCollectArtifacts checks that every collect_artifacts entry is a
// non-empty, valid doublestar glob relative to the workspace root. field is the
// YAML path used in error messages (e.g. "cases.defaults.collect_artifacts").
func validateCollectArtifacts(field string, patterns []string) []string {
	var errs []string
	for i, p := range patterns {
		if strings.TrimSpace(p) == "" {
			errs = append(errs, fmt.Sprintf("%s[%d] must not be empty", field, i))
			continue
		}
		// Patterns match workspace-relative file paths, which never start with
		// "/" or contain "..". The check is literal: a slash-delimited ".." segment
		// rejects the pattern even when another brace alternative could match.
		if !customengine.WorkspaceRelPathSafe(strings.TrimSpace(p)) {
			errs = append(errs, fmt.Sprintf("%s[%d] %q must be relative to the workspace root (no leading / or ..)", field, i, p))
			continue
		}
		if !doublestar.ValidatePattern(p) {
			errs = append(errs, fmt.Sprintf("%s[%d] is not a valid glob pattern: %q", field, i, p))
		}
	}
	return errs
}

// validateConstraintLimits rejects negative per-case limits, which would
// otherwise fall back to the defaults silently. Only cases.defaults accepts a
// negative timeout, as the opt-out from the case deadline.
func validateConstraintLimits(c Constraints) []string {
	var errs []string
	if c.MaxTurns < 0 {
		errs = append(errs, "constraints.max_turns must be non-negative; 0 uses cases.defaults.max_turns")
	}
	if c.TimeoutSeconds < 0 {
		errs = append(errs, "constraints.timeout_seconds must be non-negative; 0 uses cases.defaults.timeout_seconds, and cases.defaults.timeout_seconds: -1 disables the deadline")
	}
	return errs
}

func validatePassThreshold(threshold *float64) []string {
	if threshold == nil {
		return nil
	}
	if math.IsNaN(*threshold) || *threshold < 0.0 || *threshold > 1.0 {
		return []string{"judge.pass_threshold must be between 0.0 and 1.0"}
	}
	return nil
}

func validateJudgeContext(ctx *JudgeContextConfig) []string {
	if ctx == nil {
		return nil
	}

	var errs []string
	if ctx.Profile != "" && ctx.Profile != "minimal" && ctx.Profile != "standard" {
		errs = append(errs, "judge.context.profile must be one of: minimal, standard")
	}
	errs = append(errs, validateJudgeContextModes(ctx)...)
	errs = append(errs, validateJudgeContextLimits(ctx.Limits)...)
	for i, attachment := range ctx.Attachments {
		if strings.TrimSpace(attachment.Path) == "" {
			errs = append(errs, fmt.Sprintf("judge.context.attachments[%d].path must not be empty", i))
		}
	}
	return errs
}

func validateJudgeContextModes(ctx *JudgeContextConfig) []string {
	var errs []string
	for field, mode := range map[string]string{
		"final_message":  ctx.FinalMessage,
		"transcript":     ctx.Transcript,
		"workspace_diff": ctx.WorkspaceDiff,
	} {
		if mode != "" && !isValidJudgeContextMode(mode) {
			errs = append(errs, fmt.Sprintf("judge.context.%s must be one of: include, omit, truncate, file_ref", field))
		}
	}
	if ctx.GeneratedFiles != "" && ctx.GeneratedFiles != "omit" && ctx.GeneratedFiles != "index" && ctx.GeneratedFiles != "include" {
		errs = append(errs, "judge.context.generated_files must be one of: omit, index, include")
	}
	return errs
}

func validateJudgeContextLimits(limits *JudgeContextLimits) []string {
	if limits == nil {
		return nil
	}
	var errs []string
	if limits.MaxBytes < 0 {
		errs = append(errs, "judge.context.limits.max_bytes must be non-negative")
	}
	if limits.TranscriptMaxTurns < 0 {
		errs = append(errs, "judge.context.limits.transcript_max_turns must be non-negative")
	}
	if limits.WorkspaceDiffMaxLines < 0 {
		errs = append(errs, "judge.context.limits.workspace_diff_max_lines must be non-negative")
	}
	return errs
}

func isValidJudgeContextMode(mode string) bool {
	switch mode {
	case "include", "omit", "truncate", "file_ref":
		return true
	default:
		return false
	}
}

// ValidateAll validates an eval config and all its cases.
//
// NOTE: this does NOT validate the engine.custom block. That validation is
// deferred to ResolveCustomEngineConfig because the final engine name is only
// known after CLI overrides (e.g. --engine) settle, and a custom block must
// only be enforced for non-built-in engines. Callers MUST also invoke
// ResolveCustomEngineConfig after applying any CLI overrides; cli/run.go and
// cli/validate.go both do this.
func (v *Validator) ValidateAll(result *EvalResult) error {
	if err := v.ValidateEvalConfig(result.Eval); err != nil {
		return err
	}
	if err := ValidateCasesParallelism(result.Eval.Cases.Parallelism); err != nil {
		return err
	}
	return v.ValidateCasesWithEvalDefaults(result.Eval, result.Cases)
}

// ValidateCases validates a set of cases: it rejects duplicate effective IDs
// and duplicate source-file references within the set, then validates each case
// document.
//
// `skill-up run` calls this with only the cases left after include/exclude
// filters, so an invalid unselected case never blocks a filtered run;
// `skill-up validate` passes every case (via ValidateAll) for full-suite
// validation. Duplicate detection keys off each case's ID and loader-populated
// SourceFile, so it is correct for any subset, not only the full in-order suite.
func (v *Validator) ValidateCases(cases []*CaseConfig) error {
	if errs := duplicateCaseErrors(cases); len(errs) > 0 {
		return fmt.Errorf("validation errors:\n  - %s", strings.Join(errs, "\n  - "))
	}

	for _, c := range cases {
		if err := v.ValidateCaseConfig(c); err != nil {
			return fmt.Errorf("case %s: %w", c.ID, err)
		}
	}

	return nil
}

// ValidateCasesWithEvalDefaults validates already-loaded cases and effective
// judge settings after applying eval-level defaults. Unlike ValidateAll, it
// does not require eval.cases.files and is therefore suitable for filtered
// runs and Anthropic evals.json auto mode where cases are loaded directly.
func (v *Validator) ValidateCasesWithEvalDefaults(eval *EvalConfig, cases []*CaseConfig) error {
	if err := v.ValidateCases(cases); err != nil {
		return err
	}
	for _, c := range cases {
		if c.UserSimulator != nil && (eval.UserSimulator.Provider == "" || eval.UserSimulator.Model == "" || !validUserSimulatorProtocol(eval.UserSimulator.Protocol)) {
			return fmt.Errorf("case %s: user_simulator requires eval-level provider, protocol: openai or anthropic, and model", c.ID)
		}
		plan, err := ResolveJudgePlan(eval, c)
		if err != nil {
			return fmt.Errorf("case %s: %w", c.ID, err)
		}
		if plan.Multi {
			for i, member := range plan.Judges {
				if errs := validateJudgeTypeAndRequiredFields(member); len(errs) > 0 {
					return fmt.Errorf("case %s judges[%d]: %s", c.ID, i, strings.Join(errs, "; "))
				}
			}
			errs := append(validateJudgeTurnRules(plan.Judges, len(c.Input.Turns)), judgesTurnResultRuleErrors(c, plan.Judges)...)
			if len(errs) > 0 {
				return fmt.Errorf("case %s: validation errors:\n  - %s", c.ID, strings.Join(errs, "\n  - "))
			}
			warnUncheckedCase(eval, c, plan.Judges)
			continue
		}
		effectiveJudge := mergeJudgeConfigForValidation(eval.Judge, c.Judge)
		warnIgnoredCaseJudge(c)
		warnUncheckedCase(eval, c, plan.Judges)
		if errs := validateJudgeTypeAndRequiredFields(effectiveJudge); len(errs) > 0 {
			return fmt.Errorf("case %s: validation errors:\n  - %s", c.ID, strings.Join(errs, "\n  - "))
		}
		rules := append(append([]Rule(nil), effectiveJudge.Success...), effectiveJudge.Failure...)
		errs := append(validatePerTurnRules(rules, len(c.Input.Turns)), turnResultRuleErrors(c, effectiveJudge)...)
		if len(errs) > 0 {
			return fmt.Errorf("case %s: validation errors:\n  - %s", c.ID, strings.Join(errs, "\n  - "))
		}
	}
	return nil
}

func judgesTurnResultRuleErrors(c *CaseConfig, members []JudgeConfig) []string {
	var errs []string
	for i, member := range members {
		for _, detail := range turnResultRuleErrors(c, member) {
			errs = append(errs, fmt.Sprintf("judges[%d]: %s", i, detail))
		}
	}
	return errs
}

// turnResultRuleErrors reports the per-turn rules a rule_based judge would run
// on a case that records no turn results. Only the multi-turn engine records
// them, so on a prompt-only case a per-turn failure rule never matches and the
// case would pass whatever the agent did.
func turnResultRuleErrors(c *CaseConfig, j JudgeConfig) []string {
	if j.Type != judgeTypeRuleBased || len(c.Input.Turns) > 0 || c.UserSimulator != nil {
		return nil
	}
	var errs []string
	for _, rule := range append(append([]Rule(nil), j.Success...), j.Failure...) {
		var name string
		switch {
		case rule.TurnResponseContains != nil:
			name = "turn_response_contains"
		case rule.TurnResponseNotContains != nil:
			name = "turn_response_not_contains"
		case rule.ToolCalledInTurn != nil:
			name = "tool_called_in_turn"
		case rule.ToolNotCalledInTurn != nil:
			name = "tool_not_called_in_turn"
		default:
			continue
		}
		errs = append(errs, name+" requires input.turns or user_simulator.scenario; a case with only input.prompt records no turn results")
	}
	return errs
}

func warnIgnoredCaseJudge(c *CaseConfig) {
	if c.Judge.Type == "" && (c.judgeHasFields || !reflect.ValueOf(c.Judge).IsZero()) {
		logging.Warnf("case %s: judge.type is missing; case judge fields are ignored and the eval judge is used. Set judge.type to apply a case override", c.ID)
	}
}

// warnUncheckedCase reports a case that nothing grades. With no judge rule,
// expect check or turn post_condition, the case can pass without anything
// checking the agent's output, and the report reads like a case that passed
// its checks. Such a case is still a supported way to collect transcripts or
// usage.
func warnUncheckedCase(eval *EvalConfig, c *CaseConfig, judges []JudgeConfig) {
	if expectHasChecks(eval.Cases.Defaults.Expect) || expectHasChecks(c.Expect) || slices.ContainsFunc(judges, judgeHasChecks) {
		return
	}
	// Validation has already rejected a post_condition without a matcher.
	if slices.ContainsFunc(c.Input.Turns, func(turn Turn) bool { return turn.PostCondition != nil }) {
		return
	}
	logging.Warnf("case %s: no grading checks are configured (judge rules, expect checks or turn post_conditions); the case can pass without checking the agent's output", c.ID)
}

// judgeHasChecks reports whether a judge can produce an assertion. A script
// or agent judge always grades; a rule_based judge needs at least one rule.
func judgeHasChecks(judge JudgeConfig) bool {
	switch judge.Type {
	case "":
		return false
	case judgeTypeRuleBased:
		return len(judge.Success)+len(judge.Failure) > 0
	default:
		return true
	}
}

// expectHasChecks counts values, not keys: an empty list runs no check.
func expectHasChecks(expect Expect) bool {
	lists := len(expect.MustContain) + len(expect.MustNotContain) + len(expect.FilesExist) +
		len(expect.FilesNotExist) + len(expect.FileContains)
	return lists > 0 || expect.ExitCode != nil || expect.GoldenFile != ""
}

func validateJudgeTurnRules(members []JudgeConfig, turnsTotal int) []string {
	var errs []string
	for i, member := range members {
		rules := append(append([]Rule(nil), member.Success...), member.Failure...)
		for _, detail := range validatePerTurnRules(rules, turnsTotal) {
			errs = append(errs, fmt.Sprintf("judges[%d]: %s", i, detail))
		}
	}
	return errs
}

func validateJudgeList(members *[]JudgeConfig) []string {
	if members == nil {
		return nil
	}
	if len(*members) == 0 {
		return []string{"judges must contain at least one member"}
	}
	var errs []string
	seen := make(map[string]bool, len(*members))
	for i, member := range *members {
		if member.Type == "" {
			errs = append(errs, fmt.Sprintf("judges[%d].type is required", i))
		}
		if !judgeIDPattern.MatchString(member.ID) {
			errs = append(errs, fmt.Sprintf("judges[%d].id must be a safe lowercase identifier", i))
		}
		if seen[member.ID] {
			errs = append(errs, fmt.Sprintf("judges[%d].id %q is duplicated", i, member.ID))
		}
		seen[member.ID] = true
		for _, detail := range validateJudgeTypeAndRequiredFields(member) {
			errs = append(errs, fmt.Sprintf("judges[%d]: %s", i, detail))
		}
		for _, detail := range validateJudgeMetrics("metrics", member.Metrics) {
			errs = append(errs, fmt.Sprintf("judges[%d].%s", i, detail))
		}
	}
	return errs
}

// validateJudgeMetrics checks the planned named-metric registry. Ids are stable
// configuration identifiers, must be unique, and a configured threshold has to sit
// inside the declared [0,1] score range.
func validateJudgeMetrics(configPath string, metrics []MetricConfig) []string {
	if len(metrics) == 0 {
		return nil
	}
	var errs []string
	seen := make(map[string]bool, len(metrics))
	for i, metric := range metrics {
		if !judgeIDPattern.MatchString(metric.ID) {
			errs = append(errs, fmt.Sprintf("%s.metrics[%d].id must be a safe lowercase identifier", configPath, i))
		}
		if seen[metric.ID] {
			errs = append(errs, fmt.Sprintf("%s.metrics[%d].id %q is duplicated", configPath, i, metric.ID))
		}
		seen[metric.ID] = true
		// NaN slips through a bare range check because every comparison against it
		// is false, and a non-finite threshold would then make the quality
		// derivation report MET for any score.
		if metric.MinScore != nil && (math.IsNaN(*metric.MinScore) || math.IsInf(*metric.MinScore, 0) ||
			*metric.MinScore < 0.0 || *metric.MinScore > 1.0) {
			errs = append(errs, fmt.Sprintf("%s.metrics[%d].min_score must be between 0.0 and 1.0", configPath, i))
		}
	}
	return errs
}

type judgeFields struct {
	single     JudgeConfig
	singleSet  bool
	members    *[]JudgeConfig
	membersSet bool
}

func validateConfiguredJudges(fields judgeFields) []string {
	var errs []string
	errs = append(errs, validateJudgeTypeAndLocalFields(fields.single)...)
	if err := validateMetricRegistryType(fields.single); err != nil {
		errs = append(errs, err.Error())
	}
	errs = append(errs, validateJudgeList(fields.members)...)
	if (fields.membersSet || fields.members != nil) && (fields.singleSet || fields.single.Type != "") {
		errs = append(errs, "judge and judges cannot be configured together")
	}
	if fields.membersSet && fields.members == nil {
		errs = append(errs, "judges must contain at least one member")
	}
	return errs
}

func mergeJudgeConfigForValidation(global, caseLevel JudgeConfig) JudgeConfig {
	if caseLevel.Type == "" {
		return global
	}
	merged := caseLevel
	if merged.Type == judgeTypeAgentJudge && merged.Output == nil {
		merged.Output = global.Output
	}
	if merged.Model == "" && merged.Engine == nil {
		merged.Model = global.Model
		if merged.Type == judgeTypeAgentJudge {
			merged.Engine = global.Engine
		}
	}
	if merged.PassThreshold == nil {
		merged.PassThreshold = global.PassThreshold
	}
	if merged.TimeoutSeconds == nil {
		merged.TimeoutSeconds = global.TimeoutSeconds
	}
	return merged
}

// duplicateCaseErrors reports duplicate source-file references and duplicate
// effective case IDs within the given case set. skill-up writes reports and
// artifacts keyed by case ID and runs one case per cases.files entry, so a
// collision would silently overwrite results or double-run a case.
func duplicateCaseErrors(cases []*CaseConfig) []string {
	var errs []string
	errs = append(errs, duplicateCaseFileErrors(cases)...)
	errs = append(errs, duplicateCaseIDErrors(cases)...)
	return errs
}

// duplicateCaseFileErrors reports cases loaded from the same source file after
// path normalization (e.g. "cases/a.yaml" vs "./cases/a.yaml"). Cases with no
// SourceFile (e.g. loaded from an Anthropic evals.json rather than cases.files)
// are skipped. Each duplicate is reported once, in first-seen order.
func duplicateCaseFileErrors(cases []*CaseConfig) []string {
	counts := make(map[string]int, len(cases))
	for _, c := range cases {
		if c.SourceFile == "" {
			continue
		}
		counts[path.Clean(c.SourceFile)]++
	}
	var errs []string
	reported := make(map[string]bool)
	for _, c := range cases {
		if c.SourceFile == "" {
			continue
		}
		norm := path.Clean(c.SourceFile)
		if counts[norm] > 1 && !reported[norm] {
			errs = append(errs, fmt.Sprintf("cases.files lists %q %d times (after path normalization); each case file must appear once", norm, counts[norm]))
			reported[norm] = true
		}
	}
	return errs
}

// duplicateCaseIDErrors reports effective case IDs shared by more than one case,
// covering both explicit `id:` fields and filename-derived IDs. Each case's
// SourceFile (when known) names the offending file in the message.
func duplicateCaseIDErrors(cases []*CaseConfig) []string {
	idFiles := make(map[string][]string, len(cases))
	var order []string
	for _, c := range cases {
		src := c.SourceFile
		if src == "" {
			src = "<unknown source>"
		}
		if _, seen := idFiles[c.ID]; !seen {
			order = append(order, c.ID)
		}
		idFiles[c.ID] = append(idFiles[c.ID], src)
	}
	var errs []string
	for _, id := range order {
		if srcs := idFiles[id]; len(srcs) > 1 {
			errs = append(errs, fmt.Sprintf("duplicate case id %q used by %d case files: %s", id, len(srcs), strings.Join(srcs, ", ")))
		}
	}
	return errs
}

// validateEngine checks engine.custom against the Custom Engine contract.
// A non-built-in engine.name requires an engine.custom block; a built-in
// engine.name ignores engine.custom except for reserved built-in names.
func validateEngine(engine EngineConfig) []string {
	if engine.Name == "" {
		return nil
	}
	if agentkind.IsCopilot(engine.Name) && engine.Custom != nil {
		return []string{agentkind.CopilotCustomConflict}
	}
	if agentkind.IsAntigravity(engine.Name) && engine.Custom != nil {
		return []string{agentkind.AntigravityCustomConflict}
	}
	if agentkind.IsKiro(engine.Name) && engine.Custom != nil {
		return []string{agentkind.KiroCustomConflict}
	}
	if IsBuiltinEngineName(engine.Name) {
		return nil
	}
	if engine.Custom == nil {
		return []string{fmt.Sprintf("unsupported agent %q: missing engine.custom", engine.Name)}
	}
	return validateCustomEngine(engine.Custom)
}

func validateCustomEngine(custom *customengine.Config) []string {
	var errs []string

	// Both the local and http transports are implemented (JSON request/response
	// and multipart file upload). URL artifact download in the result is a
	// follow-up.
	switch custom.Transport {
	case "":
		errs = append(errs, "engine.custom.transport is required (local or http)")
	case customTransportLocal:
		if custom.Local == nil || custom.Local.Command == "" {
			errs = append(errs, "engine.custom.local.command is required when transport is local")
		}
	case customTransportHTTP:
		errs = append(errs, validateCustomHTTP(custom.HTTP)...)
	default:
		errs = append(errs, fmt.Sprintf("engine.custom.transport must be \"local\" or \"http\" (got %q)", custom.Transport))
	}

	if custom.ResponseFormat != "" &&
		custom.ResponseFormat != "session_result" && custom.ResponseFormat != "text" {
		errs = append(errs, fmt.Sprintf("engine.custom.response_format must be one of: session_result, text (got %q)", custom.ResponseFormat))
	}

	errs = append(errs, validateCustomConversationMode(custom)...)

	if custom.TimeoutSeconds < 0 {
		errs = append(errs, "engine.custom.timeout_seconds must be non-negative")
	}

	// kwargs are exposed to templates as ${kwargs.<key>}; a key that
	// collides with a built-in template variable (e.g. `model`, `case_id`)
	// would shadow or be shadowed by the built-in depending on overlay
	// order. Reject the collision so the user fixes the name explicitly.
	for k := range custom.Kwargs {
		if IsBuiltinTemplateVar(k) {
			errs = append(errs, fmt.Sprintf("engine.custom.kwargs key %q collides with a built-in template variable; rename it", k))
		}
	}

	return errs
}

func validateCustomConversationMode(custom *customengine.Config) []string {
	if custom.ConversationMode != "" &&
		custom.ConversationMode != customengine.ConversationModeBatch &&
		custom.ConversationMode != customengine.ConversationModeStateful {
		return []string{fmt.Sprintf("engine.custom.conversation_mode must be one of: batch, stateful (got %q)", custom.ConversationMode)}
	}
	if custom.ConversationMode == customengine.ConversationModeStateful && custom.ResponseFormat == "text" {
		return []string{"engine.custom.response_format must be session_result when conversation_mode is stateful"}
	}
	return nil
}

// validateCustomHTTP validates the engine.custom.http block: url is required,
// method must be POST, and each files[].path must be a workspace-relative path
// or glob.
func validateCustomHTTP(h *customengine.HTTPConfig) []string {
	if h == nil {
		return []string{"engine.custom.http.url is required when transport is http"}
	}
	var errs []string
	if h.URL == "" {
		errs = append(errs, "engine.custom.http.url is required when transport is http")
	}
	if h.Method != "" && !strings.EqualFold(h.Method, "POST") {
		errs = append(errs, fmt.Sprintf("engine.custom.http.method must be POST (got %q)", h.Method))
	}
	for i := range h.Files {
		if p := h.Files[i].Path; !customengine.WorkspaceRelPathSafe(p) {
			errs = append(errs, fmt.Sprintf(
				"engine.custom.http.files[%d].path %q must be a non-empty relative path inside the workspace (no leading / or ..)", i, p))
		}
	}
	return errs
}

func isValidRuntimeType(t string) bool {
	return t == runtimeTypeNone || t == runtimeTypeOpenSandbox || t == runtimeTypeDocker
}

func validateHomeIsolation(env Environment) []string {
	switch env.AgentHome {
	case "", "inherited":
	case "temporary":
		if env.Type != runtimeTypeNone {
			return []string{"environment.agent_home: temporary requires environment.type: none"}
		}
	default:
		return []string{fmt.Sprintf("environment.agent_home %q must be inherited or temporary", env.AgentHome)}
	}
	return nil
}

func validateReservedEnvironment(env Environment) []string {
	if _, exists := env.Env["SKILL_UP_VARIANT"]; exists {
		return []string{"environment.env.SKILL_UP_VARIANT is reserved for the framework"}
	}
	return nil
}

// validateDockerEnvironment collects preflight errors for fields the docker
// runtime would otherwise reject only at NewDockerRuntime construction time.
// Keep this in sync with the parallel checks in internal/runtime/docker.go
// — both layers enforce, but catching it here turns a runtime-error CI
// failure into a clean validate-step failure.
func validateDockerEnvironment(env Environment) []string {
	var errs []string

	// environment.image: required (opensandbox has its own image-or-
	// sandbox-template fallback, docker does not).
	if strings.TrimSpace(env.Image) == "" {
		errs = append(errs, "environment.image is required when environment.type is docker")
	}

	// environment.workspace_mount: optional, but when set must be
	// absolute — `docker create --workdir <relative>` is rejected, and
	// our Upload/Download paths treat relative values as joined under
	// the workspace which makes no sense if the workspace itself isn't
	// absolute.
	if mount := strings.TrimSpace(env.WorkspaceMount); mount != "" && !path.IsAbs(mount) {
		errs = append(errs, fmt.Sprintf("environment.workspace_mount must be absolute when environment.type is docker, got %q", mount))
	}

	return errs
}

func isValidJudgeType(t string) bool {
	return t == judgeTypeRuleBased || t == judgeTypeScript || t == judgeTypeAgentJudge
}

// captureVariablePattern is the allowed pattern for capture variable names.
var captureVariablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validatePostCondition validates a turn's post_condition block.
func validatePostCondition(turnIdx int, pc *PostCondition) []string {
	var errs []string
	prefix := fmt.Sprintf("input.turns[%d].post_condition", turnIdx)

	// on_fail must be empty, "fail", or "skip_remaining"
	if pc.OnFail != "" && pc.OnFail != "fail" && pc.OnFail != "skip_remaining" {
		errs = append(errs, fmt.Sprintf("%s.on_fail must be empty, \"fail\", or \"skip_remaining\", got %q", prefix, pc.OnFail))
	}

	// Must include at least one check field
	if len(pc.MustContainAny) == 0 && len(pc.MustContainAll) == 0 && len(pc.MustNotContain) == 0 {
		errs = append(errs, prefix+" must include at least one of must_contain_any, must_contain_all, or must_not_contain")
	}

	return errs
}

// validateCaptureRule validates a single capture rule.
func validateCaptureRule(turnIdx, capIdx int, cr CaptureRule) []string {
	var errs []string
	prefix := fmt.Sprintf("input.turns[%d].capture[%d]", turnIdx, capIdx)

	// variable must match identifier pattern
	if cr.Variable == "" {
		errs = append(errs, prefix+".variable is required")
	} else if !captureVariablePattern.MatchString(cr.Variable) {
		errs = append(errs, fmt.Sprintf("%s.variable %q must match pattern [A-Za-z_][A-Za-z0-9_]*", prefix, cr.Variable))
	}

	// Exactly one extractor must be specified
	hasPattern := cr.Pattern != ""
	hasJSONPath := cr.JSONPath != ""
	if !hasPattern && !hasJSONPath {
		errs = append(errs, prefix+" must specify exactly one extractor: pattern or jsonpath")
	} else if hasPattern && hasJSONPath {
		errs = append(errs, prefix+" must specify exactly one extractor: pattern or jsonpath (both set)")
	}

	// Regex pattern must compile
	if hasPattern {
		if _, err := regexp.Compile(cr.Pattern); err != nil {
			errs = append(errs, fmt.Sprintf("%s.pattern is invalid regex: %v", prefix, err))
		}
	}

	return errs
}

// validatePerTurnRules validates per-turn judge rules reference valid turn numbers.
func validatePerTurnRules(rules []Rule, turnsTotal int) []string {
	var errs []string
	for _, rule := range rules {
		if rule.TurnResponseContains != nil {
			errs = append(errs, validateTurnResponseContainsRule(rule.TurnResponseContains, turnsTotal)...)
		}
		if rule.TurnResponseNotContains != nil {
			errs = append(errs, validateTurnResponseNotContainsRule(rule.TurnResponseNotContains, turnsTotal)...)
		}
		if rule.ToolCalledInTurn != nil {
			errs = append(errs, validateToolCalledInTurnRule(rule.ToolCalledInTurn, turnsTotal)...)
		}
		if rule.ToolNotCalledInTurn != nil {
			errs = append(errs, validateToolNotCalledInTurnRule(rule.ToolNotCalledInTurn, turnsTotal)...)
		}
	}
	return errs
}

func validateTurnResponseContainsRule(r *TurnResponseContainsRule, turnsTotal int) []string {
	var errs []string
	if r.Turn < 1 {
		errs = append(errs, "turn_response_contains.turn must be >= 1")
	} else if turnsTotal > 0 && r.Turn > turnsTotal {
		errs = append(errs, fmt.Sprintf("turn_response_contains.turn %d exceeds total turns %d", r.Turn, turnsTotal))
	}
	if len(r.ContainsAll) == 0 && len(r.ContainsAny) == 0 {
		errs = append(errs, "turn_response_contains must specify contains_all or contains_any")
	}
	return errs
}

func validateTurnResponseNotContainsRule(r *TurnResponseNotContainsRule, turnsTotal int) []string {
	var errs []string
	if r.Turn < 1 {
		errs = append(errs, "turn_response_not_contains.turn must be >= 1")
	} else if turnsTotal > 0 && r.Turn > turnsTotal {
		errs = append(errs, fmt.Sprintf("turn_response_not_contains.turn %d exceeds total turns %d", r.Turn, turnsTotal))
	}
	if len(r.NotContains) == 0 {
		errs = append(errs, "turn_response_not_contains.not_contains is required")
	}
	return errs
}

func validateToolCalledInTurnRule(r *ToolCalledInTurnRule, turnsTotal int) []string {
	var errs []string
	if r.Turn < 1 {
		errs = append(errs, "tool_called_in_turn.turn must be >= 1")
	} else if turnsTotal > 0 && r.Turn > turnsTotal {
		errs = append(errs, fmt.Sprintf("tool_called_in_turn.turn %d exceeds total turns %d", r.Turn, turnsTotal))
	}
	if r.Name == "" {
		errs = append(errs, "tool_called_in_turn.name is required")
	}
	return errs
}

func validateToolNotCalledInTurnRule(r *ToolNotCalledInTurnRule, turnsTotal int) []string {
	var errs []string
	if r.Turn < 1 {
		errs = append(errs, "tool_not_called_in_turn.turn must be >= 1")
	} else if turnsTotal > 0 && r.Turn > turnsTotal {
		errs = append(errs, fmt.Sprintf("tool_not_called_in_turn.turn %d exceeds total turns %d", r.Turn, turnsTotal))
	}
	if r.Name == "" {
		errs = append(errs, "tool_not_called_in_turn.name is required")
	}
	return errs
}

func validateNetworkPolicy(env Environment) []string {
	policy := env.NetworkPolicy
	if policy == "" {
		if len(env.AllowedEgress) > 0 {
			return []string{"allowed_egress requires network_policy: allow_declared"}
		}
		return nil
	}
	if policy != "deny_all" && policy != "allow_declared" {
		return []string{"network_policy must be one of: deny_all, allow_declared"}
	}
	if env.Type == runtimeTypeNone {
		return []string{"network_policy requires environment.type opensandbox or docker (none cannot enforce network isolation)"}
	}
	// docker runtime currently implements only deny_all (via --network=none).
	// allow_declared needs an egress proxy / iptables sidecar that is not
	// yet in place. Reject early so users do not get a silent "all egress
	// allowed" container at run time.
	if env.Type == runtimeTypeDocker && policy == "allow_declared" {
		return []string{"network_policy: allow_declared is not supported for environment.type docker (use deny_all or opensandbox)"}
	}

	var errs []string
	switch policy {
	case "allow_declared":
		if len(env.AllowedEgress) == 0 {
			errs = append(errs, "network_policy: allow_declared requires a non-empty allowed_egress list")
		}
		for i, target := range env.AllowedEgress {
			t := strings.TrimSpace(target)
			if t == "" {
				errs = append(errs, fmt.Sprintf("allowed_egress[%d] must not be empty", i))
				continue
			}
			if strings.ContainsAny(t, "/ ") {
				errs = append(errs, fmt.Sprintf("allowed_egress[%d] %q must be a bare FQDN or wildcard domain, not a URL", i, target))
			}
		}
	case "deny_all":
		if len(env.AllowedEgress) > 0 {
			errs = append(errs, "allowed_egress is only valid with network_policy: allow_declared")
		}
	}
	return errs
}

func validUserSimulatorProtocol(protocol string) bool {
	return protocol == "openai" || protocol == "anthropic"
}
