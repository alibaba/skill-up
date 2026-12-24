// Package evaluator provides the evaluation orchestrator for skill-up.
//
// The Evaluator coordinates: agent execution → expect pre-check → judge evaluation → result collection.
// It supports both with_skill and without_skill (baseline) execution modes.
package evaluator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/mcp"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/internal/platform"
	"github.com/alibaba/skill-up/internal/redact"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/internal/tokenusage"
	"github.com/alibaba/skill-up/internal/usersimulator"
	"github.com/alibaba/skill-up/pkg/transcript"
)

var (
	sleepWithContext              = sleepContext
	agentDetectWithResolvedConfig = agent.DetectAgentWithResolvedConfig
)

const judgeTypeAgentJudge = "agent_judge"

// caseTimeoutDeadlineSource names the configuration key that arms a case-level
// deadline, so an interrupted run can point users at the knob to raise.
const caseTimeoutDeadlineSource = "case.constraints.timeout_seconds"

// ProgressObserver receives progress notifications during evaluation.
// Implementations must be safe for concurrent use.
type ProgressObserver interface {
	OnCaseStart(index, total int, caseID, title string)
	OnCaseComplete(index, total int, caseID string, status judge.Status, passRate float64)
}

// TaskObserver receives stable planned-task lifecycle notifications.
// Implementations must be safe for concurrent use.
type TaskObserver interface {
	OnTaskStart(ctx context.Context, task PlannedTask)
	OnTaskComplete(ctx context.Context, task PlannedTask, result EvalResult)
}

// EvalOptions controls evaluation behavior.
type EvalOptions struct {
	WithBaseline bool

	SkillName       string
	SkillDir        string
	OutputDir       string
	WorkspaceDir    string
	Concurrency     int
	DeleteWorkspace bool
	CleanupSessions bool
	Loader          *config.Loader
	Resolver        *credential.Resolver
	Agent           agent.Agent
	RunnerConfig    credential.ResolvedAgentConfig
	Simulator       usersimulator.Simulator

	EvalCfg      *config.EvalConfig
	Observer     ProgressObserver
	TaskObserver TaskObserver
}

// EvalResult holds the complete evaluation output for a single case execution.
type EvalResult struct {
	// SessionResult is the execution result returned by the agent.
	// It is embedded so callers can continue to access fields like
	// FinalMessage/InputTokens/Turns without mirroring them in EvalResult.
	*agent.SessionResult

	// CaseID is the unique identifier of the case.
	CaseID string

	// CaseName is the human-readable name of the case.
	CaseName string

	// Prompt is the input prompt sent to the agent.
	Prompt string

	// Status is the overall evaluation outcome (PASS, FAIL, SKIP, ERROR).
	Status judge.Status

	// TurnsTotal is the total number of turns defined in the case.
	TurnsTotal int

	// TurnResults holds per-turn outcomes for multi-turn evaluations.
	// Nil for single-turn cases.
	TurnResults []TurnResult

	// Grading is the valid judge evaluation result (nil if judge was skipped or failed).
	Grading *judge.Result

	// JudgeResults preserves each independent judge result in multi-judge cases.
	JudgeResults []JudgeOutcome

	// AggregationStrategy identifies the multi-judge policy, including gate failures.
	AggregationStrategy string

	// GroupCompletion folds the member completion states and GroupCause records why
	// the plan ended. Both are derived metadata, never another verdict. (#317)
	GroupCompletion judge.Completion
	GroupCause      judge.Cause

	// Execution and Metrics preserve the named-metric contract on single-judge
	// paths, including outcomes that have no grading result.
	Execution *judge.ExecutionMetadata `json:"execution,omitempty"`
	Metrics   *judge.MetricsEnvelope   `json:"metrics,omitempty"`

	// JudgeSession is the separate agent session used by agent_judge. It is
	// preserved even when the judge fails to produce a valid grading result.
	JudgeSession *agent.SessionResult

	// JudgeSkills records judge Skills configured for agent_judge.
	JudgeSkills []judge.SkillInfo

	// ExpectResult is the expect pre-check result (nil if no expect block).
	ExpectResult *judge.ExpectResult

	// Error holds any execution error.
	Error error

	// judgeInvoked records whether this case reached Judge.Evaluate. It is used
	// only while deriving execution metadata for configured metric slots.
	judgeStage judge.Stage

	// Configuration is "with_skill" or "without_skill".
	Configuration string

	// TokenUsage records reported token usage by role for this case attempt,
	// including usage from failed and retried attempts.
	TokenUsage *tokenusage.Report `json:"token_usage,omitempty"`

	// userSimulatorUsage carries simulator usage from the multi-turn engine to
	// the case-level token usage report.
	userSimulatorUsage []tokenusage.Entry
}

// CaseResult is an alias for EvalResult for backward compatibility with runner.
//
// Deprecated: Use EvalResult instead.
type CaseResult = EvalResult

type workspaceDiffState struct {
	enabled       bool
	baselineRev   string
	temporaryPath string
}

// Evaluator orchestrates the evaluation pipeline for test cases.
type Evaluator interface {
	EvaluateAll(ctx context.Context, cases []*config.CaseConfig) ([]EvalResult, error)
	EvaluatePlan(ctx context.Context, tasks []PlannedTask) ([]EvalResult, error)
}

// defaultEvaluator is the default implementation of Evaluator.
type defaultEvaluator struct {
	skillName    string
	skillDir     string
	outputDir    string
	workspaceDir string
	concurrency  int
	withBaseline bool

	evalCfg         *config.EvalConfig
	loader          *config.Loader
	resolver        *credential.Resolver
	ag              agent.Agent
	runnerConfig    credential.ResolvedAgentConfig
	simulator       usersimulator.Simulator
	fixtures        *fixtureRegistry
	deleteWorkspace bool
	cleanupSessions bool
	cleanupNotice   sync.Once
	observer        ProgressObserver
	taskObserver    TaskObserver
	mcpOnce         sync.Once
	mcpCfg          runtime.MCPConfig
	mcpEnv          map[string]string
	mcpErr          error
}

// NewEvaluator creates a new Evaluator with the given options.
func NewEvaluator(opts EvalOptions) Evaluator {
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = 1
	}

	evalCfg := opts.EvalCfg
	if evalCfg == nil {
		evalCfg = &config.EvalConfig{}
	}

	return &defaultEvaluator{
		skillName:       opts.SkillName,
		skillDir:        opts.SkillDir,
		outputDir:       opts.OutputDir,
		workspaceDir:    opts.WorkspaceDir,
		concurrency:     concurrency,
		withBaseline:    opts.WithBaseline,
		evalCfg:         evalCfg,
		loader:          opts.Loader,
		resolver:        opts.Resolver,
		ag:              opts.Agent,
		runnerConfig:    opts.RunnerConfig,
		simulator:       opts.Simulator,
		fixtures:        newFixtureRegistry(),
		deleteWorkspace: opts.DeleteWorkspace,
		cleanupSessions: opts.CleanupSessions,
		observer:        opts.Observer,
		taskObserver:    opts.TaskObserver,
	}
}

// EvaluateAll executes all cases through the evaluation pipeline and returns results.
func (e *defaultEvaluator) EvaluateAll(ctx context.Context, cases []*config.CaseConfig) ([]EvalResult, error) {
	configurations := []string{ConfigurationWithSkill}
	if e.withBaseline {
		configurations = append(configurations, ConfigurationWithoutSkill)
	}
	plan := BuildPlan(cases, 1, 1, configurations)
	return e.EvaluatePlan(ctx, plan.Iterations[0].Tasks)
}

// EvaluatePlan executes pre-expanded tasks through the evaluation pipeline and returns results.
func (e *defaultEvaluator) EvaluatePlan(ctx context.Context, tasks []PlannedTask) ([]EvalResult, error) {
	ctx, span := observability.Tracer().Start(ctx, "evaluator.evaluate_all")
	defer span.End()
	span.SetAttributes(
		attribute.Int("skill_up.cases.count", plannedCaseCount(tasks)),
		attribute.Int("skill_up.concurrency", e.concurrency),
		attribute.Bool("skill_up.baseline.enabled", e.withBaseline),
	)

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.ag != nil {
		if err := e.ag.CheckCredentials(ctx); err != nil {
			return nil, fmt.Errorf("agent credential check failed: %w", err)
		}
	}

	results := make([]EvalResult, len(tasks))
	sem := make(chan struct{}, e.concurrency)
	totalCases := len(tasks)

	var wg sync.WaitGroup
	scheduled := 0

scheduleTasks:
	for i, t := range tasks {
		if ctx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break scheduleTasks
		}
		// If cancellation raced with acquiring a slot, return it without
		// launching another task.
		if ctx.Err() != nil {
			<-sem
			break
		}

		caseNum := i + 1
		wg.Add(1)
		scheduled++
		go func(idx int, plannedTask PlannedTask, cn int) {
			defer wg.Done()
			defer func() { <-sem }()
			if e.observer != nil {
				e.observer.OnCaseStart(cn, totalCases, plannedTask.Case.ID, plannedTask.Case.Title)
			}
			if e.taskObserver != nil {
				e.taskObserver.OnTaskStart(ctx, plannedTask)
			}
			results[idx] = e.executeCase(ctx, plannedTask.Case, plannedTask.Configuration, nil, nil)
			if e.observer != nil {
				res := results[idx]
				passRate := float64(-1)
				if res.Grading != nil {
					passRate = res.Grading.Summary.PassRate
				}
				e.observer.OnCaseComplete(cn, totalCases, plannedTask.Case.ID, res.Status, passRate)
			}
			if e.taskObserver != nil {
				e.taskObserver.OnTaskComplete(ctx, plannedTask, results[idx])
			}
		}(i, t, caseNum)
	}
	wg.Wait()

	results = results[:scheduled]
	if err := ctx.Err(); err != nil {
		return results, err
	}
	return results, nil
}

func plannedCaseCount(tasks []PlannedTask) int {
	count := 0
	for _, task := range tasks {
		if task.Configuration == ConfigurationWithSkill {
			count++
		}
	}
	return count
}

func casePromptAndTurnsTotal(caseCfg *config.CaseConfig) (string, int) {
	prompt := caseCfg.Input.Prompt
	if prompt == "" && len(caseCfg.Input.Turns) > 0 {
		prompt = caseCfg.Input.Turns[0].Content
	}
	turnsTotal := 1
	if len(caseCfg.Input.Turns) > 0 {
		turnsTotal = len(caseCfg.Input.Turns)
	}
	return prompt, turnsTotal
}

// caseMaxTurns returns the case max-turns constraint, falling back to the
// global cases.defaults value.
func caseMaxTurns(evalCfg *config.EvalConfig, caseCfg *config.CaseConfig) int {
	if caseCfg.Constraints.MaxTurns > 0 {
		return caseCfg.Constraints.MaxTurns
	}
	return evalCfg.Cases.Defaults.MaxTurns
}

// caseTimeoutSeconds returns the case timeout constraint, falling back to the
// global cases.defaults value.
func caseTimeoutSeconds(evalCfg *config.EvalConfig, caseCfg *config.CaseConfig) int {
	if caseCfg.Constraints.TimeoutSeconds > 0 {
		return caseCfg.Constraints.TimeoutSeconds
	}
	return evalCfg.Cases.Defaults.TimeoutSeconds
}

// buildCaseMessages builds transcript messages from case input (single prompt or multi-turn).
func buildCaseMessages(caseCfg *config.CaseConfig) []transcript.Message {
	if caseCfg.Input.Prompt != "" {
		return []transcript.Message{{Role: transcript.RoleUser, Content: caseCfg.Input.Prompt, Turn: 1}}
	}
	messages := make([]transcript.Message, 0, len(caseCfg.Input.Turns))
	for i, turn := range caseCfg.Input.Turns {
		role := transcript.RoleUser
		if turn.Role != "" {
			role = transcript.Role(turn.Role)
		}
		messages = append(messages, transcript.Message{
			Role:    role,
			Content: turn.Content,
			Turn:    i + 1,
		})
	}
	return messages
}

func (e *defaultEvaluator) executeCase(ctx context.Context, caseCfg *config.CaseConfig, configName string, overrideRT runtime.Runtime, overrideAgent agent.Agent) EvalResult { //nolint:cyclop
	maxAttempts := max(e.evalCfg.Cases.RetryPolicy.MaxRetries+1, 1)

	var result EvalResult
	var retriedUsage *tokenusage.Report
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attemptCtx, cancel, timeoutSource, timeoutSec := withCaseTimeout(ctx, e.evalCfg.Cases.Defaults.TimeoutSeconds, caseCfg.Constraints.TimeoutSeconds)
		result = e.executeCaseOnce(attemptCtx, caseCfg, configName, overrideRT, overrideAgent)
		e.attachCaseTokenUsage(&result, caseCfg, configName)
		if retriedUsage != nil {
			result.TokenUsage = tokenusage.MergeReports(retriedUsage, result.TokenUsage)
		}
		if errors.Is(attemptCtx.Err(), context.DeadlineExceeded) && timeoutSource != "" {
			annotateCaseTimeoutError(&result, timeoutSource, timeoutSec)
		}
		cancel()

		retryReason, ok := retryReasonForResult(result)
		if !ok || !retryAllowed(e.evalCfg.Cases.RetryPolicy, retryReason) || attempt == maxAttempts {
			return result
		}

		logging.WarnContextf(
			ctx,
			"Runner: case %s (%s) attempt %d/%d hit %s, retrying after %s",
			caseCfg.ID,
			configName,
			attempt,
			maxAttempts,
			retryReason,
			retryBackoffDelay(attempt),
		)
		if err := sleepWithContext(ctx, retryBackoffDelay(attempt)); err != nil {
			return result
		}
		retriedUsage = result.TokenUsage
	}

	return result
}

// cleanupSessionDir removes per-workspace state an agent keeps outside the
// workspace, such as the Claude Code project directory under
// $HOME/.claude/projects. It is opt-in: nothing is deleted unless
// --cleanup-sessions or environment.cleanup_sessions asked for it, because the
// sessions are user-visible history that today survives an evaluation.
//
// --no-delete wins over the request, and every reason a requested cleanup did
// not run is announced once. A failure is logged, never fatal: the case result
// is already decided at this point.
func (e *defaultEvaluator) cleanupSessionDir(ctx context.Context, ag agent.Agent, rt runtime.Runtime) {
	if !e.cleanupSessions {
		return
	}
	if !e.deleteWorkspace {
		e.announceCleanupSkip(ctx, "--no-delete keeps both the workspace and its sessions")
		return
	}
	// DeleteWorkspace only says the evaluator asked. A runtime handed a
	// workspace it does not own preserves it, and the project directory has to
	// survive with it.
	if owner, ok := rt.(runtime.WorkspaceOwner); ok && !owner.OwnsWorkspace() {
		e.announceCleanupSkip(ctx, "the workspace is externally owned and preserved")
		return
	}
	cleaner, ok := ag.(agent.SessionDirCleaner)
	if !ok {
		e.announceCleanupSkip(ctx, fmt.Sprintf("agent %q does not support it", ag.Name()))
		return
	}
	if err := cleaner.CleanupSessionDir(context.WithoutCancel(ctx), rt); err != nil {
		logging.WarnContextf(ctx, "session cleanup failed: %v", err)
	}
}

// announceCleanupSkip reports a skipped cleanup once per evaluator rather than
// once per case; the reason is the same for every case in a run.
func (e *defaultEvaluator) announceCleanupSkip(ctx context.Context, reason string) {
	e.cleanupNotice.Do(func() {
		logging.WarnContextf(ctx, "session cleanup requested but not run: %s", reason)
	})
}

func (e *defaultEvaluator) executeCaseOnce(ctx context.Context, caseCfg *config.CaseConfig, configName string, overrideRT runtime.Runtime, overrideAgent agent.Agent) EvalResult { //nolint:cyclop,gocyclo,funlen // orchestrates the full case lifecycle (runtime prep → agent run → judge → finalize); splitting further would obscure the linear flow
	ctx, span := observability.Tracer().Start(ctx, "evaluator.case")
	defer span.End()
	span.SetAttributes(
		attribute.String("skill_up.case.id", caseCfg.ID),
		attribute.String("skill_up.case.configuration", configName),
	)
	ctx = observability.ContextWithAgentAttributes(ctx, map[string]string{
		"skill_up.case.id":            caseCfg.ID,
		"skill_up.case.configuration": configName,
	})

	startTime := time.Now()

	prompt, turnsTotal := casePromptAndTurnsTotal(caseCfg)
	messages := buildCaseMessages(caseCfg)

	result := EvalResult{
		CaseID:        caseCfg.ID,
		CaseName:      caseCfg.Title,
		Configuration: configName,
		Prompt:        prompt,
		SessionResult: &agent.SessionResult{},
		TurnsTotal:    turnsTotal,
	}
	defer func() {
		status := string(result.Status)
		if status == "" {
			status = "UNKNOWN"
		}
		durationMs := result.DurationMs
		if durationMs == 0 {
			durationMs = time.Since(startTime).Milliseconds()
		}
		observability.RecordCaseCompleted(ctx, e.evalCfg.Engine.Name, status, durationMs)
		span.SetAttributes(attribute.String("skill_up.case.status", status))
	}()

	runAgent := e.ag
	if overrideAgent != nil {
		runAgent = overrideAgent
	}

	var (
		rt          runtime.Runtime
		observation agent.RuntimeObservation
	)
	if overrideRT != nil {
		rt = overrideRT
		rt.MergeEnv(map[string]string{runtime.VariantEnvName: configName})
		var err error
		observation, err = agent.Preflight(ctx, rt, runAgent)
		if err != nil {
			result.Status = judge.StatusError
			result.Error = fmt.Errorf("agent %s preflight failed: %w", runAgent.Name(), err)
			result.Configuration = configName
			e.recordSkippedJudgesForCase(ctx, err, &result, caseCfg, "agent_execution_failed")
			return result
		}
	} else {
		var err error
		rt, observation, err = e.prepareRuntimeForCase(ctx, caseCfg, configName, runAgent)
		if err != nil {
			result.Status = judge.StatusError
			result.Error = err
			result.Configuration = configName
			e.recordSkippedJudgesForCase(ctx, err, &result, caseCfg, "agent_execution_failed")
			return result
		}
		defer func() {
			e.cleanupSessionDir(ctx, runAgent, rt)
			agent.ReleaseRuntime(runAgent, rt)
			_ = rt.Close()
		}()
	}

	logging.DebugContextf(ctx, "Runner: case %s (%s): %s", caseCfg.ID, configName, caseCfg.Title)

	judgeCfg := judge.MergeJudgeConfig(e.evalCfg.Judge, caseCfg.Judge)
	judgePlan, planErr := config.ResolveJudgePlan(e.evalCfg, caseCfg)
	if planErr != nil {
		result.Status, result.Error = judge.StatusError, planErr
		return result
	}
	if err := e.validateJudgePlan(ctx, judgePlan, &result); err != nil {
		result.Status, result.Error = judge.StatusError, err
		return result
	}

	// Multi-turn branch: delegate to dedicated engine when the case defines
	// input.turns AND the agent supports session resumption. Agents that do
	// not implement SessionResumer fall through to the existing single-shot
	// path (all messages in one Run call), with an explicit warning.
	if len(caseCfg.Input.Turns) > 0 || caseCfg.UserSimulator != nil {
		if _, ok := runAgent.(agent.SessionResumer); ok {
			artifactDir := e.prepareOutputDir(ctx, configName, caseCfg.ID, "agent/run")
			agentExecOpts := e.caseAgentExecOptions(caseCfg, configName, artifactDir)
			multiTurnResult := e.executeMultiTurnCase(ctx, rt, caseCfg, configName, runAgent, agentExecOpts, startTime, judgeCfg, &result)
			multiTurnResult.Version = observation.Version
			// Same rule as the single-shot path: the deferred telemetry reads this
			// record, so the multi-turn verdict has to land on it.
			result = multiTurnResult
			return result
		}
		if caseCfg.UserSimulator != nil {
			recordSkippedJudges(ctx, nil, &result, judgePlan, "session_resumption_unsupported")
			result.Status = judge.StatusError
			result.Error = fmt.Errorf("agent %s does not support session resumption required by user simulation", runAgent.Name())
			result.Configuration = configName
			return result
		}
		logging.WarnContextf(
			ctx,
			"Evaluator: case %s defines input.turns but agent %s does not support session resumption; falling back to a single batch prompt",
			caseCfg.ID,
			runAgent.Name(),
		)
	}

	var cleanupArtifacts func()
	finalizeArtifacts := func(*agent.SessionResult) {}
	if judgePlanNeedsWorkspaceDiff(judgePlan) {
		cleanupArtifacts, finalizeArtifacts = e.prepareWorkspaceArtifacts(ctx, rt, caseCfg)
		defer cleanupArtifacts()
	}

	agentArtifactDir := e.prepareOutputDir(ctx, configName, caseCfg.ID, "agent/run")
	agentCtx := observability.ContextWithConfiguredAgentSpanAttributes(ctx, nil)
	agentCtx, agentSpan := startAgentRunSpan(agentCtx)
	agentSpan.SetAttributes(
		attribute.String("skill_up.case.id", caseCfg.ID),
		attribute.String("skill_up.case.configuration", configName),
		attribute.String("skill_up.engine", runAgent.Name()),
	)
	if observability.LinkedTraceTopologyEnabled() {
		logging.DebugContextf(agentCtx, "Evaluator: linked agent trace started for case %s (%s)", caseCfg.ID, configName)
	}
	agentExecOpts := e.caseAgentExecOptions(caseCfg, configName, agentArtifactDir)
	sessionResult, execErr := runAgent.Run(agentCtx, rt, agentExecOpts, messages)
	agentSpan.End()
	finalizeArtifacts(sessionResult)
	result.SessionResult = normalizeSessionResult(sessionResult)
	result.Version = observation.Version
	if sessionResult != nil && sessionResult.Artifacts != nil && len(sessionResult.Artifacts.GeneratedFiles) > 0 {
		e.ensureArtifactsInOutputDir(ctx, rt, configName, caseCfg.ID, "agent/run", agentArtifactDir, sessionResult)
	}
	// Download glob-selected workspace artifacts unconditionally — before the
	// timeout/error early-return below and before the deferred rt.Close() — so
	// they are captured even when the agent failed or timed out.
	e.collectGlobArtifacts(ctx, rt, configName, caseCfg)
	if shouldReturn := e.handleExecutionResult(ctx, caseCfg, configName, startTime, &result, execErr); shouldReturn {
		recordSkippedJudges(ctx, execErr, &result, judgePlan, "agent_execution_failed")
		return result
	}
	// A genuine non-zero exit may still be handled by expect.exit_code or a
	// configured judge; otherwise it's just a FAIL. (handleExecutionResult
	// already converted any execErr — including ctx.DeadlineExceeded — into
	// an ERROR return above, so we're guaranteed execErr == nil here and the
	// case timeout strictly bounds agent + judge as a single budget.)
	if sessionResult != nil && sessionResult.ExitCode != 0 {
		defaultExpect := e.evalCfg.Cases.Defaults.Expect
		effectiveExpect := mergeExpectConfig(&defaultExpect, &caseCfg.Expect)
		hasExitCodeCheck := effectiveExpect.ExitCode != nil
		hasJudge := judgeCfg.Type != "" || judgePlan.Multi
		if !hasExitCodeCheck && !hasJudge {
			if result.DurationMs == 0 {
				result.DurationMs = time.Since(startTime).Milliseconds()
			}
			result.Status = judge.StatusFail
			result.Configuration = configName
			logging.DebugContextf(ctx, "Evaluator: case %s agent exited with code %d (no expect.exit_code or judge), marking FAIL", caseCfg.ID, sessionResult.ExitCode)
			return result
		}
		logging.DebugContextf(ctx, "Evaluator: case %s agent exited with code %d, proceeding to evaluation", caseCfg.ID, sessionResult.ExitCode)
	}

	finalResult := e.evaluateCaseSession(ctx, rt, caseCfg, configName, judgeCfg, turnsTotal, runAgent, sessionResult, &result)
	// The judge phase and the metric finalizer work on a copy of the case record.
	// Write the final verdict back before the deferred telemetry reads it, or the
	// case span and skill_up.case.run.count keep reporting the pre-judge status.
	result = finalResult
	return result
}

func (e *defaultEvaluator) caseAgentExecOptions(caseCfg *config.CaseConfig, configName, artifactDir string) agent.ExecOptions {
	return agent.ExecOptions{
		ArtifactDir: artifactDir,
		TimeoutSec:  caseTimeoutSeconds(e.evalCfg, caseCfg),
		AgentMetadata: &runtime.AgentMetadata{
			CaseID:   caseCfg.ID,
			Variant:  configName,
			MaxTurns: caseMaxTurns(e.evalCfg, caseCfg),
		},
	}
}

//nolint:spancheck // caller owns the returned span and must end it.
func startAgentRunSpan(ctx context.Context) (context.Context, trace.Span) {
	if observability.LinkedTraceTopologyEnabled() {
		return observability.StartLinkedRootSpan(ctx, "agent.run")
	}

	return observability.Tracer().Start(ctx, "agent.run")
}

func (e *defaultEvaluator) evaluateCaseSession(
	ctx context.Context,
	rt runtime.Runtime,
	caseCfg *config.CaseConfig,
	configName string,
	judgeCfg config.JudgeConfig,
	turnsTotal int,
	runAgent agent.Agent,
	sessionResult *agent.SessionResult,
	result *EvalResult,
) EvalResult {
	plan, planErr := config.ResolveJudgePlan(e.evalCfg, caseCfg)
	if planErr != nil {
		result.Status, result.Error = judge.StatusError, planErr
		return *result
	}
	judgeInput := judge.Input{
		CaseID:         caseCfg.ID,
		FinalMessage:   result.FinalMessage,
		ExitCode:       result.ExitCode,
		WorkspacePath:  rt.Workspace(),
		Files:          rt,
		SkillDir:       e.skillDir,
		TurnsExecuted:  result.Turns,
		TurnsTotal:     turnsTotal,
		Transcript:     sessionTranscript(sessionResult),
		WorkspaceDiff:  sessionWorkspaceDiff(sessionResult),
		GeneratedFiles: sessionGeneratedFiles(sessionResult),
		SessionResult:  sessionResult,
		TurnResults:    toJudgeTurnResults(result.TurnResults),
	}

	if failed := e.runExpectPreCheck(ctx, caseCfg, configName, judgeCfg, judgeInput, result); failed {
		recordSkippedJudges(ctx, nil, result, plan, "gate_failed")
		if plan.Multi {
			result.Grading, _ = judge.DefaultOutcomeAggregator().Aggregate(result.JudgeResults, result.Turns, turnsTotal)
			if result.Status == judge.StatusError {
				result.Grading.Status = judge.StatusError
			} else {
				result.Grading.Status = judge.StatusFail
			}
			result.GroupCompletion, result.GroupCause = foldGroupState(result.JudgeResults)
		}
		return *result
	}

	return e.runConfiguredJudges(ctx, rt, caseCfg, configName, plan, judgeCfg, turnsTotal, runAgent, judgeInput, result)
}

func (e *defaultEvaluator) runConfiguredJudges(
	ctx context.Context,
	rt runtime.Runtime,
	caseCfg *config.CaseConfig,
	configName string,
	plan config.JudgePlan,
	judgeCfg config.JudgeConfig,
	turnsTotal int,
	runAgent agent.Agent,
	judgeInput judge.Input,
	result *EvalResult,
) EvalResult {
	var expectAssertions []judge.AssertionResult
	if result.ExpectResult != nil {
		expectAssertions = result.ExpectResult.ToAssertionResults()
	}

	var finalResult EvalResult
	if plan.Multi {
		finalResult = e.runMultipleJudges(ctx, rt, caseCfg, configName, plan, turnsTotal, runAgent, judgeInput, result)
	} else {
		finalResult = e.runJudgePhase(ctx, rt, caseCfg, configName, judgeCfg, turnsTotal, runAgent, judgeInput, result, "judge/run", false)
		if len(plan.Judges) > 0 {
			finalizeJudgeMetrics(ctx, &finalResult, plan.Judges[0])
		}
	}
	if !plan.Multi && len(expectAssertions) > 0 && finalResult.Grading != nil {
		finalResult.Grading.AssertionResults = append(expectAssertions, finalResult.Grading.AssertionResults...)
		finalResult.Grading.Summary.Passed += len(expectAssertions)
		finalResult.Grading.Summary.Total += len(expectAssertions)
		if finalResult.Grading.Summary.Total > 0 {
			finalResult.Grading.Summary.PassRate = float64(finalResult.Grading.Summary.Passed) / float64(finalResult.Grading.Summary.Total)
		}
	}

	return finalResult
}

func (e *defaultEvaluator) runExpectPreCheck(
	ctx context.Context,
	caseCfg *config.CaseConfig,
	configName string,
	judgeCfg config.JudgeConfig,
	judgeInput judge.Input,
	result *EvalResult,
) bool {
	// Merge default expect with case-level expect
	defaultExpect := e.evalCfg.Cases.Defaults.Expect
	mergedExpect := mergeExpectConfig(&defaultExpect, &caseCfg.Expect)

	expectCfg := resolveExpectConfig(&mergedExpect)
	if expectCfg == nil {
		return false
	}

	expectResult := judge.CheckExpectContext(ctx, expectCfg, judgeInput)
	result.ExpectResult = expectResult
	if expectResult.Error != nil {
		result.Status = judge.StatusError
		result.Error = errors.New(*expectResult.Error)
		result.Configuration = configName
		return true
	}
	if expectResult.Passed {
		return false
	}

	result.Grading = judge.NewExpectFailureResult(expectResult, judgeCfg, judgeInput)
	result.Status = judge.StatusFail
	result.Configuration = configName
	logging.DebugContextf(ctx, "Judge: case %s expect pre-check FAILED", caseCfg.ID)
	return true
}

func (e *defaultEvaluator) runJudgePhase(
	ctx context.Context,
	rt runtime.Runtime,
	caseCfg *config.CaseConfig,
	configName string,
	judgeCfg config.JudgeConfig,
	turnsTotal int,
	runAgent agent.Agent,
	judgeInput judge.Input,
	result *EvalResult,
	artifactRoot string,
	strictTimeout bool,
) EvalResult {
	if observability.LinkedTraceTopologyEnabled() && judgeNeedsWorkspaceDiff(judgeCfg) {
		ctx = observability.ContextWithConfiguredAgentSpanAttributes(ctx, nil)
		ctx, span := observability.StartLinkedRootSpan(ctx, "evaluator.judge")
		defer span.End()
		logging.DebugContextf(ctx, "Evaluator: linked judge trace started for case %s (%s)", caseCfg.ID, configName)
		return e.runJudgePhaseWithSpan(ctx, span, rt, caseCfg, configName, judgeCfg, turnsTotal, runAgent, judgeInput, result, artifactRoot, strictTimeout)
	}
	ctx, span := observability.Tracer().Start(ctx, "evaluator.judge")
	defer span.End()
	return e.runJudgePhaseWithSpan(ctx, span, rt, caseCfg, configName, judgeCfg, turnsTotal, runAgent, judgeInput, result, artifactRoot, strictTimeout)
}

func (e *defaultEvaluator) runJudgePhaseWithSpan(
	ctx context.Context,
	span trace.Span,
	rt runtime.Runtime,
	caseCfg *config.CaseConfig,
	configName string,
	judgeCfg config.JudgeConfig,
	turnsTotal int,
	runAgent agent.Agent,
	judgeInput judge.Input,
	result *EvalResult,
	artifactRoot string,
	strictTimeout bool,
) EvalResult {
	span.SetAttributes(
		attribute.String("skill_up.case.id", caseCfg.ID),
		attribute.String("skill_up.judge.type", judgeCfg.Type),
	)

	logging.DebugContextf(ctx, "Judge: case %s using %s", caseCfg.ID, judgeLabel(judgeCfg))
	logging.DebugContextf(ctx, "Judge: case %s generated_files=%d workspace_diff=%t", caseCfg.ID, len(judgeInput.GeneratedFiles), judgeInput.WorkspaceDiff != "")
	if judgeCfg.Type == judgeTypeAgentJudge {
		judgeCfg = e.withJudgeSkillInstallNames(judgeCfg)
		result.JudgeSkills = judge.SkillInfosFromRefs(judgeCfg.Skills)
	}

	j, err := e.newJudgeForCase(ctx, rt, configName, judgeCfg, runAgent)
	if err != nil {
		result.Status = judge.StatusError
		result.Error = err
		result.Configuration = configName
		return *result
	}
	if j == nil {
		result.Status = judge.StatusPass
		result.Grading = judge.NewResult(nil, result.Turns, turnsTotal)
		result.Configuration = configName
		logging.DebugContextf(ctx, "Judge: case %s has no judge configured, default PASS", caseCfg.ID)
		return *result
	}
	if judgeCfg.Type == judgeTypeAgentJudge {
		judgeInput.ArtifactDir = e.prepareOutputDir(ctx, configName, caseCfg.ID, artifactRoot)
		judgeInput.ContextArtifactDir = filepath.ToSlash(filepath.Join(filepath.Dir(artifactRoot), "context"))
	}

	cleanupScript := configureScriptJudge(ctx, j, judgeInput.Transcript, strictTimeout)
	defer cleanupScript()
	e.configureMetricsChannel(ctx, j, configName, caseCfg, artifactRoot)

	result.judgeStage = judge.StageStarted
	grading, err := j.Evaluate(ctx, judgeInput)
	if err != nil {
		result.Grading = grading
		if judgeSession := judge.SessionResultFromError(err); judgeSession != nil {
			result.JudgeSession = judgeSession
			if judgeSession.Artifacts != nil {
				e.ensureArtifactsInOutputDir(ctx, rt, configName, caseCfg.ID, artifactRoot, judgeInput.ArtifactDir, judgeSession)
			}
		}
		result.Status = judge.StatusError
		result.Error = fmt.Errorf("judge evaluation failed: %w", err)
		result.Configuration = configName
		return *result
	}

	result.Grading = grading
	result.JudgeSession = grading.JudgeSession
	result.Status = grading.Status
	result.Configuration = configName
	span.SetAttributes(attribute.String("skill_up.case.status", string(result.Status)))
	logging.DebugContextf(ctx, "Judge: case %s: %s (pass_rate: %.1f%%)", caseCfg.ID, grading.Status, grading.Summary.PassRate*100)
	if grading.JudgeSession != nil {
		if grading.JudgeSession.Artifacts != nil {
			e.ensureArtifactsInOutputDir(ctx, rt, configName, caseCfg.ID, artifactRoot, judgeInput.ArtifactDir, grading.JudgeSession)
		}
	}

	return *result
}

// configureMetricsChannel assigns one private, invocation-bound result path for a
// script judge that declares named metrics. The path is created fresh per
// invocation and carries a random id, so a leftover file from an earlier attempt
// can never be accepted as this run's result. Local (none) environments only in
// this slice: a sandboxed script cannot see a host path, and channel work for
// those runtimes is a separate bounded change.
func (e *defaultEvaluator) configureMetricsChannel(
	ctx context.Context,
	j judge.Judge,
	configName string,
	caseCfg *config.CaseConfig,
	artifactRoot string,
) {
	sj, ok := j.(*judge.ScriptJudge)
	if !ok || len(sj.MetricSlots) == 0 {
		return
	}
	if e.evalCfg.Environment.Type != "none" {
		logging.DebugContextf(ctx, "Evaluator: named metrics are not collected for case %s in the %s environment", caseCfg.ID, e.evalCfg.Environment.Type)
		return
	}
	if configName == "" || caseCfg.ID == "" || e.outputDir == "" {
		return
	}
	dir := filepath.Join(e.outputDir, caseCfg.ID, configName, "outputs", artifactRoot)
	if err := e.ensureArtifactDir(dir); err != nil {
		logging.WarnContextf(ctx, "Evaluator: cannot create metrics dir for case %s: %v", caseCfg.ID, err)
		return
	}
	invocation, err := metricsInvocationID()
	if err != nil {
		logging.WarnContextf(ctx, "Evaluator: cannot generate metrics invocation id for case %s: %v", caseCfg.ID, err)
		return
	}
	// The path is handed to a child process whose working directory is the case
	// workspace, while the collector reads it from this process: only an absolute
	// path means the same file for both.
	absDir, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		logging.WarnContextf(ctx, "Evaluator: cannot resolve metrics dir for case %s: %v", caseCfg.ID, err)
		return
	}
	sj.MetricsResultPath = filepath.Join(absDir, "metrics-"+invocation+".json")
	sj.MetricsInvocationID = invocation
}

func metricsInvocationID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func configureScriptJudge(ctx context.Context, j judge.Judge, transcriptData transcript.Transcript, strictTimeout bool) func() {
	sj, ok := j.(*judge.ScriptJudge)
	if !ok {
		return func() {}
	}
	sj.TimeoutIsError = strictTimeout
	if len(transcriptData) == 0 {
		return func() {}
	}
	path, cleanup, err := serializeTranscript(transcriptData)
	if err != nil {
		logging.WarnContextf(ctx, "Evaluator: failed to serialize transcript for script judge: %v", err)
		return func() {}
	}
	sj.TranscriptPath = path
	return cleanup
}

func (e *defaultEvaluator) newJudgeForCase(
	ctx context.Context,
	rt runtime.Runtime,
	configName string,
	judgeCfg config.JudgeConfig,
	runAgent agent.Agent,
) (judge.Judge, error) {
	judgeCfg = resolveJudgeScriptPath(e.judgeScriptBaseDir(), judgeCfg)
	judgeCfg, err := config.ResolveJudgeEngineConfig(judgeCfg)
	if err != nil {
		return nil, err
	}

	judgeAgent, err := e.resolveJudgeAgent(ctx, judgeCfg, runAgent)
	if err != nil {
		return nil, err
	}
	if judgeCfg.Engine != nil && e.evalCfg.Environment.Type != "none" {
		if err := judgeAgent.Install(ctx, rt); err != nil {
			return nil, fmt.Errorf("failed to install judge agent %s: %w", judgeAgent.Name(), err)
		}
	}
	if judgeCfg.Engine != nil {
		if _, err := agent.Preflight(ctx, rt, judgeAgent); err != nil {
			return nil, fmt.Errorf("judge agent %s preflight failed: %w", judgeAgent.Name(), err)
		}
	}
	// OpenCode routing lives in the shared runtime, including for legacy judges.
	if _, openCode := judgeAgent.(*agent.OpenCodeAgent); judgeCfg.Type == judgeTypeAgentJudge && (judgeCfg.Engine != nil || openCode) {
		if err := initializeJudgeAgentConfig(ctx, rt, judgeAgent); err != nil {
			return nil, fmt.Errorf("failed to initialize judge agent %s runtime configuration: %w", judgeAgent.Name(), err)
		}
	}
	if err := e.removeDefaultRunSkillsBeforeJudge(ctx, rt, configName, judgeCfg, runAgent); err != nil {
		return nil, err
	}
	if err := e.installJudgeSkills(ctx, rt, judgeCfg, judgeAgent); err != nil {
		return nil, err
	}

	j, err := judge.NewJudge(judgeCfg, judgeAgent, rt)
	if err != nil {
		return nil, fmt.Errorf("failed to create judge: %w", err)
	}

	return j, nil
}

func initializeJudgeAgentConfig(ctx context.Context, rt runtime.Runtime, judgeAgent agent.Agent) error {
	if openCode, ok := judgeAgent.(*agent.OpenCodeAgent); ok {
		return openCode.InstallJudgeConfig(ctx, rt)
	}
	return judgeAgent.InstallMCP(ctx, rt, runtime.MCPConfig{})
}

func (e *defaultEvaluator) installJudgeSkills(ctx context.Context, rt runtime.Runtime, judgeCfg config.JudgeConfig, judgeAgent agent.Agent) error {
	if judgeCfg.Type != judgeTypeAgentJudge || len(judgeCfg.Skills) == 0 {
		return nil
	}
	skillDir := e.resolvedSkillDir()
	if err := checkSkillDirCollisions(skillDir, "judge.skills", judgeCfg.Skills); err != nil {
		return err
	}
	for i, ref := range judgeCfg.Skills {
		if strings.TrimSpace(ref.Path) == "" {
			return fmt.Errorf("judge.skills[%d].path is required", i)
		}
		if !filepath.IsAbs(ref.Path) && strings.TrimSpace(skillDir) == "" {
			return errors.New("judge.skills requires a loader or skill directory to resolve relative local paths")
		}
		skillCfg := resolveSkillConfig(skillDir, ref)
		if err := judgeAgent.InstallSkill(ctx, rt, skillCfg); err != nil {
			return fmt.Errorf("failed to install judge skill judge.skills[%d].path=%q: %w", i, ref.Path, err)
		}
		logging.DebugContextf(ctx, "Evaluator: judge skill installed: %s", skillCfg.DirName())
	}
	return nil
}

func (e *defaultEvaluator) removeDefaultRunSkillsBeforeJudge(
	ctx context.Context,
	rt runtime.Runtime,
	configName string,
	judgeCfg config.JudgeConfig,
	runAgent agent.Agent,
) error {
	if configName == "without_skill" || judgeCfg.Type != judgeTypeAgentJudge || len(e.evalCfg.Skills) == 0 {
		return nil
	}
	skillPath := agentDefaultSkillPath(runAgent)
	if strings.TrimSpace(skillPath) == "" {
		return nil
	}
	skillDir := e.resolvedSkillDir()
	for _, ref := range e.evalCfg.Skills {
		// Only remove skill-up's default install target. Explicit targets are
		// user-controlled and may intentionally be shared with other setup.
		if strings.TrimSpace(ref.Target) != "" {
			continue
		}
		skillCfg := resolveSkillConfig(skillDir, ref)
		if strings.TrimSpace(skillCfg.Source) == "" {
			continue
		}
		target := filepath.Join(skillPath, skillCfg.DirName())
		if !isDefaultAgentSkillTarget(skillPath, target) {
			continue
		}
		if err := removeRuntimePath(ctx, rt, target); err != nil {
			return fmt.Errorf("failed to isolate judge from run skill %q: %w", ref.Path, err)
		}
		logging.DebugContextf(ctx, "Evaluator: removed run skill before judge: %s", target)
	}
	return nil
}

type skillPathProvider interface {
	SkillPath() string
}

func agentDefaultSkillPath(ag agent.Agent) string {
	provider, ok := ag.(skillPathProvider)
	if !ok {
		return ""
	}
	return provider.SkillPath()
}

func isDefaultAgentSkillTarget(skillPath, target string) bool {
	cleanSkillPath := filepath.Clean(skillPath)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanSkillPath, cleanTarget)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	return true
}

func removeRuntimePath(ctx context.Context, rt runtime.Runtime, target string) error {
	if strings.TrimSpace(target) == "" {
		return nil
	}
	targetShell := rt.Shell()
	if targetShell.Family != platform.ShellPOSIX {
		return nil
	}
	quote, err := targetShell.Quoter()
	if err != nil {
		return err
	}
	cmd := "rm -rf -- " + quote(target)
	result, err := rt.Exec(ctx, cmd, runtime.ExecOptions{})
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("remove %s exited with code %d: %s", target, result.ExitCode, result.Stderr)
	}
	return nil
}

func (e *defaultEvaluator) resolvedSkillDir() string {
	if e.loader != nil {
		return e.loader.SkillDir()
	}
	return e.skillDir
}

func (e *defaultEvaluator) resolveJudgeAgent(ctx context.Context, judgeCfg config.JudgeConfig, runAgent agent.Agent) (agent.Agent, error) {
	if judgeCfg.Type != judgeTypeAgentJudge {
		return runAgent, nil
	}

	judgeAgent := runAgent
	if judgeCfg.Engine != nil || e.evalCfg.Engine.Name != "" {
		resolvedJudge, err := e.resolveJudgeAgentConfig(judgeCfg)
		if err != nil {
			return nil, err
		}
		agent.LogAdapterConfig(ctx, resolvedJudge)
		judgeAgent, err = agentDetectWithResolvedConfig(resolvedJudge)
		if err != nil {
			return nil, fmt.Errorf("failed to create judge agent: %w", err)
		}
	}
	if err := judgeAgent.CheckCredentials(ctx); err != nil {
		return nil, fmt.Errorf("judge agent credential check failed: %w", err)
	}

	return judgeAgent, nil
}

func (e *defaultEvaluator) resolveJudgeAgentConfig(judgeCfg config.JudgeConfig) (credential.ResolvedAgentConfig, error) {
	judgeCfg, err := config.ResolveJudgeEngineConfig(judgeCfg)
	if err != nil {
		return credential.ResolvedAgentConfig{}, err
	}
	resolved := credential.ResolveJudgeConfig(judgeCfg, e.runnerConfig, e.resolver)
	resolved = agent.ResolveAdapterConfig(resolved, e.resolver)
	return resolved, agent.ValidateJudgeAdapterConfig(resolved, e.resolver)
}

func (e *defaultEvaluator) validateJudgePlan(ctx context.Context, plan config.JudgePlan, result *EvalResult) error {
	if plan.Multi {
		result.AggregationStrategy = judge.DefaultOutcomeAggregator().Strategy()
	}
	if err := e.validateJudgeAgents(plan); err != nil {
		recordSkippedJudges(ctx, nil, result, plan, "invalid_judge_config")
		return err
	}
	return nil
}

func (e *defaultEvaluator) validateJudgeAgents(plan config.JudgePlan) error {
	for _, member := range plan.Judges {
		if member.Type != judgeTypeAgentJudge {
			continue
		}
		if _, err := e.resolveJudgeAgentConfig(member); err != nil {
			return fmt.Errorf("judge %q configuration: %w", member.ID, err)
		}
	}
	return nil
}

func (e *defaultEvaluator) judgeScriptBaseDir() string {
	if strings.TrimSpace(e.skillDir) != "" {
		return e.skillDir
	}
	if e.loader != nil {
		return e.loader.SkillDir()
	}
	return ""
}

func resolveJudgeScriptPath(skillDir string, judgeCfg config.JudgeConfig) config.JudgeConfig {
	if judgeCfg.Type != "script" || judgeCfg.ScriptPath == "" {
		return judgeCfg
	}
	if !filepath.IsAbs(judgeCfg.ScriptPath) {
		judgeCfg.ScriptPath = filepath.Join(skillDir, judgeCfg.ScriptPath)
	}
	if absScriptPath, err := filepath.Abs(judgeCfg.ScriptPath); err == nil {
		judgeCfg.ScriptPath = absScriptPath
	}

	return judgeCfg
}

// annotateCaseTimeoutError attaches the configured case timeout and its
// source config key to a result whose error chain contains
// context.DeadlineExceeded. The caller is responsible for ensuring this is
// only invoked when the case-level deadline actually fired (see executeCase);
// here we just wrap. The original DeadlineExceeded is preserved via %w so
// callers (and isTimeoutError) still match it.
func annotateCaseTimeoutError(result *EvalResult, source string, seconds int) {
	if result == nil || result.Error == nil || source == "" || seconds <= 0 {
		return
	}
	if !errors.Is(result.Error, context.DeadlineExceeded) {
		return
	}
	if len(result.JudgeResults) != 0 {
		first := slices.IndexFunc(result.JudgeResults, func(outcome JudgeOutcome) bool {
			return (outcome.Status == judge.StatusError || outcome.Status == judge.StatusSkip) &&
				outcome.Execution != nil && outcome.Execution.Cause == judge.CauseDeadlineExpiry
		})
		// Judge outcomes are ordered by invocation. A later case deadline can
		// stop pending judges, but cannot rename the first recorded timeout.
		if first < 0 || result.JudgeResults[first].Execution.DeadlineSource != source {
			return
		}
	}
	result.Error = fmt.Errorf("%w (case timeout %ds via %s)", result.Error, seconds, source)
}

// withCaseTimeout returns the effective case context. The source and seconds
// are populated when the case's own budget supplies the effective deadline.
func withCaseTimeout(ctx context.Context, defaultTimeoutSec, caseTimeoutSec int) (context.Context, context.CancelFunc, string, int) {
	source, seconds := "cases.defaults.timeout_seconds", defaultTimeoutSec
	if caseTimeoutSec > 0 {
		source, seconds = caseTimeoutDeadlineSource, caseTimeoutSec
	}
	if seconds <= 0 {
		return ctx, func() {}, "", 0
	}
	child, cancel, ownsDeadline := judge.WithTimeoutSource(ctx, time.Duration(seconds)*time.Second, source)
	if !ownsDeadline {
		return child, cancel, "", 0
	}
	return child, cancel, source, seconds
}

func retryAllowed(policy config.RetryPolicy, reason string) bool {
	if reason == "" || policy.MaxRetries <= 0 {
		return false
	}
	for _, allowed := range policy.RetryOn {
		if strings.EqualFold(allowed, reason) {
			return true
		}
	}
	return false
}

// retryReasonTimeout is the retry_policy reason a case fails with when a
// deadline expired; it must survive a metric policy decision so the case stays
// retryable for the right reason.
const retryReasonTimeout = "timeout"

func retryReasonForResult(result EvalResult) (string, bool) {
	if result.Status != judge.StatusError || result.Error == nil {
		return "", false
	}
	if isTimeoutError(result.Error) {
		return retryReasonTimeout, true
	}
	return "error", true
}

// handleExecutionResult finalises the EvalResult when the agent run returned an
// error. Any execErr (including ctx.DeadlineExceeded) terminates the case as
// ERROR: the case timeout is treated as a single budget for agent + judge, so
// we do not try to salvage partial output by running the judge against a
// truncated agent transcript.
func (e *defaultEvaluator) handleExecutionResult(
	_ context.Context,
	_ *config.CaseConfig,
	configName string,
	startTime time.Time,
	result *EvalResult,
	execErr error,
) bool {
	if execErr == nil {
		return false
	}
	if result.DurationMs == 0 {
		result.DurationMs = time.Since(startTime).Milliseconds()
	}
	result.Status = judge.StatusError
	result.Error = fmt.Errorf("agent execution failed: %w", execErr)
	result.Configuration = configName
	return true
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded)
}

func retryBackoffDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	return time.Duration(1<<attempt) * time.Second
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func resolveExpectConfig(expectCfg *config.Expect) *config.Expect {
	if expectCfg.MustContain == nil && expectCfg.MustNotContain == nil &&
		expectCfg.ExitCode == nil && expectCfg.FilesExist == nil &&
		expectCfg.FilesNotExist == nil && expectCfg.GoldenFile == "" &&
		expectCfg.FileContains == nil {
		return nil
	}
	return expectCfg
}

// mergeExpectConfig merges default expect checks with case-level expect.
// Slice fields (must_contain, must_not_contain, files_exist, files_not_exist,
// file_contains) are appended and de-duplicated. Scalar fields (exit_code,
// golden_file) are overridden by the case when set.
func mergeExpectConfig(defaults, caseExpect *config.Expect) config.Expect {
	if defaults == nil && caseExpect == nil {
		return config.Expect{}
	}
	if defaults == nil {
		return *caseExpect
	}
	if caseExpect == nil {
		return *defaults
	}

	merged := config.Expect{}

	// Merge slice fields with de-duplication
	merged.MustContain = mergeAndDeduplicate(defaults.MustContain, caseExpect.MustContain)
	merged.MustNotContain = mergeAndDeduplicate(defaults.MustNotContain, caseExpect.MustNotContain)
	merged.FilesExist = mergeAndDeduplicate(defaults.FilesExist, caseExpect.FilesExist)
	merged.FilesNotExist = mergeAndDeduplicate(defaults.FilesNotExist, caseExpect.FilesNotExist)
	merged.FileContains = mergeFileContains(defaults.FileContains, caseExpect.FileContains)

	// Scalar fields: case overrides default when set
	if caseExpect.ExitCode != nil {
		merged.ExitCode = caseExpect.ExitCode
	} else {
		merged.ExitCode = defaults.ExitCode
	}

	if caseExpect.GoldenFile != "" {
		merged.GoldenFile = caseExpect.GoldenFile
	} else {
		merged.GoldenFile = defaults.GoldenFile
	}

	return merged
}

// mergeAndDeduplicate merges two string slices and removes duplicates.
func mergeAndDeduplicate(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}

	seen := make(map[string]bool)
	var result []string

	for _, s := range a {
		if !seen[s] {
			seen[s] = true
			result = append(result, s)
		}
	}

	for _, s := range b {
		if !seen[s] {
			seen[s] = true
			result = append(result, s)
		}
	}

	return result
}

// mergeFileContains merges two FileContainsCheck slices.
// Duplicates (same path+content) are removed.
func mergeFileContains(a, b []config.FileContainsCheck) []config.FileContainsCheck {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}

	type key struct {
		path    string
		content string
	}

	seen := make(map[key]bool)
	var result []config.FileContainsCheck

	for _, check := range a {
		k := key{path: check.Path, content: check.Content}
		if !seen[k] {
			seen[k] = true
			result = append(result, check)
		}
	}

	for _, check := range b {
		k := key{path: check.Path, content: check.Content}
		if !seen[k] {
			seen[k] = true
			result = append(result, check)
		}
	}

	return result
}

func (e *defaultEvaluator) prepareRuntimeForCase(ctx context.Context, caseCfg *config.CaseConfig, configName string, ag agent.Agent) (runtime.Runtime, agent.RuntimeObservation, error) {
	if _, exists := e.evalCfg.Environment.Env[runtime.VariantEnvName]; exists {
		return nil, agent.RuntimeObservation{}, errors.New("environment.env.SKILL_UP_VARIANT is reserved for the framework")
	}
	rtCfg := e.evalCfg.Environment.ToRuntimeConfig()
	rtCfg.Delete = e.deleteWorkspace
	rtCfg.WorkspaceDir = e.workspaceDir
	mcpCfg, mcpEnv, err := e.provisionMCPConfigForCase(caseCfg)
	if err != nil {
		return nil, agent.RuntimeObservation{}, err
	}
	rtCfg.Env = mergeEnvMaps(maps.Clone(rtCfg.Env), mcpEnv)
	if rtCfg.Env == nil {
		rtCfg.Env = make(map[string]string)
	}
	rtCfg.Env[runtime.VariantEnvName] = configName

	rt, err := runtime.NewRuntime(rtCfg)
	if err != nil {
		return nil, agent.RuntimeObservation{}, fmt.Errorf("failed to create runtime: %w", err)
	}
	if err := rt.Create(ctx); err != nil {
		_ = rt.Close()
		return nil, agent.RuntimeObservation{}, fmt.Errorf("failed to create runtime workspace: %w", err)
	}
	if err := e.checkIsolatedHomeAgents(ctx, rt, caseCfg, ag); err != nil {
		_ = rt.Close()
		return nil, agent.RuntimeObservation{}, err
	}
	observation, err := e.setupCaseEnvironment(ctx, rt, caseCfg, configName, ag, mcpCfg)
	if err != nil {
		agent.ReleaseRuntime(ag, rt)
		_ = rt.Close()
		return nil, agent.RuntimeObservation{}, fmt.Errorf("failed to setup case environment: %w", err)
	}
	return rt, observation, nil
}

func (e *defaultEvaluator) setupCaseEnvironment(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig, configName string, ag agent.Agent, mcpCfg runtime.MCPConfig) (agent.RuntimeObservation, error) { //nolint:cyclop // linear setup pipeline keeps ordering and cleanup behavior explicit
	for i, step := range e.evalCfg.Environment.SetupSteps {
		result, err := rt.Exec(ctx, step.Run, runtime.ExecOptions{})
		if err != nil {
			return agent.RuntimeObservation{}, fmt.Errorf("setup step %d (%q) failed: %w", i+1, step.Run, err)
		}
		if result.ExitCode != 0 {
			return agent.RuntimeObservation{}, fmt.Errorf("setup step %d (%q) exited with code %d: %s", i+1, step.Run, result.ExitCode, result.Stderr)
		}
	}

	if e.evalCfg.Environment.Type != "none" {
		if err := ag.Install(ctx, rt); err != nil {
			return agent.RuntimeObservation{}, fmt.Errorf("failed to install agent %s: %w", ag.Name(), err)
		}
	}
	observation, err := agent.Preflight(ctx, rt, ag)
	if err != nil {
		return agent.RuntimeObservation{}, fmt.Errorf("agent %s preflight failed: %w", ag.Name(), err)
	}

	if err := ag.InstallMCP(ctx, rt, mcpCfg); err != nil {
		return agent.RuntimeObservation{}, fmt.Errorf("failed to install MCP servers: %w", err)
	}

	if configName != "without_skill" && e.loader != nil {
		if err := e.installRunSkills(ctx, rt, ag); err != nil {
			return agent.RuntimeObservation{}, err
		}
	}

	if e.fixtures != nil && e.loader != nil && e.skillDir != "" {
		fixtureBaseDir := e.loader.SkillDir()
		if err := e.fixtures.UploadAll(ctx, rt, caseCfg, e.skillDir, fixtureBaseDir); err != nil {
			return agent.RuntimeObservation{}, fmt.Errorf("failed to upload fixtures: %w", err)
		}
	}

	return observation, nil
}

func (e *defaultEvaluator) checkIsolatedHomeAgents(ctx context.Context, rt runtime.Runtime, c *config.CaseConfig, ag agent.Agent) error {
	if e.evalCfg.Environment.AgentHome != runtime.AgentHomeTemporary {
		return nil
	}
	if err := agent.CheckIsolatedHome(ctx, rt, ag); err != nil {
		return err
	}
	plan, err := config.ResolveJudgePlan(e.evalCfg, c)
	if err != nil {
		return err
	}
	for _, member := range plan.Judges {
		if member.Type != judgeTypeAgentJudge {
			continue
		}
		judgeAgent, err := e.resolveJudgeAgent(ctx, member, ag)
		if err != nil {
			return err
		}
		if err := agent.CheckIsolatedHome(ctx, rt, judgeAgent); err != nil {
			return fmt.Errorf("judge %q: %w", member.ID, err)
		}
	}
	return nil
}

// withJudgeSkillInstallNames returns judgeCfg with each judge Skill's default
// install directory name filled in, so the judge prompt names the Skill the
// way it was installed. The Skills slice is copied because judgeCfg is shared
// between cases that run in parallel.
func (e *defaultEvaluator) withJudgeSkillInstallNames(judgeCfg config.JudgeConfig) config.JudgeConfig {
	if len(judgeCfg.Skills) == 0 {
		return judgeCfg
	}
	skillDir := e.resolvedSkillDir()
	skills := slices.Clone(judgeCfg.Skills)
	for i, ref := range skills {
		if strings.TrimSpace(ref.Target) != "" || strings.TrimSpace(ref.Path) == "" {
			continue
		}
		if !filepath.IsAbs(ref.Path) && strings.TrimSpace(skillDir) == "" {
			continue
		}
		skills[i].InstallName = resolveSkillConfig(skillDir, ref).DirName()
	}
	judgeCfg.Skills = skills
	return judgeCfg
}

// installRunSkills installs the evaluation's skills into the agent under test.
func (e *defaultEvaluator) installRunSkills(ctx context.Context, rt runtime.Runtime, ag agent.Agent) error {
	skillDir := e.loader.SkillDir()
	if err := checkSkillDirCollisions(skillDir, "skills", e.evalCfg.Skills); err != nil {
		return err
	}
	for _, skillRef := range e.evalCfg.Skills {
		skillCfg := resolveSkillConfig(skillDir, skillRef)
		if err := ag.InstallSkill(ctx, rt, skillCfg); err != nil {
			return fmt.Errorf("failed to install skill %s: %w", skillRef.Path, err)
		}
		logging.DebugContextf(ctx, "Evaluator: skill installed: %s", skillCfg.DirName())
	}
	return nil
}

func resolveSkillConfig(skillDir string, ref config.SkillRef) runtime.SkillConfig {
	source := ref.Path
	if source != "" && !filepath.IsAbs(source) {
		source = filepath.Join(skillDir, source)
	}
	return runtime.SkillConfig{
		Source:  source,
		Target:  ref.Target,
		Name:    declaredSkillDirName(source),
		Include: slices.Clone(ref.Include),
		Exclude: slices.Clone(ref.Exclude),
	}
}

// skillDirNamePattern is the set of declared names that are safe to use as a
// directory name on every supported filesystem.
var skillDirNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// windowsReservedNames are device names Windows refuses as a file or
// directory name, in any letter case.
var windowsReservedNames = []string{
	"con", "prn", "aux", "nul",
	"com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
	"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9",
}

// declaredSkillDirName returns the name a skill declares in its SKILL.md when
// that name can be used as a single directory name, and "" otherwise so the
// caller falls back to the source folder's name.
func declaredSkillDirName(source string) string {
	name, ok := config.SkillNameInDir(source)
	if !ok || !skillDirNamePattern.MatchString(name) || slices.Contains(windowsReservedNames, strings.ToLower(name)) {
		return ""
	}
	return name
}

// checkSkillDirCollisions rejects a skills list in which two entries without
// an explicit target would be installed into the same directory: the second
// upload would overwrite some files of the first and keep the rest, leaving a
// mix of both Skills.
func checkSkillDirCollisions(skillDir, field string, refs []config.SkillRef) error {
	seen := make(map[string]string, len(refs))
	for _, ref := range refs {
		if strings.TrimSpace(ref.Path) == "" || strings.TrimSpace(ref.Target) != "" {
			continue
		}
		dir := resolveSkillConfig(skillDir, ref).DirName()
		// Compare case-insensitively: macOS and Windows filesystems would
		// merge names that differ only in case.
		key := strings.ToLower(dir)
		if prev, ok := seen[key]; ok {
			return fmt.Errorf("%s: %q and %q would both be installed as %q; rename one Skill or set an explicit target", field, prev, ref.Path, dir)
		}
		seen[key] = ref.Path
	}
	return nil
}

func (e *defaultEvaluator) provisionMCPConfig() (runtime.MCPConfig, map[string]string, error) {
	e.mcpOnce.Do(func() {
		skillDir := e.skillDir
		if e.loader != nil {
			skillDir = e.loader.SkillDir()
		}
		provisioner := mcp.Provisioner{SkillDir: skillDir}
		e.mcpCfg, e.mcpEnv, e.mcpErr = provisioner.Provision(e.evalCfg.MCP)
		if e.mcpErr != nil {
			e.mcpErr = fmt.Errorf("failed to provision MCP servers: %w", e.mcpErr)
		}
	})
	if e.mcpErr != nil {
		return runtime.MCPConfig{}, nil, e.mcpErr
	}
	return cloneMCPConfig(e.mcpCfg), maps.Clone(e.mcpEnv), nil
}

// provisionMCPConfigForCase computes and provisions the effective MCP config
// for a single case. Cases without case-level overrides reuse the eval-only
// sync.Once fast path; cases with overrides merge eval- and case-level servers
// and provision fresh so each case installs isolated mocked fixtures.
func (e *defaultEvaluator) provisionMCPConfigForCase(caseCfg *config.CaseConfig) (runtime.MCPConfig, map[string]string, error) {
	if caseCfg == nil || len(caseCfg.MCP.Servers) == 0 {
		return e.provisionMCPConfig()
	}

	effectiveMCP, err := config.MergeCaseMCP(e.evalCfg.MCP, caseCfg.MCP)
	if err != nil {
		return runtime.MCPConfig{}, nil, fmt.Errorf("case %s: %w", caseCfg.ID, err)
	}

	skillDir := e.skillDir
	if e.loader != nil {
		skillDir = e.loader.SkillDir()
	}
	provisioner := mcp.Provisioner{SkillDir: skillDir}
	mcpCfg, mcpEnv, err := provisioner.Provision(effectiveMCP)
	if err != nil {
		return runtime.MCPConfig{}, nil, fmt.Errorf("case %s: failed to provision MCP servers: %w", caseCfg.ID, err)
	}
	return mcpCfg, mcpEnv, nil
}

func mergeEnvMaps(base, override map[string]string) map[string]string {
	if len(override) == 0 {
		return base
	}
	merged := make(map[string]string, len(base)+len(override))
	maps.Copy(merged, base)
	maps.Copy(merged, override)
	return merged
}

func cloneMCPConfig(cfg runtime.MCPConfig) runtime.MCPConfig {
	servers := make([]runtime.MCPServerConfig, len(cfg.Servers))
	for i, server := range cfg.Servers {
		servers[i] = server
		servers[i].Args = append([]string(nil), server.Args...)
		servers[i].Env = maps.Clone(server.Env)
		servers[i].Headers = maps.Clone(server.Headers)
		servers[i].HeaderEnv = maps.Clone(server.HeaderEnv)
	}
	return runtime.MCPConfig{Servers: servers}
}

func normalizeSessionResult(sessionResult *agent.SessionResult) *agent.SessionResult {
	if sessionResult == nil {
		return &agent.SessionResult{}
	}

	normalized := *sessionResult
	if finalMsg := normalized.Transcript.FinalAssistantMessage(); finalMsg != "" {
		normalized.FinalMessage = finalMsg
	}

	return &normalized
}

func judgeNeedsWorkspaceDiff(cfg config.JudgeConfig) bool {
	return cfg.Type == judgeTypeAgentJudge
}

func judgeLabel(cfg config.JudgeConfig) string {
	if strings.TrimSpace(cfg.Type) == "" {
		return "no_judge"
	}
	return cfg.Type
}

func (e *defaultEvaluator) prepareWorkspaceArtifacts(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig) (func(), func(*agent.SessionResult)) {
	var state workspaceDiffState
	var err error
	if e.workspaceDir != "" {
		state, err = prepareExternalWorkspaceDiffState(ctx, rt)
	} else {
		state, err = prepareWorkspaceDiffState(ctx, rt, caseCfg.Context.Git)
	}
	if err != nil {
		logging.WarnContextf(ctx, "Judge: failed to snapshot workspace before run for case %s: %v", caseCfg.ID, err)
	}

	finalize := func(sessionResult *agent.SessionResult) {
		if sessionResult == nil || !state.enabled {
			return
		}
		workspaceDiff, diffErr := collectWorkspaceDiff(ctx, rt, state, sessionGeneratedFilesForDiff(sessionResult))
		if diffErr != nil {
			logging.WarnContextf(ctx, "Judge: failed to collect workspace diff for case %s: %v", caseCfg.ID, diffErr)
			return
		}
		ensureArtifacts(sessionResult).WorkspaceDiff = redact.Text(workspaceDiff)
	}

	return func() {
		if state.temporaryPath != "" {
			_ = os.RemoveAll(state.temporaryPath)
		}
	}, finalize
}

func ensureArtifacts(sessionResult *agent.SessionResult) *agent.SessionArtifacts {
	if sessionResult.Artifacts == nil {
		sessionResult.Artifacts = &agent.SessionArtifacts{}
	}
	return sessionResult.Artifacts
}

func sessionTranscript(sessionResult *agent.SessionResult) transcript.Transcript {
	if sessionResult == nil {
		return nil
	}
	return sessionResult.Transcript
}

func sessionWorkspaceDiff(sessionResult *agent.SessionResult) string {
	if sessionResult == nil || sessionResult.Artifacts == nil {
		return ""
	}
	return sessionResult.Artifacts.WorkspaceDiff
}

func sessionGeneratedFiles(sessionResult *agent.SessionResult) []string {
	if sessionResult == nil || sessionResult.Artifacts == nil {
		return nil
	}
	return sessionResult.Artifacts.GeneratedFiles
}

func sessionGeneratedFilesForDiff(sessionResult *agent.SessionResult) []string {
	if sessionResult == nil || sessionResult.Artifacts == nil {
		return nil
	}
	files := make([]string, 0, len(sessionResult.Artifacts.GeneratedFiles)+len(sessionResult.Artifacts.GeneratedFileSources))
	files = append(files, sessionResult.Artifacts.GeneratedFiles...)
	files = append(files, sessionResult.Artifacts.GeneratedFileSources...)
	return files
}

// toJudgeTurnResults converts evaluator TurnResults to judge InputTurnResults.
func toJudgeTurnResults(turns []TurnResult) []judge.InputTurnResult {
	if len(turns) == 0 {
		return nil
	}
	out := make([]judge.InputTurnResult, len(turns))
	for i, tr := range turns {
		out[i] = judge.InputTurnResult{
			TurnNumber: tr.TurnNumber,
			Content:    tr.Content,
			Response:   tr.Response,
			Transcript: tr.Transcript,
			Status:     string(tr.Status),
			Reason:     tr.Reason,
		}
	}
	return out
}

func prepareWorkspaceDiffState(ctx context.Context, rt runtime.Runtime, gitCtx *config.GitContext) (workspaceDiffState, error) {
	if gitCtx == nil || !gitCtx.Init {
		const probeScript = `if git rev-parse --git-dir >/dev/null 2>&1; then
  printf git
else
  printf no-git
fi`
		result, err := rt.Exec(ctx, probeScript, runtime.ExecOptions{Cwd: rt.Workspace()})
		if err != nil {
			return workspaceDiffState{}, fmt.Errorf("prepare workspace diff state: %w", err)
		}
		if strings.TrimSpace(result.Stdout) != "git" {
			logging.TraceContextf(ctx, "Judge: workspace diff disabled because %s is not a git repo", rt.Workspace())
			return workspaceDiffState{}, nil
		}
	}

	const script = `set -eu
if git rev-parse --git-dir >/dev/null 2>&1; then
  :
else
  git init -q >/dev/null 2>&1 || exit 0
fi
if ! git config user.name >/dev/null 2>&1; then
  git config user.name skill-up
fi
if ! git config user.email >/dev/null 2>&1; then
  git config user.email skill-up@example.invalid
fi
git add --all
git commit --allow-empty -qm skill-up-baseline
git rev-parse HEAD`
	result, err := rt.Exec(ctx, script, runtime.ExecOptions{Cwd: rt.Workspace()})
	if err != nil {
		return workspaceDiffState{}, fmt.Errorf("prepare workspace diff state: %w", err)
	}
	if result.ExitCode != 0 {
		return workspaceDiffState{}, fmt.Errorf("prepare workspace diff state exited with code %d: %s", result.ExitCode, result.Stderr)
	}
	baselineRev := strings.TrimSpace(result.Stdout)
	if baselineRev == "" {
		logging.TraceContextf(ctx, "Judge: workspace diff disabled because git baseline initialization did not produce a revision")
		return workspaceDiffState{}, nil
	}
	return workspaceDiffState{enabled: true, baselineRev: baselineRev}, nil
}

func prepareExternalWorkspaceDiffState(ctx context.Context, rt runtime.Runtime) (workspaceDiffState, error) {
	const probeScript = `unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS
if git rev-parse --git-dir >/dev/null 2>&1; then
  printf git
else
  printf no-git
fi`
	result, err := rt.Exec(ctx, probeScript, runtime.ExecOptions{Cwd: rt.Workspace()})
	if err != nil {
		return workspaceDiffState{}, fmt.Errorf("prepare external workspace diff state: %w", err)
	}
	if strings.TrimSpace(result.Stdout) != "git" {
		logging.TraceContextf(ctx, "Judge: workspace diff disabled because external workspace %s is not a git repo", rt.Workspace())
		return workspaceDiffState{}, nil
	}

	temporaryPath, err := os.MkdirTemp("", "skill-up-workspace-diff-*")
	if err != nil {
		return workspaceDiffState{}, fmt.Errorf("create external workspace diff state: %w", err)
	}
	configPath := filepath.Join(temporaryPath, "config")
	if err := os.WriteFile(configPath, nil, 0o600); err != nil {
		_ = os.RemoveAll(temporaryPath)
		return workspaceDiffState{}, fmt.Errorf("create external workspace diff config: %w", err)
	}
	script := `set -eu
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS
all_pathspecs=` + shellQuote(filepath.Join(temporaryPath, "all-pathspecs")) + `
pathspecs=` + shellQuote(filepath.Join(temporaryPath, "pathspecs")) + `
git -c core.fsmonitor=false ls-files -z --cached --others --exclude-standard -- . > "$all_pathspecs"
xargs -0 sh -c 'for path do
  if [ -e "$path" ] || [ -L "$path" ]; then printf "%s\0" "$path"; fi
done' sh < "$all_pathspecs" > "$pathspecs"
git init --bare -q ` + shellQuote(filepath.Join(temporaryPath, "repo.git")) + `
export GIT_DIR=` + shellQuote(filepath.Join(temporaryPath, "repo.git")) + `
export GIT_WORK_TREE=` + shellQuote(rt.Workspace()) + `
export GIT_INDEX_FILE=` + shellQuote(filepath.Join(temporaryPath, "index")) + `
export GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_SYSTEM=` + shellQuote(configPath) + `
export GIT_CONFIG_GLOBAL=` + shellQuote(configPath) + `
export GIT_ATTR_NOSYSTEM=1
git read-tree --empty
if [ -s "$pathspecs" ]; then
  git --literal-pathspecs -c advice.addEmbeddedRepo=false add --pathspec-from-file="$pathspecs" --pathspec-file-nul
fi
git write-tree`
	result, err = rt.Exec(ctx, script, runtime.ExecOptions{Cwd: rt.Workspace()})
	if err != nil {
		_ = os.RemoveAll(temporaryPath)
		return workspaceDiffState{}, fmt.Errorf("prepare external workspace diff state: %w", err)
	}
	if result.ExitCode != 0 {
		_ = os.RemoveAll(temporaryPath)
		return workspaceDiffState{}, fmt.Errorf("prepare external workspace diff state exited with code %d: %s", result.ExitCode, result.Stderr)
	}
	baselineTree := strings.TrimSpace(result.Stdout)
	if baselineTree == "" {
		_ = os.RemoveAll(temporaryPath)
		return workspaceDiffState{}, errors.New("prepare external workspace diff state did not produce a tree")
	}
	return workspaceDiffState{enabled: true, baselineRev: baselineTree, temporaryPath: temporaryPath}, nil
}

func collectWorkspaceDiff(ctx context.Context, rt runtime.Runtime, state workspaceDiffState, generatedFiles []string) (string, error) {
	if !state.enabled {
		return "", nil
	}

	cmd := strings.Builder{}
	cmd.WriteString("set -eu\n")
	if state.temporaryPath != "" {
		cmd.WriteString("unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS\n")
		allPathspecs := filepath.Join(state.temporaryPath, "all-pathspecs")
		pathspecs := filepath.Join(state.temporaryPath, "pathspecs")
		cmd.WriteString(`all_pathspecs=` + shellQuote(allPathspecs) + "\n")
		cmd.WriteString(`pathspecs=` + shellQuote(pathspecs) + "\n")
		cmd.WriteString(`git -c core.fsmonitor=false ls-files -z --cached --others --exclude-standard -- . > "$all_pathspecs"` + "\n")
		cmd.WriteString(`xargs -0 sh -c 'for path do` + "\n")
		cmd.WriteString(`  if [ -e "$path" ] || [ -L "$path" ]; then printf "%s\0" "$path"; fi` + "\n")
		cmd.WriteString(`done' sh < "$all_pathspecs" > "$pathspecs"` + "\n")
		cmd.WriteString(`export GIT_DIR=` + shellQuote(filepath.Join(state.temporaryPath, "repo.git")) + "\n")
		cmd.WriteString(`export GIT_WORK_TREE=` + shellQuote(rt.Workspace()) + "\n")
		cmd.WriteString(`export GIT_INDEX_FILE=` + shellQuote(filepath.Join(state.temporaryPath, "index")) + "\n")
		cmd.WriteString("export GIT_CONFIG_NOSYSTEM=1\n")
		cmd.WriteString(`export GIT_CONFIG_SYSTEM=` + shellQuote(filepath.Join(state.temporaryPath, "config")) + "\n")
		cmd.WriteString(`export GIT_CONFIG_GLOBAL=` + shellQuote(filepath.Join(state.temporaryPath, "config")) + "\n")
		cmd.WriteString("export GIT_ATTR_NOSYSTEM=1\n")
		cmd.WriteString("git read-tree --empty\n")
		cmd.WriteString(`if [ -s "$pathspecs" ]; then` + "\n")
		cmd.WriteString(`  git --literal-pathspecs -c advice.addEmbeddedRepo=false add --pathspec-from-file="$pathspecs" --pathspec-file-nul` + "\n")
		cmd.WriteString("fi\n")
	} else {
		cmd.WriteString(`git add --all -- .` + "\n")
	}
	cmd.WriteString(`git diff --cached --no-ext-diff ` + shellQuote(state.baselineRev) + ` -- .`)
	for _, pathspec := range gitDiffExcludePathspecs(rt.Workspace(), generatedFiles) {
		cmd.WriteString(" " + shellQuote(pathspec))
	}

	result, err := rt.Exec(ctx, cmd.String(), runtime.ExecOptions{Cwd: rt.Workspace()})
	if err != nil {
		return "", fmt.Errorf("git diff workspace baseline: %w", err)
	}
	if result.ExitCode != 0 && result.ExitCode != 1 {
		return "", fmt.Errorf("git diff workspace baseline exited with code %d: %s", result.ExitCode, result.Stderr)
	}
	return result.Stdout, nil
}

func gitDiffExcludePathspecs(workspaceRoot string, generatedFiles []string) []string {
	pathspecs := make([]string, 0, len(generatedFiles))
	for _, artifactPath := range generatedFiles {
		relPath, ok := snapshotRelativeArtifactPath(workspaceRoot, artifactPath)
		if !ok {
			continue
		}
		pathspecs = append(pathspecs, ":(exclude,literal)"+filepath.ToSlash(relPath))
	}
	return pathspecs
}

func snapshotRelativeArtifactPath(workspaceRoot, artifactPath string) (string, bool) {
	cleanPath := filepath.Clean(artifactPath)
	if cleanPath == "." || cleanPath == "" {
		return "", false
	}

	if filepath.IsAbs(cleanPath) {
		if workspaceRoot == "" {
			return "", false
		}
		relPath, err := filepath.Rel(filepath.Clean(workspaceRoot), cleanPath)
		if err != nil {
			return "", false
		}
		if relPath == "." || relPath == "" || relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) {
			return "", false
		}
		return relPath, true
	}

	if cleanPath == ".." || strings.HasPrefix(cleanPath, ".."+string(filepath.Separator)) {
		return "", false
	}
	return cleanPath, true
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (e *defaultEvaluator) downloadOutputs(ctx context.Context, configName, caseID, targetSubpath string, downloadFn func(dir *os.Root) error) {
	if configName == "" || caseID == "" {
		logging.WarnContextf(ctx, "Evaluator: configName or caseID is empty, skipping download")
		return
	}
	if e.outputDir == "" {
		logging.WarnContextf(ctx, "Evaluator: outputDir is empty, skipping download")
		return
	}
	rel := filepath.Join(caseID, configName, "outputs", targetSubpath)
	targetDir := filepath.Join(e.outputDir, rel)
	dir, err := e.resetOutputDir(rel)
	if err != nil {
		logging.WarnContextf(ctx, "Evaluator: failed to prepare target dir %s: %v", targetDir, err)
		return
	}
	defer dir.Close() //nolint:errcheck
	if err := downloadFn(dir); err != nil {
		logging.WarnContextf(ctx, "Evaluator: failed to download to %s: %v", targetSubpath, err)
	} else {
		logging.DebugContextf(ctx, "Evaluator: downloaded to %s: %s", targetSubpath, targetDir)
	}
}

func (e *defaultEvaluator) prepareOutputDir(ctx context.Context, configName, caseID, targetSubpath string) string {
	if configName == "" || caseID == "" || e.outputDir == "" {
		return ""
	}
	rel := filepath.Join(caseID, configName, "outputs", targetSubpath)
	targetDir := filepath.Join(e.outputDir, rel)
	dir, err := e.resetOutputDir(rel)
	if err != nil {
		logging.WarnContextf(ctx, "Evaluator: failed to prepare target dir %s: %v", targetDir, err)
		return ""
	}
	_ = dir.Close()
	return targetDir
}

func artifactsInDir(files []string, dir string) bool {
	if dir == "" || len(files) == 0 {
		return false
	}
	cleanDir := filepath.Clean(dir)
	for _, file := range files {
		if !artifactInCleanDir(file, cleanDir) {
			return false
		}
	}
	return true
}

func artifactInCleanDir(file, cleanDir string) bool {
	cleanFile := filepath.Clean(file)
	if !filepath.IsAbs(cleanFile) {
		return false
	}
	rel, err := filepath.Rel(cleanDir, cleanFile)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (e *defaultEvaluator) ensureArtifactsInOutputDir(
	ctx context.Context,
	rt runtime.Runtime,
	configName,
	caseID,
	targetSubpath,
	preparedDir string,
	sessionResult *agent.SessionResult,
) {
	if sessionResult == nil || sessionResult.Artifacts == nil || len(sessionResult.Artifacts.GeneratedFiles) == 0 {
		return
	}
	if artifactsInDir(sessionResult.Artifacts.GeneratedFiles, preparedDir) {
		return
	}
	if preparedDir != "" {
		e.downloadArtifactsIntoDir(ctx, rt, targetSubpath, preparedDir, sessionResult)
		return
	}
	e.downloadArtifacts(ctx, rt, configName, caseID, targetSubpath, sessionResult)
}

func (e *defaultEvaluator) downloadArtifactsIntoDir(ctx context.Context, rt runtime.Runtime, targetSubpath, targetDir string, sessionResult *agent.SessionResult) {
	dir, err := e.openArtifactDir(targetDir)
	if err != nil {
		logging.WarnContextf(ctx, "Evaluator: failed to create target dir %s: %v", targetDir, err)
		return
	}
	defer dir.Close() //nolint:errcheck
	if err := e.copySessionArtifacts(ctx, rt, dir, sessionResult); err != nil {
		logging.WarnContextf(ctx, "Evaluator: failed to download to %s: %v", targetSubpath, err)
	}
}

// serializeTranscript writes a transcript to a temporary JSON file and returns
// the file path, a cleanup function, and any error encountered.
func serializeTranscript(t transcript.Transcript) (string, func(), error) {
	noop := func() {}
	f, err := os.CreateTemp("", "eval-transcript-*.json")
	if err != nil {
		return "", noop, fmt.Errorf("create temp transcript file: %w", err)
	}
	data, err := json.Marshal(t)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", noop, fmt.Errorf("marshal transcript: %w", err)
	}
	if _, err := f.Write(redact.Bytes(data)); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", noop, fmt.Errorf("write transcript: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return "", noop, fmt.Errorf("close transcript file: %w", err)
	}
	cleanup := func() { _ = os.Remove(f.Name()) }
	return f.Name(), cleanup, nil
}

// downloadArtifacts copies GeneratedFiles from an agent run into outputs/ under targetSubpath.
func (e *defaultEvaluator) downloadArtifacts(ctx context.Context, rt runtime.Runtime, configName, caseID, targetSubpath string, sessionResult *agent.SessionResult) {
	if sessionResult == nil || sessionResult.Artifacts == nil || len(sessionResult.Artifacts.GeneratedFiles) == 0 {
		return
	}
	e.downloadOutputs(ctx, configName, caseID, targetSubpath, func(dir *os.Root) error {
		return e.copySessionArtifacts(ctx, rt, dir, sessionResult)
	})
}

// copySessionArtifacts downloads the session's generated files into dir under
// their base names. Files already inside dir, and names that are already
// taken there, are left alone.
func (e *defaultEvaluator) copySessionArtifacts(ctx context.Context, rt runtime.Runtime, dir *os.Root, sessionResult *agent.SessionResult) error {
	cleanTargetDir := filepath.Clean(dir.Name())
	for _, file := range sessionResult.Artifacts.GeneratedFiles {
		if artifactInCleanDir(file, cleanTargetDir) {
			continue
		}
		fileName := filepath.Base(file)
		_, err := dir.Stat(fileName)
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			// The name exists but cannot be used, for example a symbolic link
			// that leaves dir. Do not download over it.
			logging.WarnContextf(ctx, "Evaluator: skipping artifact %s: %v", file, err)
			continue
		}
		if err := downloadIntoRoot(ctx, rt, dir, file, fileName); err != nil {
			logging.WarnContextf(ctx, "Evaluator: failed to download artifact %s: %v", file, err)
		}
	}
	return nil
}
