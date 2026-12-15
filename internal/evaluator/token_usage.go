package evaluator

import (
	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/tokenusage"
)

func (e *defaultEvaluator) attachCaseTokenUsage(result *EvalResult, caseCfg *config.CaseConfig, configName string) {
	if result == nil {
		return
	}
	report := &tokenusage.Report{
		EvaluatedAgent: []tokenusage.Entry{
			usageEntryFromSession(tokenusage.RoleEvaluatedAgent, configName, "", "", result.SessionResult),
		},
	}
	if len(result.userSimulatorUsage) > 0 {
		report.UserSimulator = make([]tokenusage.Entry, len(result.userSimulatorUsage))
		for i, usage := range result.userSimulatorUsage {
			entry := usage
			entry.Role = tokenusage.RoleUserSimulator
			entry.Configuration = configName
			report.UserSimulator[i] = entry
		}
	}
	report.Judges = e.caseJudgeTokenUsage(result, caseCfg, configName)
	result.TokenUsage = report
}

func (e *defaultEvaluator) caseJudgeTokenUsage(result *EvalResult, caseCfg *config.CaseConfig, configName string) []tokenusage.Entry {
	if len(result.JudgeResults) > 0 {
		return multiJudgeTokenUsage(result.JudgeResults, configName)
	}
	plan, err := config.ResolveJudgePlan(e.evalCfg, caseCfg)
	if err != nil {
		return nil
	}
	return plannedJudgeTokenUsage(plan, result, configName)
}

func multiJudgeTokenUsage(outcomes []JudgeOutcome, configName string) []tokenusage.Entry {
	var entries []tokenusage.Entry
	for _, outcome := range outcomes {
		session := outcome.Session
		if session == nil && outcome.Result != nil {
			session = outcome.Result.JudgeSession
		}
		entries = append(entries, usageEntryFromSession(
			tokenusage.RoleJudge, configName, outcome.ID, outcome.Type, session,
		))
	}
	return entries
}

func plannedJudgeTokenUsage(plan config.JudgePlan, result *EvalResult, configName string) []tokenusage.Entry {
	session := result.JudgeSession
	if session == nil && result.Grading != nil {
		session = result.Grading.JudgeSession
	}
	var entries []tokenusage.Entry
	for _, member := range plan.Judges {
		if member.Type == "" {
			continue
		}
		id := member.ID
		if id == "" {
			id = member.Type
		}
		entries = append(entries, usageEntryFromSession(
			tokenusage.RoleJudge, configName, id, member.Type, session,
		))
	}
	return entries
}

func usageEntryFromSession(role, configName, judgeID, judgeType string, session *agent.SessionResult) tokenusage.Entry {
	entry := tokenusage.Entry{
		Role:          role,
		Configuration: configName,
		JudgeID:       judgeID,
		JudgeType:     judgeType,
	}
	if session == nil {
		return entry
	}
	entry.Provider = session.AppliedProvider
	entry.Model = firstNonEmptyString(session.Model, session.AppliedModel)
	if counts := session.ReportedUsage(); counts != nil {
		entry.Counts = *counts
	}
	return entry
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
