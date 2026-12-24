// Package runner orchestrates loading config, preparing runtimes, running cases, and reporting.
//
// The Runner coordinates the full evaluation pipeline:
//
//	Load Config → Validate → For each case:
//	  → Prepare Runtime
//	  → Install Skills
//	  → Provision MCP
//	  → Execute Engine
//	  → Judge Output
//	  → Collect Result
//	→ Generate Report
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/evaluator"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/internal/report"
	"github.com/alibaba/skill-up/internal/tokenusage"
	"github.com/alibaba/skill-up/internal/ui"
)

var newEvaluator = evaluator.NewEvaluator

// IterationObserver receives iteration lifecycle notifications.
type IterationObserver interface {
	OnIterationStart(ctx context.Context, iteration evaluator.IterationPlan)
	OnIterationComplete(ctx context.Context, iteration evaluator.IterationPlan, results []evaluator.EvalResult)
}

// cleanupSessionsEnabled reports whether session cleanup was requested, by the
// flag or by the eval config. Whether it actually runs also depends on the
// workspace being deleted and the agent supporting it; that decision lives in
// the evaluator so every caller of it applies the same precedence.
func cleanupSessionsEnabled(opts EvaluateOptions, evalCfg *config.EvalConfig) bool {
	// The flag wins when it was set, in either direction; an unset flag falls
	// back to the eval config. OR-ing them would make an explicit `false`
	// unable to turn off `cleanup_sessions: true`.
	if opts.CleanupSessionsSet {
		return opts.CleanupSessions
	}
	return evalCfg != nil && evalCfg.Environment.CleanupSessions
}

// EvaluateOptions controls evaluation behavior.
type EvaluateOptions struct {
	DeleteWorkspace bool
	// CleanupSessions is the flag value; CleanupSessionsSet records whether the
	// flag was given at all, so an explicit false can override the config.
	CleanupSessions    bool
	CleanupSessionsSet bool
	OutputDir          string
	WorkspaceDir       string
	Iteration          int
	Formats            []string
	Observer           evaluator.ProgressObserver
	TaskObserver       evaluator.TaskObserver
	IterationObserver  IterationObserver
}

// ExecutionPlan contains the immutable invocation metadata and expanded tasks.
type ExecutionPlan struct {
	SkillDir     string
	SkillName    string
	ReportName   string
	WorkspaceDir string
	CaseCount    int
	TaskPlan     evaluator.Plan
}

// Runner coordinates eval execution end-to-end.
type Runner struct {
	evalCfg  *config.EvalConfig
	loader   *config.Loader
	resolver *credential.Resolver

	runnerConfig credential.ResolvedAgentConfig

	workspace *report.IterationWorkspace
	now       func() time.Time
}

// NewRunner creates a new Runner with the given eval config and loader.
func NewRunner(evalCfg *config.EvalConfig, loader *config.Loader, resolver *credential.Resolver, runnerConfig credential.ResolvedAgentConfig) *Runner {
	return &Runner{
		evalCfg:      evalCfg,
		loader:       loader,
		resolver:     resolver,
		runnerConfig: runnerConfig,
		now:          time.Now,
	}
}

// InitWorkspace initializes the iteration workspace for artifact output.
func (r *Runner) InitWorkspace(outputDir, skillName string, iteration int) error {
	return r.setupWorkspace(context.TODO(), outputDir, skillName, iteration)
}

func (r *Runner) setupWorkspace(ctx context.Context, outputDir, skillName string, iteration int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ws, err := report.NewIterationWorkspace(outputDir, skillName, iteration)
	if err != nil {
		return fmt.Errorf("failed to create iteration workspace: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := report.RemoveStability(outputDir); err != nil {
		return fmt.Errorf("failed to invalidate stale stability summary: %w", err)
	}
	if err := os.RemoveAll(ws.IterationDir()); err != nil {
		return fmt.Errorf("failed to clean iteration workspace: %w", err)
	}
	r.workspace = ws
	logging.DebugContextf(ctx, "Runner: iteration workspace: %s", ws.IterationDir())
	return nil
}

// Workspace returns the iteration workspace (nil if not initialized).
func (r *Runner) Workspace() *report.IterationWorkspace {
	return r.workspace
}

// BuildExecutionPlan resolves workspace metadata and expands all invocation tasks.
func (r *Runner) BuildExecutionPlan(cases []*config.CaseConfig, opts EvaluateOptions) ExecutionPlan {
	skillDir := r.loader.SkillDir()
	cleanDir, _ := filepath.Abs(filepath.Clean(skillDir))
	skillName := filepath.Base(cleanDir)
	if skillName == "." {
		cwd, _ := os.Getwd()
		skillName = filepath.Base(cwd)
	}
	// reportName is the identity shown in reports (result.json, benchmark,
	// JUnit, HTML). It prefers the authoritative `name` from SKILL.md
	// frontmatter and falls back to the directory basename (skillName) when
	// SKILL.md is missing or declares no name. The dir-based skillName is kept
	// for the workspace layout below so existing paths are unaffected.
	reportName := skillName
	if name, ok := r.loader.SkillName(); ok {
		reportName = name
	}
	workspaceDir := opts.OutputDir
	if workspaceDir == "" {
		// Default workspace sits alongside the skill directory, not inside it,
		// matching the Anthropic eval layout (<skill>/ and <skill>-workspace/ as siblings).
		workspaceDir = filepath.Join(filepath.Dir(cleanDir), skillName+"-workspace")
	}
	runCount := opts.Iteration
	startIteration := 1
	if runCount <= 0 {
		// Auto-detect: find the next available iteration number in the workspace.
		runCount = 1
		startIteration = nextIterationNumber(workspaceDir)
	}
	return ExecutionPlan{
		SkillDir:     skillDir,
		SkillName:    skillName,
		ReportName:   reportName,
		WorkspaceDir: workspaceDir,
		CaseCount:    len(cases),
		TaskPlan: evaluator.BuildPlan(
			cases,
			startIteration,
			runCount,
			PlanConfigurations(r.evalCfg),
		),
	}
}

// PlanConfigurations lists the configurations each case runs under. A
// benchmark adds the run without the evaluated skill.
func PlanConfigurations(evalCfg *config.EvalConfig) []string {
	configurations := []string{evaluator.ConfigurationWithSkill}
	if evalCfg.Benchmark.Enabled {
		configurations = append(configurations, evaluator.ConfigurationWithoutSkill)
	}
	return configurations
}

// Evaluate runs all cases through evaluator and agent, returns results.
func (r *Runner) Evaluate(ctx context.Context, cases []*config.CaseConfig, ag agent.Agent, opts EvaluateOptions) ([]evaluator.EvalResult, error) {
	return r.EvaluatePlan(ctx, r.BuildExecutionPlan(cases, opts), ag, opts)
}

// EvaluatePlan executes a previously built invocation plan.
func (r *Runner) EvaluatePlan(ctx context.Context, plan ExecutionPlan, ag agent.Agent, opts EvaluateOptions) ([]evaluator.EvalResult, error) {
	ctx, span := observability.Tracer().Start(ctx, "runner.evaluate")
	defer span.End()
	if err := validateExternalWorkspaceOutput(plan, opts.WorkspaceDir); err != nil {
		return nil, err
	}
	span.SetAttributes(
		attribute.Int("skill_up.cases.count", plan.CaseCount),
		attribute.String("skill_up.engine", ag.Name()),
	)

	runCount := len(plan.TaskPlan.Iterations)
	span.SetAttributes(
		attribute.Int("skill_up.iteration.start", plan.TaskPlan.StartIteration),
		attribute.Int("skill_up.iteration.count", runCount),
	)
	allResults := make([]evaluator.EvalResult, 0, plan.TaskPlan.TaskTotal)
	for _, iteration := range plan.TaskPlan.Iterations {
		if err := ctx.Err(); err != nil {
			return allResults, err
		}
		iterationStartTime := r.now()
		runNumber := iteration.Number
		if err := r.setupWorkspace(ctx, plan.WorkspaceDir, plan.SkillName, runNumber); err != nil {
			return allResults, fmt.Errorf("failed to init workspace for run %d: %w", runNumber, err)
		}
		if opts.IterationObserver != nil {
			opts.IterationObserver.OnIterationStart(ctx, iteration)
		}

		if runCount == 1 {
			logging.DebugContextf(ctx, "Runner: running %d case(s) with agent %s", plan.CaseCount, ag.Name())
		} else {
			logging.DebugContextf(ctx, "Runner: running %d case(s) with agent %s (run %d/%d)", plan.CaseCount, ag.Name(), runNumber, runCount)
		}
		logging.DebugContextf(ctx, "Runner: benchmark=%t concurrency=%d output_dir=%s iteration=%d", r.evalCfg.Benchmark.Enabled, r.evalCfg.Cases.Parallelism, plan.WorkspaceDir, runNumber)

		ev := newEvaluator(evaluator.EvalOptions{
			SkillName:       plan.ReportName,
			SkillDir:        plan.SkillDir,
			EvalCfg:         r.evalCfg,
			Loader:          r.loader,
			Resolver:        r.resolver,
			Agent:           ag,
			RunnerConfig:    r.runnerConfig,
			OutputDir:       r.workspace.IterationDir(),
			WorkspaceDir:    opts.WorkspaceDir,
			Concurrency:     r.evalCfg.Cases.Parallelism,
			DeleteWorkspace: opts.DeleteWorkspace,
			CleanupSessions: cleanupSessionsEnabled(opts, r.evalCfg),
			WithBaseline:    r.evalCfg.Benchmark.Enabled,
			Observer:        opts.Observer,
			TaskObserver:    opts.TaskObserver,
		})

		results, err := ev.EvaluatePlan(ctx, iteration.Tasks)
		if err != nil {
			return allResults, err
		}
		if err := ctx.Err(); err != nil {
			return allResults, err
		}
		if opts.IterationObserver != nil {
			opts.IterationObserver.OnIterationComplete(ctx, iteration, results)
		}
		allResults = append(allResults, results...)
		iterationEndTime := r.now()

		if err := r.WriteResults(ctx, results, plan.ReportName, plan.SkillDir, runNumber, opts.Formats, iterationStartTime, iterationEndTime); err != nil {
			logging.WarnContextf(ctx, "Runner: failed to write results for run %d: %v", runNumber, err)
		}
	}
	if runCount > 1 {
		summaries := buildIterationStabilitySummaries(allResults)
		printIterationStabilitySummary(summaries)
		if err := writeStabilityArtifact(plan.WorkspaceDir, plan.ReportName, runCount, summaries); err != nil {
			logging.WarnContextf(ctx, "Runner: failed to write stability.json: %v", err)
		}
	}
	return allResults, nil
}

func validateExternalWorkspaceOutput(plan ExecutionPlan, externalWorkspace string) error {
	if externalWorkspace == "" {
		return nil
	}
	workspacePath, err := canonicalizePotentialPath(externalWorkspace)
	if err != nil {
		return fmt.Errorf("resolve external workspace: %w", err)
	}
	for _, iteration := range plan.TaskPlan.Iterations {
		iterationPath, err := canonicalizePotentialPath(filepath.Join(plan.WorkspaceDir, fmt.Sprintf("iteration-%d", iteration.Number)))
		if err != nil {
			return fmt.Errorf("resolve report directory for iteration %d: %w", iteration.Number, err)
		}
		if pathsOverlap(workspacePath, iterationPath) {
			return fmt.Errorf("report directory for iteration %d overlaps external workspace %q; choose an --output-dir outside --workspace", iteration.Number, externalWorkspace)
		}
	}
	return nil
}

func canonicalizePotentialPath(path string) (string, error) {
	absolutePath, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	current := absolutePath
	missing := make([]string, 0)
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, resolveErr := filepath.EvalSymlinks(current)
			if resolveErr != nil {
				return "", resolveErr
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", fmt.Errorf("no existing ancestor for %q", path)
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func pathsOverlap(left, right string) bool {
	return pathContains(left, right) || pathContains(right, left) ||
		pathContainsByIdentity(left, right) || pathContainsByIdentity(right, left)
}

func pathContains(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	if err != nil || filepath.IsAbs(relative) {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func pathContainsByIdentity(parent, child string) bool {
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return false
	}
	for current := filepath.Clean(child); ; current = filepath.Dir(current) {
		if info, statErr := os.Stat(current); statErr == nil && os.SameFile(parentInfo, info) {
			return true
		}
		next := filepath.Dir(current)
		if next == current {
			return false
		}
	}
}

type stabilityCaseSummary struct {
	caseID string
	trials int
	counts map[string]int
}

func printIterationStabilitySummary(summaries []stabilityCaseSummary) {
	if len(summaries) == 0 {
		return
	}

	ui.Blank()
	ui.Status("INFO", "Iteration stability summary:")
	for _, summary := range summaries {
		ui.Status("", "  "+formatIterationStabilitySummary(summary))
	}
}

// writeStabilityArtifact persists the per-case k/n counts next to the
// iteration directories, so a later compare run can read them from disk
// instead of re-deriving them from a terminal summary.
func writeStabilityArtifact(rootDir, skillName string, iterations int, summaries []stabilityCaseSummary) error {
	cases := make([]report.StabilityCase, 0, len(summaries))
	for _, summary := range summaries {
		statusCounts := make(map[string]int, len(summary.counts))
		maps.Copy(statusCounts, summary.counts)
		cases = append(cases, report.StabilityCase{
			CaseID:       summary.caseID,
			Passes:       summary.counts[string(judge.StatusPass)],
			Trials:       summary.trials,
			StatusCounts: statusCounts,
		})
	}

	return report.WriteStability(rootDir, &report.StabilitySummary{
		SchemaVersion: report.StabilitySchemaVersion,
		SkillName:     skillName,
		Iterations:    iterations,
		Cases:         cases,
	})
}

func buildIterationStabilitySummaries(results []evaluator.EvalResult) []stabilityCaseSummary {
	byCase := make(map[string]*stabilityCaseSummary)
	order := make([]string, 0)
	for _, result := range results {
		if result.Configuration != "" && result.Configuration != "with_skill" {
			continue
		}
		summary, ok := byCase[result.CaseID]
		if !ok {
			summary = &stabilityCaseSummary{
				caseID: result.CaseID,
				counts: make(map[string]int),
			}
			byCase[result.CaseID] = summary
			order = append(order, result.CaseID)
		}
		summary.trials++
		summary.counts[string(result.Status)]++
	}

	summaries := make([]stabilityCaseSummary, 0, len(order))
	for _, caseID := range order {
		summaries = append(summaries, *byCase[caseID])
	}
	return summaries
}

func formatIterationStabilitySummary(summary stabilityCaseSummary) string {
	parts := []string{fmt.Sprintf("%s: %d trials", summary.caseID, summary.trials)}
	seen := make(map[string]struct{})
	for _, status := range []string{"PASS", "FAIL", "ERROR", "SKIP"} {
		seen[status] = struct{}{}
		if count := summary.counts[status]; count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", count, status))
		}
	}
	for _, status := range remainingStatuses(summary.counts, seen) {
		parts = append(parts, fmt.Sprintf("%d %s", summary.counts[status], status))
	}

	line := strings.Join(parts, ", ")
	if len(summary.counts) > 1 {
		line += " -> flaky"
	}
	return line
}

func remainingStatuses(counts map[string]int, seen map[string]struct{}) []string {
	statuses := make([]string, 0)
	for status, count := range counts {
		if count == 0 {
			continue
		}
		if _, ok := seen[status]; ok {
			continue
		}
		statuses = append(statuses, status)
	}
	sort.Strings(statuses)
	return statuses
}

// caseResults groups with_skill and without_skill results for a single case.
type caseResults struct {
	withSkill    *evaluator.EvalResult
	withoutSkill *evaluator.EvalResult
}

// WriteResults writes one run's evaluation results to the current iteration workspace.
// formats specifies which report formats to generate in addition to result.json (always written).
// Supported values: "json" (no-op, result.json suffices), "junit", "html".
func (r *Runner) WriteResults(ctx context.Context, results []evaluator.EvalResult, skillName, skillPath string, runNumber int, formats []string, startTime, endTime time.Time) error {
	if r.workspace == nil {
		return errors.New("workspace not initialized; call InitWorkspace first")
	}

	ws := r.workspace

	caseIDs := indexCaseResults(results)
	if err := ensureCaseDirs(ws, results, caseIDs); err != nil {
		return err
	}

	grouped := groupResultsByCase(results)

	withSkillRuns, withoutSkillRuns, err := r.writeGroupedCaseArtifacts(ws, grouped, caseIDs, runNumber)
	if err != nil {
		return err
	}

	bm := report.ComputeAnthropicBenchmark(skillName, skillPath, withSkillRuns, withoutSkillRuns)
	if err := ws.WriteBenchmark(bm); err != nil {
		return fmt.Errorf("failed to write benchmark.json: %w", err)
	}
	if err := ws.WriteBenchmarkMD(bm); err != nil {
		return fmt.Errorf("failed to write benchmark.md: %w", err)
	}

	input := buildReportInput(skillName, grouped, caseIDs, startTime, endTime, r.evalCfg, r.runnerConfig)

	// result.json is always written as the raw evaluation data source.
	resultJSON, err := json.MarshalIndent(input, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal result.json: %w", err)
	}
	if err := ws.WriteFile("result.json", append(resultJSON, '\n')); err != nil {
		return fmt.Errorf("failed to write result.json: %w", err)
	}

	if err := writeFormattedReports(ctx, ws.IterationDir(), formats, input); err != nil {
		return err
	}

	ui.Blank()
	ui.Step("📊", "Generating reports...")
	logging.DebugContextf(ctx, "Runner: results written to %s", ws.IterationDir())
	ui.Statusf("✅", "Reports saved to %s", ws.IterationDir())
	return nil
}

// indexCaseResults returns the unique case IDs in their first-seen order.
func indexCaseResults(results []evaluator.EvalResult) []string {
	seen := make(map[string]struct{}, len(results))
	caseIDs := make([]string, 0, len(results))
	for _, res := range results {
		if _, ok := seen[res.CaseID]; ok {
			continue
		}
		seen[res.CaseID] = struct{}{}
		caseIDs = append(caseIDs, res.CaseID)
	}
	return caseIDs
}

// hasBaselineConfiguration reports whether any result belongs to the
// "without_skill" baseline configuration, which selects the workspace layout
// that includes a baseline subtree.
func hasBaselineConfiguration(results []evaluator.EvalResult) bool {
	for _, res := range results {
		if res.Configuration == "without_skill" {
			return true
		}
	}
	return false
}

// ensureCaseDirs creates the per-case workspace subdirectories, dispatching to
// the baseline layout when any result represents the baseline configuration.
func ensureCaseDirs(ws *report.IterationWorkspace, results []evaluator.EvalResult, caseIDs []string) error {
	var err error
	if hasBaselineConfiguration(results) {
		err = ws.EnsureDirsWithBaseline(caseIDs)
	} else {
		err = ws.EnsureDirs(caseIDs)
	}
	if err != nil {
		return fmt.Errorf("failed to create directories: %w", err)
	}
	return nil
}

// groupResultsByCase splits a flat result slice into a per-case bucket holding
// at most one with-skill and one without-skill result.
func groupResultsByCase(results []evaluator.EvalResult) map[string]*caseResults {
	grouped := make(map[string]*caseResults)
	for i := range results {
		res := &results[i]
		if _, ok := grouped[res.CaseID]; !ok {
			grouped[res.CaseID] = &caseResults{}
		}
		if res.Configuration == "without_skill" {
			grouped[res.CaseID].withoutSkill = res
		} else {
			grouped[res.CaseID].withSkill = res
		}
	}
	return grouped
}

// writeGroupedCaseArtifacts persists the per-case artifacts for each
// configuration and accumulates the matching benchmark runs in case-id order.
func (r *Runner) writeGroupedCaseArtifacts(ws *report.IterationWorkspace, grouped map[string]*caseResults, caseIDs []string, runNumber int) (withSkillRuns, withoutSkillRuns []report.BenchmarkRun, err error) { //nolint:revive,nonamedreturns // named returns required by revive confusing-results
	for _, caseID := range caseIDs {
		cr := grouped[caseID]
		if cr.withSkill != nil {
			if writeErr := r.writeCaseArtifacts(ws, cr.withSkill, "with_skill"); writeErr != nil {
				return nil, nil, fmt.Errorf("failed to write with_skill artifacts for %s: %w", caseID, writeErr)
			}
			withSkillRuns = append(withSkillRuns, resultToBenchmarkRun(cr.withSkill, runNumber))
		}
		if cr.withoutSkill != nil {
			if writeErr := r.writeCaseArtifacts(ws, cr.withoutSkill, "without_skill"); writeErr != nil {
				return nil, nil, fmt.Errorf("failed to write without_skill artifacts for %s: %w", caseID, writeErr)
			}
			withoutSkillRuns = append(withoutSkillRuns, resultToBenchmarkRun(cr.withoutSkill, runNumber))
		}
		if writeErr := ws.WriteEvalMeta(caseID, caseEvalMetadata(cr)); writeErr != nil {
			return nil, nil, fmt.Errorf("failed to write eval metadata for %s: %w", caseID, writeErr)
		}
	}
	return withSkillRuns, withoutSkillRuns, nil
}

// writeFormattedReports generates report files for each requested format.
// Note: result.json is always written by the caller as the raw data source;
// "json" here additionally produces report.json for consistency with other formats.
func writeFormattedReports(ctx context.Context, iterDir string, formats []string, input report.Input) error {
	for _, format := range formats {
		switch format {
		case "json":
			reporter := &report.JSONReporter{OutputPath: filepath.Join(iterDir, "report.json")}
			if err := reporter.Write(ctx, input); err != nil {
				return fmt.Errorf("write json report: %w", err)
			}
		case "junit":
			reporter := &report.JUnitReporter{OutputPath: filepath.Join(iterDir, "report.xml")}
			if err := reporter.Write(ctx, input); err != nil {
				return fmt.Errorf("write junit report: %w", err)
			}
		case "html":
			reporter := &report.HTMLReporter{OutputPath: filepath.Join(iterDir, "report.html")}
			if err := reporter.Write(ctx, input); err != nil {
				return fmt.Errorf("write html report: %w", err)
			}
		default:
			return fmt.Errorf("unsupported report format %q (supported: json, junit, html)", format)
		}
	}
	return nil
}

func (r *Runner) writeCaseArtifacts(ws *report.IterationWorkspace, res *evaluator.EvalResult, cfgName string) error {
	if err := ws.WriteResponse(res.CaseID, cfgName, responseContent(res)); err != nil {
		return err
	}

	if res.Grading != nil {
		grading := report.ConvertToAnthropicGrading(res.Grading)
		if err := ws.WriteGrading(res.CaseID, cfgName, grading); err != nil {
			return err
		}
	}
	if len(res.JudgeResults) > 0 || res.Execution != nil || res.Metrics != nil {
		strategy := res.AggregationStrategy
		if strategy == "" {
			strategy = judge.DefaultOutcomeAggregator().Strategy()
		}
		grouped := &report.GroupedEvaluation{
			Version:      1,
			Gates:        res.ExpectResult,
			JudgeResults: res.JudgeResults,
			Execution:    res.Execution,
			Metrics:      res.Metrics,
			Aggregation: report.GroupAggregation{
				Strategy:   strategy,
				Status:     res.Status,
				Completion: res.GroupCompletion,
				Cause:      res.GroupCause,
			},
		}
		if err := ws.WriteEvaluation(res.CaseID, cfgName, grouped); err != nil {
			return err
		}
	}

	return nil
}

// caseEvalMetadata returns the metadata for a case's shared eval_metadata.json.
// A run that errors before grading has no assertions, so the baseline must not
// replace the ones the with_skill run recorded.
func caseEvalMetadata(cr *caseResults) *report.EvalMetadata {
	if cr.withoutSkill != nil {
		meta := resultEvalMetadata(cr.withoutSkill)
		if len(meta.Assertions) > 0 || cr.withSkill == nil {
			return meta
		}
	}
	return resultEvalMetadata(cr.withSkill)
}

func resultEvalMetadata(res *evaluator.EvalResult) *report.EvalMetadata {
	var assertions []string
	if res.Grading != nil {
		for _, a := range res.Grading.AssertionResults {
			assertions = append(assertions, a.Text)
		}
	}
	return &report.EvalMetadata{
		EvalName:   res.CaseName,
		Prompt:     res.Prompt,
		Assertions: assertions,
	}
}

func resultToBenchmarkRun(res *evaluator.EvalResult, runNumber int) report.BenchmarkRun {
	var passRate float64
	var passed, failed, total, runErrors int
	var expectations []report.AnthropicExpectation

	if res.Status == judge.StatusError {
		runErrors = 1
	}

	if res.Grading != nil {
		passRate = res.Grading.Summary.PassRate
		passed = res.Grading.Summary.Passed
		failed = res.Grading.Summary.Failed
		total = res.Grading.Summary.Total

		for _, a := range res.Grading.AssertionResults {
			expectations = append(expectations, report.AnthropicExpectation{
				Text:     a.Text,
				Passed:   a.Passed,
				Skipped:  a.Skipped,
				Evidence: a.Evidence,
			})
		}
	}

	return report.BenchmarkRun{
		EvalName:      res.CaseName,
		CaseID:        res.CaseID,
		Configuration: res.Configuration,
		RunNumber:     runNumber,
		Result: report.BenchmarkRunResult{
			PassRate:    passRate,
			Passed:      passed,
			Failed:      failed,
			Total:       total,
			TimeSeconds: float64(res.DurationMs) / 1000.0,
			Tokens:      res.InputTokens + res.OutputTokens,
			Errors:      runErrors,
		},
		Expectations: expectations,
	}
}

func buildReportInput(
	skillName string,
	grouped map[string]*caseResults,
	caseIDs []string,
	startTime, endTime time.Time,
	evalCfg *config.EvalConfig,
	resolved credential.ResolvedAgentConfig,
) report.Input {
	if resolved.Engine == "" {
		resolved = credential.ResolvedAgentConfig{
			Role:     credential.AgentRoleRunner,
			Engine:   evalCfg.Engine.Name,
			Version:  evalCfg.Engine.Version,
			Provider: evalCfg.Engine.Model.Provider,
			Model:    evalCfg.Engine.Model.Name,
			BaseURL:  evalCfg.Engine.Model.BaseURL,
			Kwargs:   evalCfg.Engine.Kwargs,
		}
	}
	resolved = agent.ResolveAdapterConfig(resolved, nil)
	requested := &report.AgentConfiguration{
		Role:     string(resolved.Role),
		Engine:   resolved.Engine,
		Protocol: resolved.Protocol,
		Provider: resolved.Provider,
		Model:    resolved.Model,
		Version:  resolved.Version,
	}
	applied := &report.AgentConfiguration{
		Role:     string(resolved.Role),
		Engine:   resolved.Engine,
		Protocol: resolved.Protocol,
		Provider: resolved.AppliedProvider,
		Model:    resolved.AppliedModel,
		Version:  resolved.AppliedVersion,
	}
	// Keep the legacy top-level model_name requested-value semantics for report
	// compatibility. Consumers that need invocation identity should use the
	// explicit applied_configuration object. Runtime identity is recorded only
	// when an agent explicitly reports it.
	modelName := resolved.Model
	if resolved.Provider != "" && modelName != "" {
		modelName = resolved.Provider + "/" + modelName
	}
	input := report.Input{
		SkillName:              skillName,
		SchemaVersion:          evalCfg.SchemaVersion,
		EngineName:             resolved.Engine,
		ModelName:              modelName,
		RequestedConfiguration: requested,
		AppliedConfiguration:   applied,
		StartTime:              startTime,
		EndTime:                endTime,
	}
	var tokenUsage *tokenusage.Report

	for _, caseID := range caseIDs {
		cr := grouped[caseID]
		if cr.withSkill != nil {
			caseResult := evalResultToCaseResult(cr.withSkill)
			input.CaseResults = append(input.CaseResults, caseResult)
			input.TotalTokens += caseResult.InputTokens + caseResult.OutputTokens
			input.JudgeTokens += caseResult.JudgeInputTokens + caseResult.JudgeOutputTokens
			tokenUsage = tokenusage.MergeReports(tokenUsage, caseResult.TokenUsage)
		}
		if cr.withoutSkill != nil {
			caseResult := evalResultToCaseResult(cr.withoutSkill)
			input.CaseResults = append(input.CaseResults, caseResult)
			input.TotalTokens += caseResult.InputTokens + caseResult.OutputTokens
			input.JudgeTokens += caseResult.JudgeInputTokens + caseResult.JudgeOutputTokens
			tokenUsage = tokenusage.MergeReports(tokenUsage, caseResult.TokenUsage)
		}
	}
	input.OverallTokens = input.TotalTokens + input.JudgeTokens
	input.TokenUsage = tokenUsage
	input.ObservedConfiguration = observedRunnerConfiguration(grouped, caseIDs)

	return input
}

// observedRunnerConfiguration returns each run-level field only when every
// executed runner session explicitly reported the same non-empty value. A
// missing or mixed field cannot safely describe the entire run.
func observedRunnerConfiguration(grouped map[string]*caseResults, caseIDs []string) *report.AgentConfiguration {
	var sessions []*agent.SessionResult
	for _, caseID := range caseIDs {
		results := grouped[caseID]
		if results == nil {
			continue
		}
		for _, result := range []*evaluator.EvalResult{results.withSkill, results.withoutSkill} {
			if result == nil {
				continue
			}
			sessions = append(sessions, result.SessionResult)
		}
	}
	if len(sessions) == 0 {
		return nil
	}
	unanimous := func(value func(*agent.SessionResult) string) string {
		observed := ""
		for _, session := range sessions {
			if session == nil || value(session) == "" {
				return ""
			}
			if observed == "" {
				observed = value(session)
				continue
			}
			if value(session) != observed {
				return ""
			}
		}
		return observed
	}
	configuration := &report.AgentConfiguration{
		Model:   unanimous(func(session *agent.SessionResult) string { return session.Model }),
		Version: unanimous(func(session *agent.SessionResult) string { return session.Version }),
	}
	if configuration.Model == "" && configuration.Version == "" {
		return nil
	}
	return configuration
}

func evalResultToCaseResult(res *evaluator.EvalResult) report.CaseResult {
	cr := report.CaseResult{
		CaseID:          res.CaseID,
		Title:           res.CaseName,
		Status:          res.Status,
		DurationMs:      res.DurationMs,
		Turns:           res.Turns,
		InputTokens:     res.InputTokens,
		OutputTokens:    res.OutputTokens,
		Grading:         res.Grading,
		Gates:           res.ExpectResult,
		JudgeResults:    res.JudgeResults,
		Execution:       res.Execution,
		Metrics:         res.Metrics,
		JudgeSkills:     res.JudgeSkills,
		Configuration:   res.Configuration,
		Prompt:          res.Prompt,
		Response:        responseContent(res),
		ObservedModel:   res.Model,
		ObservedVersion: res.Version,
		TurnResults:     evalTurnResultsToReport(res.TurnResults),
		TokenUsage:      res.TokenUsage,
	}
	// A multi-turn case keeps engine measurements on the turn that reported
	// them; only a single-turn case carries them on the case itself.
	if res.SessionResult != nil && len(res.TurnResults) == 0 {
		cr.EngineMeasurements = res.Measurements
		cr.EngineMeasurementDiagnostics = res.MeasurementDiagnostics
	}
	judgeSession := res.JudgeSession
	if judgeSession == nil && res.Grading != nil {
		judgeSession = res.Grading.JudgeSession
	}
	if judgeSession != nil {
		cr.JudgeDurationMs = judgeSession.DurationMs
		cr.JudgeInputTokens = judgeSession.InputTokens
		cr.JudgeOutputTokens = judgeSession.OutputTokens
	}
	if res.Grading != nil {
		cr.JudgeRecovery = res.Grading.Recovery
	}
	for _, outcome := range res.JudgeResults {
		cr.JudgeDurationMs += outcome.DurationMs
		if outcome.Session != nil {
			cr.JudgeInputTokens += outcome.Session.InputTokens
			cr.JudgeOutputTokens += outcome.Session.OutputTokens
		}
	}
	if res.Error != nil {
		cr.Error = res.Error.Error()
	}
	return cr
}

func evalTurnResultsToReport(turns []evaluator.TurnResult) []report.CaseTurnResult {
	if len(turns) == 0 {
		return nil
	}
	out := make([]report.CaseTurnResult, len(turns))
	for i, tr := range turns {
		out[i] = report.CaseTurnResult{
			TurnNumber: tr.TurnNumber,
			Content:    tr.Content,
			Source:     tr.Source,
			Response:   tr.Response,
			Status:     string(tr.Status),
			Reason:     tr.Reason,
			StopReason: tr.StopReason,
		}
		if tr.SessionResult != nil {
			out[i].EngineMeasurements = tr.SessionResult.Measurements
			out[i].EngineMeasurementDiagnostics = tr.SessionResult.MeasurementDiagnostics
		}
	}
	return out
}

func responseContent(res *evaluator.EvalResult) string {
	if res == nil || res.SessionResult == nil {
		return ""
	}
	if res.FinalMessage != "" {
		return res.FinalMessage
	}
	if res.Error == nil && res.ExitCode == 0 {
		return ""
	}
	return res.Stderr
}

// nextIterationNumber scans workspaceDir for iteration-N directories and returns max(N)+1.
// Returns 1 if the directory is absent or contains no iteration dirs.
func nextIterationNumber(workspaceDir string) int {
	entries, err := os.ReadDir(workspaceDir)
	if err != nil {
		return 1
	}
	maxIter := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		var n int
		if _, err := fmt.Sscanf(name, "iteration-%d", &n); err == nil &&
			name == fmt.Sprintf("iteration-%d", n) && n > maxIter {
			maxIter = n
		}
	}
	return maxIter + 1
}
