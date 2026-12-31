package report

import (
	"context"
	"encoding/json"
	"html/template"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/judge"
)

func TestComparisonExtendsOriginalCaseDetails(t *testing.T) {
	t.Parallel()
	input := Input{SkillName: "example", CaseResults: []CaseResult{
		{CaseID: "shared", Status: judge.StatusPass, Configuration: "with_skill", Prompt: "original prompt", Response: "original response"},
		{CaseID: "shared", Status: judge.StatusFail, Configuration: "without_skill", Response: "reference response"},
	}}
	runs := []ComparisonRun{{Label: "first", Input: input}, {Label: "</script><script>alert(1)</script>", Input: input}}
	output, err := RenderComparisonHTML(runs, template.HTML("<p>Comparison marker</p>"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Comparison marker", "comparison-run", "original prompt", "original response", "reference response", "Formal Grades", "Your Feedback", "panel-benchmark"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("original report feature missing: %s", want)
		}
	}
	if strings.Contains(string(output), "</script><script>alert(1)") {
		t.Fatal("run label escaped its JSON script context")
	}
	path := filepath.Join(t.TempDir(), "report.html")
	if err := (&HTMLReporter{OutputPath: path}).Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	legacy, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacy), "comparison-run") || strings.Contains(string(legacy), "Comparison marker") {
		t.Fatal("comparison controls leaked into legacy report")
	}
}

func TestCrossFileDetailsUseCanonicalPrimaryResults(t *testing.T) {
	t.Parallel()
	const (
		withSkill    = "with_skill"
		withoutSkill = "without_skill"
	)
	input := Input{CaseResults: []CaseResult{
		{CaseID: "shared", Configuration: withSkill, Status: judge.StatusPass, Response: "with skill answer"},
		{CaseID: "shared", Configuration: "custom", Status: judge.StatusFail, Response: "custom answer"},
		{CaseID: "shared", Configuration: withoutSkill, Status: judge.StatusFail, Response: "without skill answer"},
		{CaseID: "fallback", Configuration: withoutSkill, Status: judge.StatusPass},
	}}
	output, err := RenderComparisonHTML([]ComparisonRun{{Label: "input.json", Input: input}}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, assignment, found := strings.Cut(string(output), "var comparisonRuns = ")
	if !found {
		t.Fatal("comparison payload missing")
	}
	var runs []struct {
		Primary []embeddedCase `json:"primary_cases"`
	}
	if err := json.NewDecoder(strings.NewReader(assignment)).Decode(&runs); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || len(runs[0].Primary) != 2 {
		t.Fatalf("incorrect primary payload: %+v", runs)
	}
	if cr := runs[0].Primary[0]; cr.Configuration != withSkill || cr.Response != "with skill answer" {
		t.Fatalf("interactive viewer did not prefer with_skill: %+v", cr)
	}
	if runs[0].Primary[1].Configuration != withoutSkill {
		t.Fatal("without_skill-only fallback lost")
	}
}

func TestRenderComparisonHTML_AllowlistsTurnStatusClass(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report renderer")
	}
	output, err := RenderComparisonHTML([]ComparisonRun{{
		Label: "attacker.json",
		Input: Input{CaseResults: []CaseResult{{
			CaseID: `case-"quoted"`,
			Status: judge.StatusPass,
			TurnResults: []CaseTurnResult{
				{TurnNumber: 1, Status: `completed"><img src=x onerror=alert(1)>`},
				{TurnNumber: 2, Status: "constructor"},
				{TurnNumber: 3, Status: "pending"},
				{TurnNumber: 4, Status: ""},
				{TurnNumber: 5, Status: "failed"},
			},
		}}},
	}}, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", `
const assert = require('node:assert/strict');
const vm = require('node:vm');
const html = require('node:fs').readFileSync(0, 'utf8');
const elements = new Map();
function makeEl() {
  let text = '';
  const el = {
    style: {},
    innerHTML: '',
    querySelector() { return makeEl(); },
    set textContent(v) { text = String(v); this.innerHTML = text.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;'); },
    get textContent() { return text; }
  };
  return el;
}
const ctx = {
  document: {
    getElementById(id) { if (!elements.has(id)) elements.set(id, makeEl()); return elements.get(id); },
    createElement: makeEl
  }
};
vm.createContext(ctx);
const runsStart = html.indexOf('var comparisonRuns = ');
vm.runInContext(html.slice(runsStart, html.indexOf(';\n', runsStart) + 1), ctx);
const statusStart = html.indexOf('function turnStatusClass(');
vm.runInContext(html.slice(statusStart, html.indexOf('function renderGrades(', statusStart)), ctx);
const escStart = html.indexOf('function esc(');
vm.runInContext(html.slice(escStart, html.indexOf('document.addEventListener(', escStart)), ctx);

const c = ctx.comparisonRuns[0].primary_cases[0];
ctx.renderResponse(c);
const body = elements.get('response-body').innerHTML;
assert.doesNotMatch(body, /<img/i);
assert.doesNotMatch(body, /function Object/);
assert.ok(body.includes('<span class="turn-status">completed&quot;&gt;&lt;img src=x onerror=alert(1)&gt;</span>'));
assert.ok(body.includes('<span class="turn-status">constructor</span>'));
assert.ok(body.includes('<span class="turn-status">pending</span>'));
assert.ok(body.includes('<span class="turn-status ts-completed">completed</span>'));
assert.ok(body.includes('<span class="turn-status ts-failed">failed</span>'));
assert.equal(ctx.esc(c.id), 'case-&quot;quoted&quot;');
`)
	cmd.Stdin = strings.NewReader(string(output))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node vm check failed: %v\n%s", err, out)
	}
}
