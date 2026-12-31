package report

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestHTMLReportFeedbackHandlesRejectedSave runs the report page's feedback
// functions against a server that answers each POST with the given status.
func TestHTMLReportFeedbackHandlesRejectedSave(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report feedback script")
	}
	path := filepath.Join(t.TempDir(), "report.html")
	if err := (&HTMLReporter{OutputPath: path}).Write(context.Background(), sampleInput()); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const saved = "Your feedback has been saved."
	const notSaved = "The server couldn't save your feedback. A download of feedback.json was requested."
	for _, tt := range []struct {
		status        int
		wantAutosave  string
		wantDownloads string
		wantDialog    string
	}{
		{200, "Saved", "0", saved},
		{501, "Will download on submit", "1", notSaved},
		{500, "Will download on submit", "1", notSaved},
	} {
		cmd := exec.CommandContext(t.Context(), node, "-e", `
const assert = require('node:assert/strict');
const page = require('node:fs').readFileSync(0, 'utf8');
const script = page.slice(page.lastIndexOf('<script>') + 8, page.lastIndexOf('</script>'));
const start = script.indexOf('function toggleGrades()');
const end = script.indexOf('function closeDoneDialog()');
const status = Number(process.argv[1]);
const elements = {};
const el = id => elements[id] || (elements[id] = {value: 'needs a second look', textContent: '', classList: {add() {}, remove() {}}});
let downloads = 0;
const context = {
  clearTimeout, feedbackTimer: null,
  DATA: {cases: [{id: 'case-1'}]}, currentIndex: 0, feedbackMap: {},
  document: {getElementById: el, createElement: () => ({click() { downloads++; }})},
  fetch: () => Promise.resolve({ok: status >= 200 && status < 300, status}),
  Blob: function() {}, URL: {createObjectURL: () => 'blob:x', revokeObjectURL() {}},
};
require('node:vm').runInNewContext(script.slice(start, end) + '\nthis.save = saveCurrentFeedback; this.done = showDoneDialog;', context);
context.save();
setTimeout(() => {
  context.done();
  setTimeout(() => {
    process.stdout.write(el('feedback-status').textContent + '|' + downloads + '|' + el('done-message').textContent);
  }, 10);
}, 10);
`, strconv.Itoa(tt.status))
		cmd.Stdin = strings.NewReader(string(page))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("status %d: %v\n%s", tt.status, err, out)
		}
		if got, want := string(out), tt.wantAutosave+"|"+tt.wantDownloads+"|"+tt.wantDialog; got != want {
			t.Errorf("server status %d: autosave status|downloads|dialog = %q, want %q", tt.status, got, want)
		}
	}
}

func TestHTMLReportSubmitCancelsPendingAutosave(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report feedback script")
	}
	path := filepath.Join(t.TempDir(), "report.html")
	if err := (&HTMLReporter{OutputPath: path}).Write(t.Context(), sampleInput()); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", `
const page = require('node:fs').readFileSync(process.argv[1], 'utf8');
const script = page.slice(page.lastIndexOf('<script>') + 8, page.lastIndexOf('</script>'));
const statuses = [], timers = new Set();
const feedback = {value: 'final note', addEventListener(_, fn) { this.edit = fn; }};
const context = {
  document: {
    addEventListener() {},
    getElementById: id => id === 'feedback' ? feedback : {style: {}, classList: {add() {}, remove() {}}},
  },
  setTimeout(fn) { timers.add(fn); return fn; },
  clearTimeout(fn) { timers.delete(fn); },
  async fetch(_, options) {
    if (!options) return {json: async () => ({})};
    statuses.push(JSON.parse(options.body).status);
    return {ok: true};
  },
};
require('node:vm').runInNewContext(script.replace(/init\(\);\s*$/, ''), context);
context.renderCaseList = context.showCase = () => {};
context.init();
feedback.edit();
context.showDoneDialog();
setImmediate(() => {
  for (const fn of timers) fn();
  process.stdout.write(statuses.join(','));
});
`, path)
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "complete" {
		t.Fatalf("expected only the final feedback POST while the dialog is open, got %s (err %v)", out, err)
	}
}

// TestComparisonFeedbackDialogNamesTheDownload checks that the comparison
// view, which only downloads feedback, does not claim it was saved.
func TestComparisonFeedbackDialogNamesTheDownload(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required to execute HTML report feedback script")
	}
	page, err := RenderComparisonHTML([]ComparisonRun{{Label: "first", Input: sampleInput()}, {Label: "second", Input: sampleInput()}}, "")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", `
const page = require('node:fs').readFileSync(0, 'utf8');
const script = page.slice(page.lastIndexOf('<script>') + 8, page.lastIndexOf('</script>'));
const start = script.indexOf('function showDoneDialog()');
const end = script.indexOf('function closeDoneDialog()');
const elements = {'comparison-run': {value: '1'}};
const el = id => elements[id] || (elements[id] = {value: '', textContent: '', classList: {add() {}, remove() {}}});
let downloads = 0;
const context = {
  clearTimeout, feedbackTimer: null,
  DATA: {cases: [{id: 'case-1'}]}, currentIndex: 0, feedbackMap: {}, comparisonRuns: [{label: 'first'}, {label: 'second'}],
  document: {getElementById: el, createElement: () => ({click() { downloads++; }})},
  Blob: function() {}, URL: {createObjectURL: () => 'blob:x', revokeObjectURL() {}},
};
require('node:vm').runInNewContext(script.slice(start, end) + '\nshowDoneDialog();', context);
process.stdout.write(downloads + '|' + el('done-message').textContent);
`)
	cmd.Stdin = strings.NewReader(string(page))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got, want := string(out), "1|A download of feedback-2.json was requested."; got != want {
		t.Errorf("downloads|dialog = %q, want %q", got, want)
	}
}
