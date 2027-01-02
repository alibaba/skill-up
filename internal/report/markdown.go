package report

import (
	"context"
	"fmt"
	"html"
	"io"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/redact"
	"github.com/alibaba/skill-up/internal/tokenusage"
)

const markdownUnknown = "unknown"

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
	writeMarkdownTokenUsage(&sb, in)
	writeMarkdownCases(&sb, in)
	writeMarkdownJudgeDetails(&sb, in)
	writeMarkdownResultDetails(&sb, in)

	return writeToOutput(r.OutputPath, "markdown report", func(w io.Writer) error {
		if _, err := w.Write([]byte(sb.String())); err != nil {
			return fmt.Errorf("write markdown report: %w", err)
		}
		return nil
	})
}

func writeMarkdownJudgeDetails(sb *strings.Builder, in Input) {
	headings := markdownCaseHeadings(in)
	for i, cr := range in.CaseResults {
		if len(cr.JudgeResults) == 0 {
			continue
		}
		fmt.Fprintf(sb, "### %s: gates and judges\n\n", headings[i])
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
		observed = markdownUnknown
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

func writeMarkdownTokenUsage(sb *strings.Builder, in Input) {
	tokenUsage := resolveTokenUsageTotals(in.TokenUsage)
	if tokenUsage == nil || tokenUsage.Empty() {
		return
	}
	sb.WriteString("## Token Usage\n\n")
	sb.WriteString("| Role | Configuration | Judge | Provider | Model | Input | Output | Cache Read | Cache Write | Total |\n")
	sb.WriteString("|---|---|---|---|---|---:|---:|---:|---:|---:|\n")
	for _, entry := range tokenUsage.EvaluatedAgent {
		writeMarkdownTokenUsageEntry(sb, entry)
	}
	for _, entry := range tokenUsage.Judges {
		writeMarkdownTokenUsageEntry(sb, entry)
	}
	for _, entry := range tokenUsage.UserSimulator {
		writeMarkdownTokenUsageEntry(sb, entry)
	}
	sb.WriteString("\nNote: cache read/write are components of Input; Total is the reported total, or Input + Output when not reported.\n\n")
}

func writeMarkdownTokenUsageEntry(sb *strings.Builder, entry tokenusage.Entry) {
	role := markdownTokenRole(entry.Role)
	judgeLabel := ""
	if entry.JudgeID != "" {
		judgeLabel = entry.JudgeID
		if entry.JudgeType != "" {
			judgeLabel += " (" + entry.JudgeType + ")"
		}
	} else if entry.JudgeType != "" {
		judgeLabel = entry.JudgeType
	}
	provider := entry.Provider
	if provider == "" {
		provider = markdownUnknown
	}
	model := entry.Model
	if model == "" {
		model = markdownUnknown
	}
	partialSuffix := ""
	if entry.Partial {
		partialSuffix = " (partial)"
	}
	fmt.Fprintf(sb, "| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
		markdownTableCell(role),
		markdownTableCell(entry.Configuration),
		markdownTableCell(judgeLabel),
		markdownTableCell(provider),
		markdownTableCell(model),
		markdownTokenCount(entry.InputTokens, partialSuffix),
		markdownTokenCount(entry.OutputTokens, partialSuffix),
		markdownTokenCount(entry.CacheReadTokens, partialSuffix),
		markdownTokenCount(entry.CacheWriteTokens, partialSuffix),
		markdownTokenTotal(entry.Counts),
	)
}

func markdownTokenRole(role string) string {
	switch role {
	case tokenusage.RoleEvaluatedAgent:
		return "Evaluated agent"
	case tokenusage.RoleJudge:
		return "Judge"
	case tokenusage.RoleUserSimulator:
		return "User simulator"
	default:
		return role
	}
}

func markdownTokenCount(value *int, partialSuffix string) string {
	if value == nil {
		return markdownUnknown
	}
	return strconv.Itoa(*value) + partialSuffix
}

func markdownTokenTotal(counts tokenusage.Counts) string {
	total := markdownUnknown
	if counts.TotalTokens != nil {
		total = strconv.Itoa(*counts.TotalTokens)
	}
	if total != markdownUnknown && counts.Partial {
		total += " (partial)"
	}
	return total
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

func writeMarkdownResultDetails(sb *strings.Builder, in Input) {
	var details, skips strings.Builder
	headings := markdownCaseHeadings(in)
	for i, cr := range in.CaseResults {
		switch cr.Status {
		case judge.StatusFail, judge.StatusError:
			writeMarkdownCaseDetails(&details, headings[i], cr)
		case judge.StatusSkip:
			if cr.Grading == nil || cr.Grading.SkipReason == nil {
				continue
			}
			if reason := markdownText(*cr.Grading.SkipReason); reason != "" {
				fmt.Fprintf(&skips, "- %s: %s\n", headings[i], reason)
			}
		}
	}
	if details.Len() > 0 {
		sb.WriteString("## Failure and Error Details\n\n")
		sb.WriteString(details.String())
	}
	if skips.Len() > 0 {
		sb.WriteString("## Skip Reasons\n\n")
		sb.WriteString(skips.String())
		sb.WriteString("\n")
	}
}

// markdownCaseHeadings returns the heading text for each case result. When the
// results hold more than one configuration, as a benchmark run's with_skill
// and without_skill results do, each heading names its configuration so the
// sections for one case can be told apart.
func markdownCaseHeadings(in Input) []string {
	configurations := make(map[string]struct{})
	for _, cr := range in.CaseResults {
		configurations[cr.Configuration] = struct{}{}
	}
	headings := make([]string, len(in.CaseResults))
	for i, cr := range in.CaseResults {
		headings[i] = markdownText(cr.CaseID)
		if len(configurations) > 1 && cr.Configuration != "" {
			headings[i] += " (" + markdownText(cr.Configuration) + ")"
		}
	}
	return headings
}

func writeMarkdownCaseDetails(sb *strings.Builder, heading string, cr CaseResult) {
	fmt.Fprintf(sb, "### %s\n\n", heading)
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

func markdownTableCell(s string) string {
	s = markdownText(s)
	s = strings.ReplaceAll(s, "|", `\|`)
	if s == "" {
		return "-"
	}
	return s
}

// markdownBenchmarkCell keeps s inside one GFM table cell and changes nothing
// else: inline Markdown, links and HTML render as they would unescaped. Only
// pipes are escaped. Outside code spans, the backslashes before a pipe are
// doubled so a regex such as `a\|b` still shows its backslash; inside a code
// span, the table's own escape is enough because the renderer removes it
// before the span is read. GitHub and goldmark render both forms the same way.
func markdownBenchmarkCell(s string) string {
	s = redact.Text(s)
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	inCode := markdownCodeSpanBytes(s)
	var b strings.Builder
	for i := 0; i < len(s); {
		switch c := s[i]; c {
		case '\\':
			run := len(s[i:]) - len(strings.TrimLeft(s[i:], `\`))
			if i+run < len(s) && s[i+run] == '|' && !inCode[i+run] {
				b.WriteString(strings.Repeat(`\`, 2*run) + `\|`)
				i += run + 1
				continue
			}
			b.WriteString(s[i : i+run])
			i += run
		case '|':
			b.WriteString(`\|`)
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// markdownCodeSpanBytes marks the bytes of s that a Markdown parser reads as
// code span content. Parsing, rather than pairing backticks by hand, keeps a
// backtick in a link destination or an escaped backtick from opening a span.
func markdownCodeSpanBytes(s string) []bool {
	inCode := make([]bool, len(s))
	if !strings.Contains(s, "`") {
		return inCode
	}
	// The leading letter keeps s in one paragraph, so indentation or a list
	// marker at its start cannot turn it into another block.
	const prefix = "a"
	src := []byte(prefix + s)
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || n.Kind() != ast.KindCodeSpan {
			return ast.WalkContinue, nil
		}
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			if t, ok := c.(*ast.Text); ok {
				for i := t.Segment.Start; i < t.Segment.Stop; i++ {
					inCode[i-len(prefix)] = true
				}
			}
		}
		return ast.WalkSkipChildren, nil
	})
	return inCode
}

func markdownText(s string) string {
	s = redact.Text(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return html.EscapeString(strings.TrimSpace(s))
}
