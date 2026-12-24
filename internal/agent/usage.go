package agent

import "github.com/alibaba/skill-up/internal/tokenusage"

// ReportedUsage returns the token counters reported for this session, or nil
// when the agent reported none. Legacy InputTokens/OutputTokens fallback keeps
// callers that only populate those fields working while preserving the
// unknown-versus-zero distinction when Usage is present.
func (r *SessionResult) ReportedUsage() *tokenusage.Counts {
	if r == nil {
		return nil
	}
	if r.Usage != nil {
		return r.Usage.Clone()
	}
	if r.InputTokens == 0 && r.OutputTokens == 0 {
		return nil
	}
	counts := &tokenusage.Counts{}
	if r.InputTokens != 0 {
		counts.InputTokens = tokenusage.Ptr(r.InputTokens)
	}
	if r.OutputTokens != 0 {
		counts.OutputTokens = tokenusage.Ptr(r.OutputTokens)
	}
	return counts
}
