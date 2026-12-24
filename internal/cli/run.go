package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/evaluator"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/internal/redact"
	"github.com/alibaba/skill-up/internal/runner"
	"github.com/alibaba/skill-up/internal/ui"
	"github.com/alibaba/skill-up/internal/userconfig"
)

const (
	runtimeKwargFlagName   = "runtime-kwarg"
	runtimeKwargAlias      = "rk"
	runtimeFlagName        = "runtime"
	engineKwargFlagName    = "engine-kwarg"
	engineKwargAlias       = "ek"
	eventLogFlagName       = "event-log"
	eventAttributeFlagName = "event-attribute"
	runtimeTypeNone        = "none"
)

// validRuntimeTypes lists the environment.type values accepted by --runtime.
var validRuntimeTypes = []string{runtimeTypeNone, "opensandbox", "docker"}

type verbosityValue int

func (v *verbosityValue) String() string {
	return strconv.Itoa(int(*v))
}

func (v *verbosityValue) Set(s string) error {
	switch strings.ToLower(s) {
	case "", "true":
		*v++
		return nil
	case "false":
		*v = 0
		return nil
	}

	n, err := strconv.Atoi(s)
	if err != nil {
		return err
	}
	*v = verbosityValue(n)
	return nil
}

func (v *verbosityValue) Type() string {
	return "verbosity"
}

var runCmd = &cobra.Command{
	Use:   "run [path to eval.yaml or skill directory]",
	Short: "Run evaluation cases",
	Long: `Run evaluation cases against an Agent Engine and produce reports.

The command loads eval.yaml and all case files, validates the configuration,
executes each case against the configured engine, evaluates outputs using
the judge module, and generates reports in the specified formats.

Validation scope: run validates the eval-level config plus only the cases
selected after --include-case-name / --exclude-case-name filters, so an invalid
case that is filtered out does not block the run. Use 'skill-up validate' to
validate the whole suite (every case) regardless of filters.

The argument is a path to eval.yaml, or a skill directory, which resolves to
<directory>/evals/eval.yaml. validate and list-cases accept the same two forms.
If no path is given, the current directory and its parents are searched for
SKILL.md together with evals/eval.yaml (skill layout); the first match wins.

Examples:
  skill-up run
  skill-up run ./evals/eval.yaml
  skill-up run ./my-skill  # loads ./my-skill/evals/eval.yaml
  skill-up run ./evals/eval.yaml --include-case-name "basic-*"
  skill-up run ./evals/eval.yaml --format json --format junit`,
	Args: usageOnError(cobra.MaximumNArgs(1)),
	RunE: runEval,
}

func init() {
	var verbose verbosityValue

	runCmd.Flags().Bool("auto", false, "Auto-detect evals/ directory, preferring eval.yaml over evals.json; a path to evals.json or eval.yaml runs that file")
	runCmd.Flags().StringArray("include-case-name", nil, "Include cases matching glob pattern (can be specified multiple times)")
	runCmd.Flags().StringArray("exclude-case-name", nil, "Exclude cases matching glob pattern (can be specified multiple times)")
	runCmd.Flags().StringArray("format", nil, "Report format (json, junit, html). Can be specified multiple times. Default: json")
	runCmd.Flags().String("output-dir", "", "Directory for report/artifact outputs. Default: <skill-name>-workspace alongside the skill directory")
	runCmd.Flags().String("workspace", "", "Existing host workspace for the agent (requires runtime none and parallelism 1)")
	runCmd.Flags().String("engine", "", "Override engine name")
	runCmd.Flags().String(runtimeFlagName, "", "Override environment.type (none, opensandbox, docker)")
	runCmd.Flags().String("provider", "", "Override model provider; when set, --model is treated as an opaque model name")
	runCmd.Flags().String("model", "", "Override model (opaque for opencode, kiro or when --provider is set; otherwise accepts legacy provider/name)")
	runCmd.Flags().String("api-key", "", "API key for the model provider")
	runCmd.Flags().Int("parallelism", 0, "Override cases.parallelism. Must be between 1 and 256 when specified")
	runCmd.Flags().Bool("baseline", false, "Override benchmark.enabled to true for this run")
	runCmd.Flags().SetNormalizeFunc(normalizeRunFlagName)
	runCmd.Flags().StringArray(runtimeKwargFlagName, nil, "Environment kwarg in key=value format (can be used multiple times; --rk is accepted as an alias)")
	runCmd.Flags().StringArray(engineKwargFlagName, nil, "Engine kwarg in key=value format (can be used multiple times; --ek is accepted as an alias). Recognised keys are per-agent (e.g. codex honours bypass_sandbox=true)")
	runCmd.Flags().VarP(&verbose, "verbose", "v", "Increase log verbosity (-v or --verbose for debug, -vv or --verbose=2 for trace; --verbose=true/false is also supported)")
	runCmd.Flags().Lookup("verbose").NoOptDefVal = "true"
	runCmd.Flags().Int("iteration", 0, "Repeat selected eval cases N times for stability/flakiness sampling. Positive N writes iteration-<N> artifacts and prints a current-command summary when N > 1. 0 = auto-append one run after the last existing iteration without summarizing history")
	runCmd.Flags().Bool("no-delete", false, "Keep workspaces, containers and temporary agent homes after evaluation (may retain credentials)")
	runCmd.Flags().Bool("cleanup-sessions", false, "Also delete the agent's session directory for the workspace after evaluation (currently claude_code only, which removes its ~/.claude/projects entry including sessions and memory); --no-delete takes precedence")
	runCmd.Flags().Bool("dry-run", false, "Validate and show what would run without executing")
	runCmd.Flags().String(eventLogFlagName, "", "Write v1 evaluation events as JSON Lines to path")
	runCmd.Flags().StringArray(eventAttributeFlagName, nil, "Attach a namespaced string attribute to every event (can be specified multiple times)")
}

func runEval(cmd *cobra.Command, args []string) error {
	ctx, span := observability.Tracer().Start(cmd.Context(), "cli.run")
	defer span.End()
	cmd.SetContext(ctx)
	if spanCtx := span.SpanContext(); spanCtx.IsValid() {
		logging.InfoContextf(ctx, "Trace ID: %s", spanCtx.TraceID().String())
	}

	verbosity, err := getVerbosity(cmd)
	if err != nil {
		return err
	}
	logging.SetVerbosity(verbosity)
	defer logging.SetVerbosity(0)

	// --- Phase 1: Configuration ---
	cases, evalCfg, loader, err := loadAndPrepareConfig(ctx, cmd, args, span)
	if err != nil {
		return err
	}

	eventOptions, err := evaluationEventOptionsFromFlags(cmd)
	if err != nil {
		return err
	}
	if eventOptions.Enabled {
		dryRun, flagErr := cmd.Flags().GetBool("dry-run")
		if flagErr != nil {
			return fmt.Errorf("read --dry-run: %w", flagErr)
		}
		if dryRun {
			return errors.New("--event-log cannot be used with --dry-run")
		}
		return runEvalWithEventLog(cmd, cases, evalCfg, loader, eventOptions)
	}

	if dryRun, err := maybeRunDryRun(cmd, cases, evalCfg); dryRun || err != nil {
		return err
	}

	// --- Phase 2: Credentials & agent ---
	ag, resolver, runnerConfig, err := loadCredentialsAndAgent(cmd, evalCfg)
	if err != nil {
		return err
	}

	// --- Phase 3: Run evaluation ---
	results, err := executeEvaluation(cmd, cases, evalCfg, loader, resolver, runnerConfig, ag)
	if err != nil {
		return err
	}

	// --- Phase 4: Summary ---
	ui.Separator()
	passed, failed, errored := countResultStatus(results)
	ui.Summary(passed, failed, errored)

	return exitStatusError(cmd.ErrOrStderr(), results)
}

// loadAndPrepareConfig executes Phase 1: read config + cases, apply CLI filters
// and overrides, and emit observability attributes/spans.
func loadAndPrepareConfig(ctx context.Context, cmd *cobra.Command, args []string, span trace.Span) ([]*config.CaseConfig, *config.EvalConfig, *config.Loader, error) {
	ui.Step("📋", "Loading configuration...")
	cases, evalCfg, loader, err := loadRunInputs(ctx, cmd, args)
	if err != nil {
		return nil, nil, nil, err
	}
	includePatterns, _ := cmd.Flags().GetStringArray("include-case-name")
	excludePatterns, _ := cmd.Flags().GetStringArray("exclude-case-name")
	if len(cases) == 0 && len(includePatterns) == 0 && len(excludePatterns) == 0 {
		return nil, nil, nil, errors.New("no cases found")
	}
	if len(includePatterns) > 0 || len(excludePatterns) > 0 {
		cases = filterCases(cases, includePatterns, excludePatterns)
	}
	if len(cases) == 0 {
		return nil, nil, nil, errors.New("no cases matched the filter")
	}

	// Validate only the selected cases (after filters), while still applying
	// eval-level judge defaults to case-level overrides. Full-suite per-case
	// validation is the job of `skill-up validate`; here an invalid case that was
	// filtered out must not block the run.
	if err := config.NewValidator().ValidateCasesWithEvalDefaults(evalCfg, cases); err != nil {
		return nil, nil, nil, fmt.Errorf("validation failed: %w", err)
	}

	engineName, _ := cmd.Flags().GetString("engine")
	evalCfg = resolveEvalConfig(evalCfg, engineName)
	if err := applyRunConfigOverrides(evalCfg, cmd); err != nil { //nolint:contextcheck // ctx accessed via cmd.Context() inside helpers
		return nil, nil, nil, err
	}
	modelFlag, _ := cmd.Flags().GetString("model")
	providerFlag, _ := cmd.Flags().GetString("provider")
	// The loader defers engine.custom env resolution and validation until the
	// final engine name is known (it can be changed by --engine); process it
	// now so an override is never blocked by an unrelated custom block. A CLI
	// model supersedes the YAML provider/name, while a provider-only override
	// supersedes just the YAML provider. The base URL remains active.
	if err := config.ResolveCustomEngineConfigWithOptions(evalCfg, config.ResolveCustomEngineOptions{
		SkipModelProvider: providerFlag != "" || modelFlag != "",
		SkipModelName:     modelFlag != "",
	}); err != nil {
		return nil, nil, nil, fmt.Errorf("engine config: %w", err)
	}

	modelRef := requestedModelRef(evalCfg.Engine.Model, providerFlag, modelFlag)
	span.SetAttributes(
		attribute.Int("skill_up.cases.count", len(cases)),
		attribute.String("skill_up.engine", evalCfg.Engine.Name),
		attribute.String("skill_up.model", modelRef),
	)
	observability.RecordRunStarted(ctx, evalCfg.Engine.Name, modelRef, len(cases))
	logging.DebugContextf(ctx, "Config: loaded %d case(s); engine=%s model=%s parallelism=%d", len(cases), evalCfg.Engine.Name, modelRef, evalCfg.Cases.Parallelism)
	logging.DebugContextf(ctx, "Config: include-case-name=%v exclude-case-name=%v", includePatterns, excludePatterns)
	ui.Statusf("✅", "Loaded %d case(s) | engine: %s | model: %s", len(cases), evalCfg.Engine.Name, modelRef)
	return cases, evalCfg, loader, nil
}

// maybeRunDryRun handles --dry-run by printing the planned cases and case
// executions, and reports whether the caller should exit early.
func maybeRunDryRun(cmd *cobra.Command, cases []*config.CaseConfig, evalCfg *config.EvalConfig) (bool, error) {
	if dryRun, _ := cmd.Flags().GetBool("dry-run"); !dryRun {
		return false, nil
	}
	iteration, err := iterationFromFlags(cmd)
	if err != nil {
		return true, err
	}
	if _, err := formatsFromFlags(cmd); err != nil {
		return true, err
	}
	configurations := runner.PlanConfigurations(evalCfg)
	// 0 appends one run after the latest existing iteration.
	iterations := max(iteration, 1)

	fmt.Printf("Would run %d case(s) with agent %s\n", len(cases), evalCfg.Engine.Name) //nolint:forbidigo
	for _, c := range cases {
		fmt.Printf("  - %s\n", c.ID) //nolint:forbidigo
	}
	summary := fmt.Sprintf("Planned case executions: %d (%d case(s) x %d configuration(s) [%s] x %d iteration(s))",
		len(cases)*len(configurations)*iterations, len(cases), len(configurations), strings.Join(configurations, ", "), iterations)
	fmt.Println(summary) //nolint:forbidigo
	//nolint:forbidigo
	fmt.Println("One execution can take several agent turns. Retries, agent judges and user simulators add model calls that are not counted here.")
	return true, nil
}

// iterationFromFlags reads --iteration. 0 means one run appended after the
// latest existing iteration.
func iterationFromFlags(cmd *cobra.Command) (int, error) {
	iteration, err := cmd.Flags().GetInt("iteration")
	if err != nil {
		return 0, fmt.Errorf("read --iteration: %w", err)
	}
	if iteration < 0 {
		return 0, fmt.Errorf("invalid --iteration %d: must be >= 0", iteration)
	}
	return iteration, nil
}

func formatsFromFlags(cmd *cobra.Command) ([]string, error) {
	formats, err := cmd.Flags().GetStringArray("format")
	if err != nil {
		return nil, fmt.Errorf("read --format: %w", err)
	}
	for _, f := range formats {
		switch f {
		case "json", "junit", "html":
		default:
			return nil, fmt.Errorf("unsupported --format %q (supported: json, junit, html)", f)
		}
	}
	return formats, nil
}

// loadCredentialsAndAgent executes Phase 2: load resolver, derive runner init
// params, and instantiate the configured agent.
func loadCredentialsAndAgent(cmd *cobra.Command, evalCfg *config.EvalConfig) (agent.Agent, *credential.Resolver, credential.ResolvedAgentConfig, error) {
	ui.Blank()
	ui.Step("🔑", "Loading credentials...")
	cliModel, _ := cmd.Flags().GetString("model")
	cliProvider, _ := cmd.Flags().GetString("provider")
	cliAPIKey, _ := cmd.Flags().GetString("api-key")

	resolver := credential.NewResolver(credential.DefaultConfPath())
	if err := resolver.Load(); err != nil {
		return nil, nil, credential.ResolvedAgentConfig{}, fmt.Errorf("failed to load credentials: %w", err)
	}

	runnerConfig := credential.ResolveRunnerConfig(
		evalCfg.Engine,
		resolver,
		credential.CLIOverrides{Provider: cliProvider, Model: cliModel, APIKey: cliAPIKey},
	)
	runnerConfig = agent.ResolveAdapterConfig(runnerConfig, resolver)
	agent.LogAdapterConfig(cmd.Context(), runnerConfig)

	ag, err := agent.DetectAgentWithResolvedConfig(runnerConfig)
	if err != nil {
		return nil, nil, credential.ResolvedAgentConfig{}, fmt.Errorf("failed to create agent: %w", err)
	}
	ui.Status("✅", "Credentials ready")
	return ag, resolver, runnerConfig, nil
}

// executeEvaluation executes Phase 3: build the runner, derive evaluate
// options from CLI flags + config defaults, and run all cases.
func executeEvaluation(
	cmd *cobra.Command,
	cases []*config.CaseConfig,
	evalCfg *config.EvalConfig,
	loader *config.Loader,
	resolver *credential.Resolver,
	runnerConfig credential.ResolvedAgentConfig,
	ag agent.Agent,
) ([]evaluator.EvalResult, error) {
	ui.Blank()
	ui.Stepf("🚀", "Running evaluation (%d cases)", len(cases))

	run := runner.NewRunner(evalCfg, loader, resolver, runnerConfig)

	evaluateOpts, err := evaluateOptionsFromFlags(cmd)
	if err != nil {
		return nil, err
	}
	if len(evaluateOpts.Formats) == 0 {
		evaluateOpts.Formats = evalCfg.Report.Formats
	}
	evaluateOpts.Observer = &uiProgressObserver{}

	logging.DebugContextf(cmd.Context(), "Runner: starting evaluation for %d case(s) with agent %s", len(cases), evalCfg.Engine.Name)
	results, err := run.Evaluate(cmd.Context(), cases, ag, evaluateOpts)
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate cases: %w", err)
	}
	return results, nil
}

// uiProgressObserver implements evaluator.ProgressObserver to display case progress.
type uiProgressObserver struct{}

func (o *uiProgressObserver) OnCaseStart(index, total int, caseID, title string) {
	ui.CaseStart(index, total, caseID, title)
}

func (o *uiProgressObserver) OnCaseComplete(index, total int, caseID string, status judge.Status, passRate float64) {
	ui.CaseComplete(index, total, caseID, string(status), passRate)
}

func countResultStatus(results []evaluator.EvalResult) (passed, failed, errored int) {
	for _, r := range results {
		if r.Configuration == "without_skill" {
			continue
		}
		switch r.Status {
		case judge.StatusPass:
			passed++
		case judge.StatusFail:
			failed++
		case judge.StatusError:
			errored++
		}
	}
	return passed, failed, errored
}

func getVerbosity(cmd *cobra.Command) (int, error) {
	flag := cmd.Flags().Lookup("verbose")
	if flag == nil || !flag.Changed {
		return 0, nil
	}

	verbosity, err := strconv.Atoi(flag.Value.String())
	if err != nil {
		return 0, fmt.Errorf("invalid verbose value: %w", err)
	}
	return verbosity, nil
}

func exitStatusError(stderr io.Writer, results []evaluator.EvalResult) error {
	hasFail := false
	hasError := false

	for _, result := range results {
		if result.Configuration == "without_skill" {
			continue
		}
		switch result.Status {
		case judge.StatusFail:
			hasFail = true
		case judge.StatusError:
			hasError = true
		}
	}

	switch {
	case hasError:
		printCaseErrors(stderr, results)
		return errors.New("one or more cases errored")
	case hasFail:
		return errors.New("one or more cases failed")
	default:
		return nil
	}
}

func printCaseErrors(stderr io.Writer, results []evaluator.EvalResult) {
	if stderr == nil {
		return
	}

	for _, result := range results {
		if result.Configuration == "without_skill" {
			continue
		}
		if result.Status != judge.StatusError {
			continue
		}

		caseID := result.CaseID
		if caseID == "" {
			caseID = "<unknown>"
		}

		errMsg := "<nil>"
		if result.Error != nil {
			errMsg = result.Error.Error()
		}

		_, _ = fmt.Fprintf(stderr, "[ERROR] case %s: %s\n", redact.Text(caseID), redact.Text(errMsg)) //nolint:forbidigo
	}
}

func evaluateOptionsFromFlags(cmd *cobra.Command) (runner.EvaluateOptions, error) {
	noDelete, err := cmd.Flags().GetBool("no-delete")
	if err != nil {
		return runner.EvaluateOptions{}, fmt.Errorf("read --no-delete: %w", err)
	}
	cleanupSessions, err := cmd.Flags().GetBool("cleanup-sessions")
	if err != nil {
		return runner.EvaluateOptions{}, fmt.Errorf("read --cleanup-sessions: %w", err)
	}
	// An explicit --cleanup-sessions=false overrides a YAML cleanup_sessions:
	// true; only an unset flag falls back to the config.
	cleanupSessionsSet := cmd.Flags().Changed("cleanup-sessions")
	outputDir, err := cmd.Flags().GetString("output-dir")
	if err != nil {
		return runner.EvaluateOptions{}, fmt.Errorf("read --output-dir: %w", err)
	}
	workspaceDir, err := cmd.Flags().GetString("workspace")
	if err != nil {
		return runner.EvaluateOptions{}, fmt.Errorf("read --workspace: %w", err)
	}
	if workspaceDir != "" {
		workspaceDir, err = filepath.Abs(filepath.Clean(workspaceDir))
		if err != nil {
			return runner.EvaluateOptions{}, fmt.Errorf("resolve --workspace: %w", err)
		}
	}
	iteration, err := iterationFromFlags(cmd)
	if err != nil {
		return runner.EvaluateOptions{}, err
	}
	formats, err := formatsFromFlags(cmd)
	if err != nil {
		return runner.EvaluateOptions{}, err
	}

	return runner.EvaluateOptions{
		DeleteWorkspace:    !noDelete,
		CleanupSessions:    cleanupSessions,
		CleanupSessionsSet: cleanupSessionsSet,
		OutputDir:          outputDir,
		WorkspaceDir:       workspaceDir,
		Iteration:          iteration,
		Formats:            formats,
	}, nil
}

// resolveEvalConfig resolves the engine name and ensures evalCfg is non-nil.
func resolveEvalConfig(evalCfg *config.EvalConfig, engineName string) *config.EvalConfig {
	if engineName == "" {
		if evalCfg != nil {
			engineName = evalCfg.Engine.Name
		}
		if engineName == "" {
			engineName = "claude_code"
		}
	}

	if evalCfg == nil {
		evalCfg = config.DefaultEvalConfig()
	}

	if agentkind.IsKiro(engineName) && !agentkind.IsKiro(evalCfg.Engine.Name) {
		// An explicit override replaces an unrelated wrapper.
		evalCfg.Engine.Custom = nil
	}
	if agentkind.IsCopilot(engineName) && !agentkind.IsCopilot(evalCfg.Engine.Name) {
		// An explicit override replaces an unrelated wrapper.
		evalCfg.Engine.Custom = nil
	}
	if agentkind.IsAntigravity(engineName) && !agentkind.IsAntigravity(evalCfg.Engine.Name) {
		// An explicit override replaces an unrelated wrapper.
		evalCfg.Engine.Custom = nil
	}
	evalCfg.Engine.Name = engineName

	return evalCfg
}

func applyRunConfigOverrides(evalCfg *config.EvalConfig, cmd *cobra.Command) error {
	if evalCfg == nil {
		return errors.New("eval config is nil")
	}

	// Order matters: applyRuntimeKwargOverrides must run first so CLI
	// --runtime-kwarg values land in evalCfg.Environment.Kwargs. Then
	// applyUserConfigKwargs fills only the keys that are still missing,
	// preserving the precedence CLI > eval.yaml > user-config.
	if err := applyRuntimeKwargOverrides(evalCfg, cmd); err != nil {
		return err
	}
	if err := applyEngineKwargOverrides(evalCfg, cmd); err != nil {
		return err
	}
	if err := applyRuntimeTypeOverride(evalCfg, cmd); err != nil {
		return err
	}
	if err := applyBaselineOverride(evalCfg, cmd); err != nil {
		return err
	}
	applyUserConfigKwargs(cmd.Context(), evalCfg)

	parallelismFlag := cmd.Flags().Lookup("parallelism")
	if parallelismFlag != nil && parallelismFlag.Changed {
		parallelism, err := strconv.Atoi(parallelismFlag.Value.String())
		if err != nil {
			return fmt.Errorf("read --parallelism: %w", err)
		}
		if parallelism < 1 {
			return fmt.Errorf("invalid --parallelism %d: must be >= 1", parallelism)
		}
		if parallelism > config.MaxCasesParallelism {
			return fmt.Errorf("invalid --parallelism %d: must be <= %d", parallelism, config.MaxCasesParallelism)
		}

		evalCfg.Cases.Parallelism = parallelism
	}
	if err := config.ValidateCasesParallelism(evalCfg.Cases.Parallelism); err != nil {
		return fmt.Errorf("validation failed: %w", err)
	}
	return validateWorkspaceOverride(evalCfg, cmd)
}

func validateWorkspaceOverride(evalCfg *config.EvalConfig, cmd *cobra.Command) error {
	flag := cmd.Flags().Lookup("workspace")
	if flag == nil || !flag.Changed {
		return nil
	}
	workspaceDir := flag.Value.String()
	if strings.TrimSpace(workspaceDir) == "" {
		return errors.New("--workspace must not be empty")
	}
	if evalCfg.Environment.Type != runtimeTypeNone {
		return fmt.Errorf("--workspace requires runtime none, got %q", evalCfg.Environment.Type)
	}
	if evalCfg.Cases.Parallelism != 1 {
		return fmt.Errorf("--workspace requires cases.parallelism 1, got %d", evalCfg.Cases.Parallelism)
	}
	if evalCfg.Benchmark.Enabled {
		return errors.New("--workspace cannot be used with benchmark.enabled because benchmark variants require isolated workspaces")
	}
	info, err := os.Stat(workspaceDir)
	if err != nil {
		return fmt.Errorf("access --workspace %q: %w", workspaceDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("--workspace %q is not a directory", workspaceDir)
	}
	return nil
}

func applyBaselineOverride(evalCfg *config.EvalConfig, cmd *cobra.Command) error {
	flag := cmd.Flags().Lookup("baseline")
	if flag == nil || !flag.Changed {
		return nil
	}
	enabled, err := cmd.Flags().GetBool("baseline")
	if err != nil {
		return fmt.Errorf("read --baseline: %w", err)
	}
	if !enabled {
		return nil
	}
	evalCfg.Benchmark.Enabled = true
	return nil
}

// applyUserConfigKwargs fills in missing environment kwargs from user-config
// defaults. CLI --runtime-kwarg and eval.yaml entries are preserved.
func applyUserConfigKwargs(ctx context.Context, evalCfg *config.EvalConfig) {
	if evalCfg == nil {
		return
	}
	cfg, _, ok := userconfig.FromContext(ctx)
	if !ok {
		return
	}
	merged := userconfig.MergeKwargs(cfg, evalCfg.Environment.Type, evalCfg.Environment.Kwargs)
	if len(merged) > 0 {
		evalCfg.Environment.Kwargs = merged
	}
}

func applyRuntimeKwargOverrides(evalCfg *config.EvalConfig, cmd *cobra.Command) error {
	return applyMapKwargFlag(cmd, runtimeKwargFlagName, &evalCfg.Environment.Kwargs)
}

func applyEngineKwargOverrides(evalCfg *config.EvalConfig, cmd *cobra.Command) error {
	return applyMapKwargFlag(cmd, engineKwargFlagName, &evalCfg.Engine.Kwargs)
}

// applyMapKwargFlag reads a repeatable key=value StringArray flag and merges
// its values into the destination map (initialising it if nil). It is shared
// by --runtime-kwarg and --engine-kwarg; both wrappers exist so callers and
// error messages stay specific to their respective surfaces.
func applyMapKwargFlag(cmd *cobra.Command, flagName string, dest *map[string]string) error {
	flag := cmd.Flags().Lookup(flagName)
	if flag == nil || !flag.Changed {
		return nil
	}
	values, err := cmd.Flags().GetStringArray(flagName)
	if err != nil {
		return fmt.Errorf("read --%s: %w", flagName, err)
	}
	if len(values) == 0 {
		return nil
	}
	if *dest == nil {
		*dest = map[string]string{}
	}
	for _, value := range values {
		key, val, ok := strings.Cut(value, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return fmt.Errorf("invalid --%s %q: expected key=value", flagName, value)
		}
		(*dest)[key] = val
	}
	return nil
}

// applyRuntimeTypeOverride applies the --runtime flag onto environment.type.
// The value and its compatibility with network_policy are validated here
// because config validation runs before CLI overrides are applied, so an
// overridden value would otherwise bypass validation.
func applyRuntimeTypeOverride(evalCfg *config.EvalConfig, cmd *cobra.Command) error {
	flag := cmd.Flags().Lookup(runtimeFlagName)
	if flag == nil || !flag.Changed {
		return nil
	}
	value := strings.TrimSpace(flag.Value.String())
	if !slices.Contains(validRuntimeTypes, value) {
		return fmt.Errorf("invalid --runtime %q (supported: %s)", value, strings.Join(validRuntimeTypes, ", "))
	}
	if value != runtimeTypeNone && strings.TrimSpace(evalCfg.Environment.AgentHome) == "temporary" {
		return fmt.Errorf("--runtime %s is incompatible with environment.agent_home: temporary (requires runtime none)", value)
	}
	if value == runtimeTypeNone && evalCfg.Environment.NetworkPolicy != "" {
		return fmt.Errorf("--runtime none is incompatible with network_policy %q (none cannot enforce network isolation)", evalCfg.Environment.NetworkPolicy)
	}
	if value == "docker" {
		if strings.TrimSpace(evalCfg.Environment.Image) == "" {
			return errors.New("--runtime docker requires environment.image to be set in the eval config")
		}
		if mount := strings.TrimSpace(evalCfg.Environment.WorkspaceMount); mount != "" && !path.IsAbs(mount) {
			return fmt.Errorf("--runtime docker requires environment.workspace_mount to be absolute, got %q", mount)
		}
		if policy := strings.TrimSpace(strings.ToLower(evalCfg.Environment.NetworkPolicy)); policy == "allow_declared" {
			return errors.New("--runtime docker does not support network_policy=allow_declared (use deny_all or run on opensandbox)")
		}
	}
	evalCfg.Environment.Type = value
	return nil
}

func normalizeRunFlagName(_ *pflag.FlagSet, name string) pflag.NormalizedName {
	switch name {
	case runtimeKwargAlias:
		return pflag.NormalizedName(runtimeKwargFlagName)
	case engineKwargAlias:
		return pflag.NormalizedName(engineKwargFlagName)
	}
	return pflag.NormalizedName(name)
}

func formatModelRef(provider, name string) string {
	switch {
	case provider != "" && name != "":
		return provider + "/" + name
	case name != "":
		return name
	case provider != "":
		return provider
	default:
		return "<unset>"
	}
}

func requestedModelRef(model config.ModelConfig, cliProvider, cliModel string) string {
	if cliModel != "" {
		if cliProvider != "" {
			return formatModelRef(cliProvider, cliModel)
		}
		return cliModel
	}
	if cliProvider != "" {
		return formatModelRef(cliProvider, model.Name)
	}
	return formatModelRef(model.Provider, model.Name)
}

func isDirectory(pathname string) bool {
	info, err := os.Stat(pathname)
	if err != nil {
		return false
	}
	return info.IsDir()
}

// defaultAutoSkills keeps skill-root entrypoints aligned: when a real skill
// root is present and the config does not explicitly declare skills, install
// that local skill by default.
func defaultAutoSkills(loader *config.Loader) []config.SkillRef {
	if loader == nil || !isRegularFile(filepath.Join(loader.SkillDir(), "SKILL.md")) {
		return []config.SkillRef{}
	}

	return []config.SkillRef{
		{Source: localPathSkillSource, Path: currentDirectorySkill},
	}
}

func applyImplicitSkills(evalCfg *config.EvalConfig, loader *config.Loader) {
	if evalCfg == nil || evalCfg.Skills != nil {
		return
	}
	evalCfg.Skills = defaultAutoSkills(loader)
}

func discoverFromWorkingTree(match func(string) (string, bool), missErr string) (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	wd, err = filepath.Abs(wd)
	if err != nil {
		return "", err
	}
	for dir := wd; ; {
		if p, ok := match(dir); ok {
			return p, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", errors.New(missErr)
}

func resolveAutoEvalRoot(ctx context.Context, args []string) (string, error) {
	if len(args) > 0 {
		return normalizeAutoEvalRoot(args[0])
	}

	p, err := discoverAutoEvalRootFromSkillTree()
	if err != nil {
		return "", fmt.Errorf("eval path required, or run from a skill directory containing SKILL.md and evals/evals.json or evals/eval.yaml: %w", err)
	}

	logging.InfoContextf(ctx, "Config: discovered auto eval root: %s", p)
	return p, nil
}

func normalizeAutoEvalRoot(pathname string) (string, error) {
	switch {
	case isRegularFile(pathname):
		evalsDir := filepath.Dir(pathname)
		if filepath.Base(evalsDir) != "evals" {
			return "", fmt.Errorf("auto eval file path must be inside an evals directory: %s", pathname)
		}
		return filepath.Dir(evalsDir), nil
	case isDirectory(pathname):
		return pathname, nil
	default:
		return "", fmt.Errorf("auto eval path not found or unsupported: %s", pathname)
	}
}

// discoverAutoEvalRootFromSkillTree walks from the working directory upward until
// it finds a directory containing SKILL.md and either evals/evals.json or evals/eval.yaml.
func discoverAutoEvalRootFromSkillTree() (string, error) {
	return discoverFromWorkingTree(func(dir string) (string, bool) {
		skillMD := filepath.Join(dir, "SKILL.md")
		evalsJSON := filepath.Join(dir, "evals", "evals.json")
		evalYaml := filepath.Join(dir, "evals", "eval.yaml")
		if isRegularFile(skillMD) && (isRegularFile(evalsJSON) || isRegularFile(evalYaml)) {
			return dir, true
		}
		return "", false
	}, "no directory from here to filesystem root contains SKILL.md and evals/evals.json or evals/eval.yaml")
}

func resolveEvalPath(ctx context.Context, args []string) (string, error) {
	if len(args) > 0 {
		if !isDirectory(args[0]) {
			return args[0], nil
		}
		evalPath := filepath.Join(args[0], "evals", "eval.yaml")
		if !isRegularFile(evalPath) {
			return "", fmt.Errorf("eval.yaml not found at %s", args[0])
		}
		return evalPath, nil
	}

	p, err := discoverEvalYAMLFromSkillTree()
	if err != nil {
		return "", fmt.Errorf("eval path required, or run from a skill directory containing SKILL.md and evals/eval.yaml: %w", err)
	}

	logging.InfoContextf(ctx, "Config: discovered eval.yaml: %s", p)
	return p, nil
}

func loadRunInputs(ctx context.Context, cmd *cobra.Command, args []string) ([]*config.CaseConfig, *config.EvalConfig, *config.Loader, error) {
	include, _ := cmd.Flags().GetStringArray("include-case-name")
	exclude, _ := cmd.Flags().GetStringArray("exclude-case-name")
	if err := validateCasePatterns("include-case-name", include); err != nil {
		return nil, nil, nil, err
	}
	if err := validateCasePatterns("exclude-case-name", exclude); err != nil {
		return nil, nil, nil, err
	}
	selected := func(caseID string) bool {
		return len(filterCases([]*config.CaseConfig{{ID: caseID}}, include, exclude)) == 1
	}
	autoMode, _ := cmd.Flags().GetBool("auto")
	if autoMode {
		autoTarget, err := resolveAutoEvalRoot(ctx, args)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(args) > 0 && isNamedAutoEvalFile(args[0]) {
			autoTarget = args[0]
		}
		cases, evalCfg, loader, err := loadAutoModeEvaluation(ctx, autoTarget, selected)
		if err != nil {
			return nil, nil, nil, err
		}

		return cases, evalCfg, loader, nil
	}

	evalPathInput, err := resolveEvalPath(ctx, args)
	if err != nil {
		return nil, nil, nil, err
	}

	_, cases, evalCfg, loader, err := loadManualModeEvaluation(ctx, evalPathInput, selected)
	if err != nil {
		return nil, nil, nil, err
	}

	return cases, evalCfg, loader, nil
}

// loadAutoModeEvaluation handles the --auto mode for loading eval.yaml or evals.json.
// targetPath is a skill root, where eval.yaml wins over evals.json, or the
// evals.json or eval.yaml file the user named, which is loaded as given.
func loadAutoModeEvaluation(ctx context.Context, targetPath string, selected func(caseID string) bool) ([]*config.CaseConfig, *config.EvalConfig, *config.Loader, error) {
	evalsDir := filepath.Join(targetPath, "evals")
	evalsJSONPath := filepath.Join(evalsDir, "evals.json")
	evalYamlPath := filepath.Join(evalsDir, "eval.yaml")
	if isNamedAutoEvalFile(targetPath) {
		evalYamlPath, evalsJSONPath = targetPath, ""
		if filepath.Base(targetPath) == "evals.json" {
			evalYamlPath, evalsJSONPath = "", targetPath
		}
	}

	switch {
	case fileExists(evalYamlPath):
		logging.InfoContextf(ctx, "Config: Auto-detected eval.yaml at %s", evalYamlPath)
		_, cases, evalCfg, loader, err := loadFromEvalYAML(evalYamlPath, selected)
		return cases, evalCfg, loader, err
	case fileExists(evalsJSONPath):
		logging.InfoContextf(ctx, "Config: Auto-detected Anthropic evals.json at %s", evalsJSONPath)
		cases, err := loadAnthropicEvals(evalsJSONPath, selected)
		if err != nil {
			return nil, nil, nil, err
		}

		loader := config.NewLoader(evalsJSONPath)
		evalCfg := config.DefaultEvalConfig()
		evalCfg.Skills = defaultAutoSkills(loader)
		return cases, evalCfg, loader, nil
	default:
		return nil, nil, nil, fmt.Errorf("no evals/ directory found at %s (looked for eval.yaml and evals.json)", targetPath)
	}
}

// discoverEvalYAMLFromSkillTree walks from the working directory upward until it
// finds a directory containing both SKILL.md and evals/eval.yaml.
func discoverEvalYAMLFromSkillTree() (string, error) {
	return discoverFromWorkingTree(func(dir string) (string, bool) {
		skillMD := filepath.Join(dir, "SKILL.md")
		evalYaml := filepath.Join(dir, "evals", "eval.yaml")
		if isRegularFile(skillMD) && isRegularFile(evalYaml) {
			return evalYaml, true
		}
		return "", false
	}, "no directory from here to filesystem root contains both SKILL.md and evals/eval.yaml")
}

// loadManualModeEvaluation handles the manual mode for loading eval.yaml.
func loadManualModeEvaluation(ctx context.Context, targetPath string, selected func(string) bool) (string, []*config.CaseConfig, *config.EvalConfig, *config.Loader, error) {
	var evalPath string

	switch {
	case isRegularFile(targetPath):
		evalPath = targetPath
	case isRegularFile(filepath.Join(targetPath, "evals", "eval.yaml")):
		evalPath = filepath.Join(targetPath, "evals", "eval.yaml")
	default:
		return "", nil, nil, nil, fmt.Errorf("eval.yaml not found at %s", targetPath)
	}
	logging.InfoContextf(ctx, "Config: loading eval.yaml from %s", evalPath)

	return loadFromEvalYAML(evalPath, selected)
}

// loadFromEvalYAML loads evaluation from an eval.yaml file.
func loadFromEvalYAML(evalPath string, selected func(string) bool) (string, []*config.CaseConfig, *config.EvalConfig, *config.Loader, error) {
	loader := config.NewLoader(evalPath)
	evalCfg, err := loader.LoadEvalConfig()
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("failed to load config: %w", err)
	}
	cases, err := loader.LoadSelectedCases(evalCfg, selected)
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("failed to load config: %w", err)
	}
	applyImplicitSkills(evalCfg, loader)

	// Validate eval-level (suite-wide) config now, but defer per-case
	// validation to loadAndPrepareConfig, which runs it only over the cases
	// left after include/exclude filters — so an invalid unselected case never
	// blocks a filtered run. `skill-up validate` still validates the whole
	// suite (eval + every case) via ValidateAll.
	validator := config.NewValidator()
	if err := validator.ValidateEvalConfig(evalCfg); err != nil {
		return "", nil, nil, nil, fmt.Errorf("validation failed: %w", err)
	}

	return evalPath, cases, evalCfg, loader, nil
}

// isNamedAutoEvalFile reports whether pathname is an existing evals.json or
// eval.yaml file, the two names auto mode detects.
func isNamedAutoEvalFile(pathname string) bool {
	base := filepath.Base(pathname)
	return (base == "evals.json" || base == "eval.yaml") && isRegularFile(pathname)
}

func fileExists(pathname string) bool {
	_, err := os.Stat(pathname)

	return err == nil
}

func isRegularFile(pathname string) bool {
	info, err := os.Stat(pathname)

	return err == nil && !info.IsDir()
}

// loadAnthropicEvals loads an Anthropic evals.json file and converts it to
// CaseConfigs, reading listed files only for cases that selected keeps.
func loadAnthropicEvals(evalsJSONPath string, selected func(caseID string) bool) ([]*config.CaseConfig, error) {
	data, err := os.ReadFile(evalsJSONPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read evals.json: %w", err)
	}

	var evalsData anthropicEvals
	if err := json.Unmarshal(data, &evalsData); err != nil {
		return nil, fmt.Errorf("failed to parse evals.json: %w", err)
	}

	return convertAnthropicEvals(evalsData, anthropicSkillRoot(evalsJSONPath), selected)
}

func validateCasePatterns(flag string, patterns []string) error {
	for _, pattern := range patterns {
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("invalid --%s pattern %q: %w", flag, pattern, err)
		}
	}
	return nil
}

func filterCases(cases []*config.CaseConfig, include, exclude []string) []*config.CaseConfig {
	filtered := make([]*config.CaseConfig, 0, len(cases))
	for _, c := range cases {
		excluded := false
		for _, pattern := range exclude {
			if matched, _ := path.Match(pattern, c.ID); matched {
				excluded = true

				break
			}
		}
		if excluded {
			continue
		}

		if len(include) > 0 {
			matched := false
			for _, pattern := range include {
				if m, _ := path.Match(pattern, c.ID); m {
					matched = true

					break
				}
			}
			if !matched {
				continue
			}
		}

		filtered = append(filtered, c)
	}

	return filtered
}
