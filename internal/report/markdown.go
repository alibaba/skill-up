package report

import (
	"context"
	"fmt"
	"html"
	"io"
	"strings"

	"github.com/alibaba/skill-up/internal/judge"
)

// MarkdownReporter writes concise human-readable Markdown summaries.
type MarkdownReporter struct {
	// OutputPath is the file path to write the Markdown report.
	// If empty, writes to stdout.
	OutputPath string
}

// Write implements the Reporter interface.
func (r *MarkdownReporter) Write(_ context.Context, in Input) error {
	var sb strings.Builder

	writeMarkdownHeader(&sb, in)
	writeMarkdownSummary(&sb, in)
	writeMarkdownCases(&sb, in)
	writeMarkdownJudgeDetails(&sb, in)
	writeMarkdownFailureDetails(&sb, in)

	return writeToOutput(r.OutputPath, "markdown report", func(w io.Writer) error {
		if _, err := w.Write([]byte(sb.String())); err != nil {
			return fmt.Errorf("write markdown report: %w", err)
		}
		return nil
	})
}

func writeMarkdownJudgeDetails(sb *strings.Builder, in Input) {
	for _, cr := range in.CaseResults {
		if len(cr.JudgeResults) == 0 {
			continue
		}
		fmt.Fprintf(sb, "### %s: gates and judges\n\n", markdownText(cr.CaseID))
		if cr.Gates != nil {
			fmt.Fprintf(sb, "- Gates: %t\n", cr.Gates.Passed)
			for _, failure := range cr.Gates.Failures {
				fmt.Fprintf(sb, "  - %s: %s\n", markdownText(failure.Rule), markdownText(failure.Detail))
			}
		}
		for _, member := range cr.JudgeResults {
			fmt.Fprintf(sb, "- %s (%s): %s", markdownText(member.ID), markdownText(member.Type), member.Status)
			if member.Result != nil {
				fmt.Fprintf(sb, ", %d/%d assertions", member.Result.Summary.Passed, member.Result.Summary.Total)
			}
			if member.Error != "" {
				fmt.Fprintf(sb, ", %s", markdownText(member.Error))
			}
			if member.SkipReason != "" {
				fmt.Fprintf(sb, ", %s", markdownText(member.SkipReason))
			}
			sb.WriteString("\n")
			if member.Result != nil {
				for _, assertion := range member.Result.AssertionResults {
					fmt.Fprintf(sb, "  - %s: %s", markdownAssertionStatus(assertion), markdownText(assertion.Text))
					if assertion.Evidence != "" {
						fmt.Fprintf(sb, " — %s", markdownText(assertion.Evidence))
					}
					sb.WriteString("\n")
				}
			}
		}
		sb.WriteString("\n")
	}
}

func markdownAssertionStatus(assertion judge.AssertionResult) judge.Status {
	if assertion.Skipped {
		return judge.StatusSkip
	}
	if assertion.Passed {
		return judge.StatusPass
	}
	return judge.StatusFail
}

func writeMarkdownHeader(sb *strings.Builder, in Input) {
	fmt.Fprintf(sb, "# Skill Report: %s\n\n", markdownText(in.SkillName))
	if in.EngineName != "" {
		fmt.Fprintf(sb, "- **Engine**: %s\n", markdownText(in.EngineName))
	}
	if in.ModelName != "" {
		fmt.Fprintf(sb, "- **Model**: %s\n", markdownText(in.ModelName))
	}
	if protocol := configurationProtocol(in); protocol != "" {
		fmt.Fprintf(sb, "- **Protocol**: %s\n", markdownText(protocol))
	}
	if requested := agentConfigurationModel(in.RequestedConfiguration); requested != "" {
		fmt.Fprintf(sb, "- **Requested Model**: %s\n", markdownText(requested))
	}
	if in.AppliedConfiguration != nil {
		applied := agentConfigurationModel(in.AppliedConfiguration)
		if applied == "" && in.RequestedConfiguration != nil && in.RequestedConfiguration.Model != "" {
			applied = "none (delegated to local/default selection)"
		}
		if applied != "" {
			fmt.Fprintf(sb, "- **Applied Model**: %s\n", markdownText(applied))
		}
	}
	observed := agentConfigurationModel(in.ObservedConfiguration)
	if observed == "" {
		observed = "unknown"
	}
	fmt.Fprintf(sb, "- **Observed Model**: %s\n", markdownText(observed))
	if requestedVersion := agentConfigurationVersion(in.RequestedConfiguration); requestedVersion != "" {
		fmt.Fprintf(sb, "- **Requested Version**: %s\n", markdownText(requestedVersion))
	}
	if appliedVersion := agentConfigurationVersion(in.AppliedConfiguration); appliedVersion != "" {
		fmt.Fprintf(sb, "- **Applied Version**: %s\n", markdownText(appliedVersion))
	}
	if observedVersion := agentConfigurationVersion(in.ObservedConfiguration); observedVersion != "" {
		fmt.Fprintf(sb, "- **Observed Version**: %s\n", markdownText(observedVersion))
	}
	sb.WriteString("\n")
}

func writeMarkdownSummary(sb *strings.Builder, in Input) {
	primary := in
	primary.CaseResults = in.PrimaryCaseResults()
	sb.WriteString("## Summary\n\n")
	sb.WriteString("| Metric | Value |\n")
	sb.WriteString("|---|---:|\n")
	fmt.Fprintf(sb, "| Total Cases | %d |\n", len(primary.CaseResults))
	fmt.Fprintf(sb, "| Passed | %d |\n", markdownCountByStatus(primary, judge.StatusPass))
	fmt.Fprintf(sb, "| Failed | %d |\n", markdownCountByStatus(primary, judge.StatusFail))
	fmt.Fprintf(sb, "| Errors | %d |\n", markdownCountByStatus(primary, judge.StatusError))
	fmt.Fprintf(sb, "| Skipped | %d |\n", markdownCountByStatus(primary, judge.StatusSkip))
	fmt.Fprintf(sb, "| Pass Rate | %.1f%% |\n", in.OverallPassRate()*100)
	fmt.Fprintf(sb, "| Evaluation Wall Time | %s |\n", markdownDuration(in.TotalDuration().Milliseconds()))
	fmt.Fprintf(sb, "| Tested Agent Tokens | %d |\n", in.TotalTokens)
	fmt.Fprintf(sb, "| Judge Tokens | %d |\n", in.JudgeTokens)
	fmt.Fprintf(sb, "| Overall Tokens | %d |\n\n", in.TotalTokens+in.JudgeTokens)
}

func writeMarkdownCases(sb *strings.Builder, in Input) {
	sb.WriteString("## Cases\n\n")
	if markdownHasJudgeMetrics(in) {
		writeMarkdownCasesWithJudgeMetrics(sb, in)
		return
	}
	sb.WriteString("| Case | Title | Configuration | Status | Agent Time | Input Tokens | Output Tokens | Agent Tokens | Turns |\n")
	sb.WriteString("|---|---|---|---|---:|---:|---:|---:|---:|\n")
	for _, cr := range in.CaseResults {
		fmt.Fprintf(sb, "| %s | %s | %s | %s | %s | %d | %d | %d | %d |\n",
			markdownTableCell(cr.CaseID),
			markdownTableCell(cr.Title),
			markdownTableCell(cr.Configuration),
			markdownTableCell(string(cr.Status)),
			markdownDuration(cr.DurationMs),
			cr.InputTokens,
			cr.OutputTokens,
			cr.InputTokens+cr.OutputTokens,
			cr.Turns,
		)
	}
	sb.WriteString("\n")
}

func writeMarkdownCasesWithJudgeMetrics(sb *strings.Builder, in Input) {
	sb.WriteString("| Case | Title | Configuration | Status | Agent Time | Input Tokens | Output Tokens | Agent Tokens | Judge Time | Judge Tokens | Turns |\n")
	sb.WriteString("|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, cr := range in.CaseResults {
		fmt.Fprintf(sb, "| %s | %s | %s | %s | %s | %d | %d | %d | %s | %d | %d |\n",
			markdownTableCell(cr.CaseID),
			markdownTableCell(cr.Title),
			markdownTableCell(cr.Configuration),
			markdownTableCell(string(cr.Status)),
			markdownDuration(cr.DurationMs),
			cr.InputTokens,
			cr.OutputTokens,
			cr.InputTokens+cr.OutputTokens,
			markdownDuration(cr.JudgeDurationMs),
			cr.JudgeInputTokens+cr.JudgeOutputTokens,
			cr.Turns,
		)
	}
	sb.WriteString("\n")
}

func markdownHasJudgeMetrics(in Input) bool {
	for _, cr := range in.CaseResults {
		if cr.JudgeDurationMs != 0 || cr.JudgeInputTokens != 0 || cr.JudgeOutputTokens != 0 {
			return true
		}
	}
	return false
}

func writeMarkdownFailureDetails(sb *strings.Builder, in Input) {
	var details strings.Builder
	for _, cr := range in.CaseResults {
		if cr.Status != judge.StatusFail && cr.Status != judge.StatusError {
			continue
		}
		writeMarkdownCaseDetails(&details, cr)
	}
	if details.Len() == 0 {
		return
	}
	sb.WriteString("## Failure and Error Details\n\n")
	sb.WriteString(details.String())
}

func writeMarkdownCaseDetails(sb *strings.Builder, cr CaseResult) {
	fmt.Fprintf(sb, "### %s\n\n", markdownText(cr.CaseID))
	if cr.Error != "" {
		fmt.Fprintf(sb, "- Error: %s\n", markdownText(cr.Error))
	}
	if cr.Grading != nil && cr.Grading.ErrorReason != nil && *cr.Grading.ErrorReason != "" {
		fmt.Fprintf(sb, "- Error Reason: %s\n", markdownText(*cr.Grading.ErrorReason))
	}
	if cr.Grading != nil {
		for _, ar := range cr.Grading.AssertionResults {
			if ar.Passed {
				continue
			}
			label := "Failed"
			if markdownAssertionStatus(ar) == judge.StatusSkip {
				label = "Skipped"
			}
			fmt.Fprintf(sb, "- %s: %s\n", label, markdownText(ar.Text))
			if ar.Evidence != "" {
				fmt.Fprintf(sb, "  - Evidence: %s\n", markdownText(ar.Evidence))
			}
		}
	}
	for _, tr := range cr.TurnResults {
		if tr.Status == "" || tr.Status == "completed" {
			continue
		}
		fmt.Fprintf(sb, "- Turn %d: status=%s", tr.TurnNumber, markdownText(tr.Status))
		if tr.Reason != "" {
			fmt.Fprintf(sb, " reason=%s", markdownText(tr.Reason))
		}
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
}

func markdownCountByStatus(in Input, status judge.Status) int {
	count := 0
	for _, cr := range in.CaseResults {
		if cr.Status == status {
			count++
		}
	}
	return count
}

func markdownDuration(ms int64) string {
	return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
}

// markdownCodeSpanEnd returns the end of a span delimited by equal-sized runs.
func markdownCodeSpanEnd(s string, width int) int {
	if width == 0 {
		return 0
	}
	for end := width; end < len(s); {
		i := strings.IndexByte(s[end:], '`')
		if i < 0 {
			break
		}
		i += end
		n := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		end = i + n
		if n == width {
			return end
		}
	}
	return 0
}

func markdownTableCell(s string) string {
	s = markdownText(s)
	s = strings.ReplaceAll(s, "|", `\|`)
	if s == "" {
		return "-"
	}
	return s
}

// markdownBenchmarkCell renders s as one GFM table cell and keeps its inline
// Markdown. Code spans are copied literally, apart from the pipe escape the
// table needs, because HTML entities and backslash escapes do not work inside
// them. Elsewhere existing backslash escapes are kept and HTML is escaped. A
// backslash before a pipe stays visible, so regex assertions read as written.
func markdownBenchmarkCell(s string) string {
	s = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(s))
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && isMarkdownEscapable(s[i+1]):
			writeMarkdownEscape(&b, s[i+1])
			i += 2
		case c == '`':
			width := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
			end := markdownCodeSpanEnd(s[i:], width)
			if end == 0 {
				end = width
			}
			b.WriteString(strings.ReplaceAll(s[i:i+end], "|", `\|`))
			i += end
		case c == '|':
			b.WriteString(`\|`)
			i++
		case c == '<' || c == '>' || c == '&':
			b.WriteString(html.EscapeString(s[i : i+1]))
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	if b.Len() == 0 {
		return "-"
	}
	return b.String()
}

// writeMarkdownEscape writes an escaped ASCII punctuation character.
func writeMarkdownEscape(b *strings.Builder, c byte) {
	switch c {
	case '|':
		b.WriteString(`\\\|`)
	case '<', '>', '&':
		// The entity shows the same character as the escape.
		b.WriteString(html.EscapeString(string(c)))
	default:
		b.WriteByte('\\')
		b.WriteByte(c)
	}
}

// isMarkdownEscapable reports whether a backslash before c is a Markdown escape.
func isMarkdownEscapable(c byte) bool {
	return c < 0x80 && strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", c) >= 0
}

func markdownText(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return html.EscapeString(strings.TrimSpace(s))
}
