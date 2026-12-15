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
	if result.userSimulatorUsage != nil {
		entry := *result.userSimulatorUsage
		entry.Role = tokenusage.RoleUserSimulator
		entry.Configuration = configName
		report.UserSimulator = []tokenusage.Entry{entry}
	}
	if len(result.JudgeResults) > 0 {
		for _, outcome := range result.JudgeResults {
			session := outcome.Session
			if session == nil && outcome.Result != nil {
				session = outcome.Result.JudgeSession
			}
			report.Judges = append(report.Judges, usageEntryFromSession(
				tokenusage.RoleJudge, configName, outcome.ID, outcome.Type, session,
			))
		}
	} else if plan, err := config.ResolveJudgePlan(e.evalCfg, caseCfg); err == nil {
		for _, member := range plan.Judges {
			if member.Type == "" {
				continue
			}
			id := member.ID
			if id == "" {
				id = member.Type
			}
			session := result.JudgeSession
			if session == nil && result.Grading != nil {
				session = result.Grading.JudgeSession
			}
			report.Judges = append(report.Judges, usageEntryFromSession(
				tokenusage.RoleJudge, configName, id, member.Type, session,
			))
		}
	}
	result.TokenUsage = report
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
