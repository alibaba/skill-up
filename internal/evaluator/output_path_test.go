package evaluator

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/internal/agent"
	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/judge"
	"github.com/alibaba/skill-up/internal/runtime"
)

func TestOutputDirectoryGuardsRejectEscapingCaseID(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outputDir := filepath.Join(root, "outputs")
	victimDir := filepath.Join(root, "victim")
	victimFile := filepath.Join(victimDir, "keep.txt")
	if err := os.MkdirAll(victimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victimFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newTestEvaluator(EvalOptions{OutputDir: outputDir})
	caseID := "../../victim"

	if got := e.prepareOutputDir(context.Background(), "with_skill", caseID, "agent/run"); got != "" {
		t.Fatalf("prepareOutputDir returned %q for an escaping case ID", got)
	}

	callbackCalled := false
	e.downloadOutputs(context.Background(), "with_skill", caseID, "workspace", func(*os.Root) error {
		callbackCalled = true
		return nil
	})
	if callbackCalled {
		t.Fatal("downloadOutputs invoked callback for an escaping case ID")
	}

	if data, err := os.ReadFile(victimFile); err != nil || string(data) != "keep" {
		t.Fatalf("victim file changed after rejected output paths: data=%q err=%v", data, err)
	}
}

func TestDownloadArtifactsIntoDirRejectsOutsideTarget(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	e := newTestEvaluator(EvalOptions{OutputDir: filepath.Join(root, "outputs")})
	target := filepath.Join(root, "outside")
	e.downloadArtifactsIntoDir(context.Background(), nil, "agent/run", target, nil)
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("downloadArtifactsIntoDir created outside target %s, stat err=%v", target, err)
	}
}

func TestDownloadArtifactRedactsBeforePublishing(t *testing.T) {
	value := "synthetic-collected-artifact-key-12345"
	t.Setenv("DASHSCOPE_API_KEY", value)
	rt := newNoneRuntimeWithFiles(t, map[string]string{"report.txt": "provider output " + value})
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := downloadIntoRoot(context.Background(), rt, root, "report.txt", "output.txt"); err != nil {
		t.Fatal(err)
	}
	data, err := root.ReadFile("output.txt")
	if err != nil || strings.Contains(string(data), value) || !strings.Contains(string(data), "REDACTED") {
		t.Fatal("collected artifact exposed credential")
	}
}

const (
	linkTestCaseID = "case-a"
	linkTestConfig = "with_skill"
)

// linkTestRuntime serves report.txt for artifact downloads and lists it as the
// only workspace file, so no shell is needed to run collect_artifacts.
func linkTestRuntime(t *testing.T) *mockRuntime {
	t.Helper()
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "report.txt"), []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &mockRuntime{
		workspace: workspace,
		execFunc: func(context.Context, string, runtime.ExecOptions) (runtime.ExecResult, error) {
			return runtime.ExecResult{Stdout: "./report.txt\n"}, nil
		},
	}
}

func linkTestEvaluator(outputDir string) *defaultEvaluator {
	return newTestEvaluator(EvalOptions{
		OutputDir: outputDir,
		EvalCfg: &config.EvalConfig{
			Environment: config.Environment{Type: "none"},
			Cases:       config.CasesConfig{Defaults: config.CaseDefaults{CollectArtifacts: []string{"**"}}},
		},
	})
}

func linkTestSession(files ...string) *agent.SessionResult {
	return &agent.SessionResult{Artifacts: &agent.SessionArtifacts{GeneratedFiles: files}}
}

// snapshotTree records every entry below dir: directories, symbolic links with
// their target, and regular files with their content.
func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			entries[rel] = "dir"
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			entries[rel] = "link to " + target
		default:
			data, err := os.ReadFile(path) // #nosec G304,G122 -- test reads a controlled temp tree
			if err != nil {
				return err
			}
			entries[rel] = "file " + string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", dir, err)
	}
	return entries
}

// plantOutsideLink builds an output tree in which components[linkAt] is a
// symbolic link to a directory outside the output root, and returns both
// directories together with the path the rest of components resolves to
// outside the root when the link is followed. The link target is relative:
// os.Root refuses every absolute target, so only a relative one shows that
// leaving the root is what gets refused.
func plantOutsideLink(t *testing.T, components []string, linkAt int) (outputDir, outsideDir, followed string) {
	t.Helper()
	base := t.TempDir()
	outputDir = filepath.Join(base, "output")
	outsideDir = filepath.Join(base, "outside")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "keep.txt"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(append([]string{outputDir}, components[:linkAt+1]...)...)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	target, err := filepath.Rel(filepath.Dir(link), outsideDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	return outputDir, outsideDir, filepath.Join(append([]string{outsideDir}, components[linkAt+1:]...)...)
}

// outputOperation is one evaluator entry point that removes, creates or writes
// below the output root.
type outputOperation struct {
	name       string
	components []string // directory the operation targets, below the output root
	resets     bool     // the operation clears that directory before using it
	// run reports whether the operation went ahead with its target.
	run func(e *defaultEvaluator, rt *mockRuntime, targetDir string) bool
}

func outputOperations() []outputOperation {
	ctx := context.Background()
	agentRun := []string{linkTestCaseID, linkTestConfig, "outputs", "agent", "run"}
	return []outputOperation{
		{
			name: "prepareOutputDir", components: agentRun, resets: true,
			run: func(e *defaultEvaluator, _ *mockRuntime, _ string) bool {
				return e.prepareOutputDir(ctx, linkTestConfig, linkTestCaseID, "agent/run") != ""
			},
		},
		{
			name: "downloadArtifacts", components: agentRun, resets: true,
			run: func(e *defaultEvaluator, rt *mockRuntime, _ string) bool {
				e.downloadArtifacts(ctx, rt, linkTestConfig, linkTestCaseID, "agent/run", linkTestSession("report.txt"))
				return rt.downloadFileCall.Load() > 0
			},
		},
		{
			name: "downloadArtifactsIntoDir", components: agentRun,
			run: func(e *defaultEvaluator, rt *mockRuntime, targetDir string) bool {
				e.downloadArtifactsIntoDir(ctx, rt, "agent/run", targetDir, linkTestSession("report.txt"))
				return rt.downloadFileCall.Load() > 0
			},
		},
		{
			name: "collectGlobArtifacts", components: []string{linkTestCaseID, linkTestConfig, "outputs", collectArtifactsSubdir}, resets: true,
			run: func(e *defaultEvaluator, rt *mockRuntime, _ string) bool {
				e.collectGlobArtifacts(ctx, rt, linkTestConfig, &config.CaseConfig{ID: linkTestCaseID})
				return rt.downloadFileCall.Load() > 0
			},
		},
		{
			name: "configureMetricsChannel", components: []string{linkTestCaseID, linkTestConfig, "outputs", "judge", "run"},
			run: func(e *defaultEvaluator, _ *mockRuntime, _ string) bool {
				sj := &judge.ScriptJudge{MetricSlots: []judge.MetricSlot{{}}}
				e.configureMetricsChannel(ctx, sj, linkTestConfig, &config.CaseConfig{ID: linkTestCaseID}, "judge/run")
				return sj.MetricsResultPath != ""
			},
		},
		{
			name: "turnScopedExecOptions", components: append(slices.Clone(agentRun), "turn-1"),
			run: func(e *defaultEvaluator, _ *mockRuntime, targetDir string) bool {
				_, err := e.turnScopedExecOptions(agent.ExecOptions{ArtifactDir: filepath.Dir(targetDir)}, 1)
				return err == nil
			},
		},
	}
}

// TestOutputOperationsStayInsideOutputRoot replaces each component of an
// operation's target path, in turn, with a symbolic link that leaves the
// output root. Nothing outside the root may be removed, created or written.
func TestOutputOperationsStayInsideOutputRoot(t *testing.T) {
	t.Parallel()

	for _, tt := range outputOperations() {
		for linkAt, component := range tt.components {
			t.Run(tt.name+"/link at "+component, func(t *testing.T) {
				t.Parallel()
				outputDir, outsideDir, followed := plantOutsideLink(t, tt.components, linkAt)
				if tt.resets {
					// Give a followed link something to remove. Operations that
					// only create or write get a bare directory instead, where
					// anything they add shows up.
					if err := os.MkdirAll(followed, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(followed, "stale.txt"), []byte("outside"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				targetDir := filepath.Join(append([]string{outputDir}, tt.components...)...)
				before := snapshotTree(t, outsideDir)

				wentAhead := tt.run(linkTestEvaluator(outputDir), linkTestRuntime(t), targetDir)

				if after := snapshotTree(t, outsideDir); !maps.Equal(before, after) {
					t.Fatalf("directory outside the output root changed:\nbefore: %v\nafter:  %v", before, after)
				}
				// A link in the middle of the path cannot be used at all. A link at
				// the end is only safe to replace when the operation clears its
				// target anyway; then it must end up as a real directory.
				wantAhead := tt.resets && linkAt == len(tt.components)-1
				if wentAhead != wantAhead {
					t.Fatalf("operation went ahead = %t, want %t", wentAhead, wantAhead)
				}
				if info, err := os.Lstat(targetDir); wantAhead && (err != nil || !info.IsDir()) {
					t.Fatalf("target %s is not a real directory inside the output root: info=%v err=%v", targetDir, info, err)
				}
			})
		}
	}
}

// downloadAsLink is a runtime download that reproduces linkSource as a symbolic
// link to linkTarget and writes every other source as a regular file holding
// its own name.
func downloadAsLink(linkSource, linkTarget string) func(context.Context, string, string) error {
	return func(_ context.Context, sourcePath, targetPath string) error {
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		if sourcePath == linkSource {
			return os.Symlink(linkTarget, targetPath)
		}
		return os.WriteFile(targetPath, []byte(sourcePath), 0o600) // #nosec G306,G703 -- test helper writes controlled temp targets
	}
}

// linkedFileCase is one way an artifact file can end up as, or behind, a link.
type linkedFileCase struct {
	name string
	// run performs the operation and returns the entries expected inside the
	// output root afterwards, relative to it, in snapshotTree's notation. An
	// empty value means the entry must not exist.
	run func(t *testing.T, e *defaultEvaluator, outputDir, outsideDir string) map[string]string
}

func linkedFileCases() []linkedFileCase {
	ctx := context.Background()
	agentRun := filepath.Join(linkTestCaseID, linkTestConfig, "outputs", "agent", "run")
	collected := filepath.Join(linkTestCaseID, linkTestConfig, "outputs", collectArtifactsSubdir)
	// intoDirHolding downloads report.txt into a target directory that already
	// holds that name as a link to a file outside the output root. linkTarget
	// turns the outside file's path into what the link stores.
	intoDirHolding := func(outsideName string, linkTarget func(linkDir, outsideFile string) string) func(*testing.T, *defaultEvaluator, string, string) map[string]string {
		return func(t *testing.T, e *defaultEvaluator, outputDir, outsideDir string) map[string]string {
			t.Helper()
			targetDir := filepath.Join(outputDir, agentRun)
			target := linkTarget(targetDir, filepath.Join(outsideDir, outsideName))
			plantFileLink(t, target, filepath.Join(targetDir, "report.txt"))
			e.downloadArtifactsIntoDir(ctx, linkTestRuntime(t), "agent/run", targetDir, linkTestSession("report.txt"))
			return map[string]string{filepath.Join(agentRun, "report.txt"): "link to " + target}
		}
	}
	absolute := func(_, outsideFile string) string { return outsideFile }
	relative := func(linkDir, outsideFile string) string {
		rel, err := filepath.Rel(linkDir, outsideFile)
		if err != nil {
			panic(err)
		}
		return rel
	}
	// collecting runs collect_artifacts against a workspace listing.
	collecting := func(e *defaultEvaluator, listing string, download func(context.Context, string, string) error) {
		rt := &mockRuntime{
			downloadFileFunc: download,
			execFunc: func(context.Context, string, runtime.ExecOptions) (runtime.ExecResult, error) {
				return runtime.ExecResult{Stdout: listing}, nil
			},
		}
		e.collectGlobArtifacts(ctx, rt, linkTestConfig, &config.CaseConfig{ID: linkTestCaseID})
	}
	return []linkedFileCase{
		{name: "absolute link to an existing file left in the target directory", run: intoDirHolding("keep.txt", absolute)},
		{name: "relative link to an existing file left in the target directory", run: intoDirHolding("keep.txt", relative)},
		{name: "absolute dangling link left in the target directory", run: intoDirHolding("created.txt", absolute)},
		{name: "relative dangling link left in the target directory", run: intoDirHolding("created.txt", relative)},
		{
			name: "session artifact downloaded as a link",
			run: func(_ *testing.T, e *defaultEvaluator, _, outsideDir string) map[string]string {
				rt := &mockRuntime{downloadFileFunc: downloadAsLink("first/report.txt", filepath.Join(outsideDir, "created.txt"))}
				e.downloadArtifacts(ctx, rt, linkTestConfig, linkTestCaseID, "agent/run", linkTestSession("first/report.txt", "second/report.txt"))
				return map[string]string{filepath.Join(agentRun, "report.txt"): "file second/report.txt"}
			},
		},
		{
			name: "collected file downloaded as a directory link",
			run: func(_ *testing.T, e *defaultEvaluator, _, outsideDir string) map[string]string {
				collecting(e, "./linked\n./linked/report.txt\n", downloadAsLink("linked", outsideDir))
				return map[string]string{filepath.Join(collected, "linked", "report.txt"): "file linked/report.txt"}
			},
		},
		{
			name: "collected file listed under a name that climbs out of the output root",
			run: func(_ *testing.T, e *defaultEvaluator, _, _ string) map[string]string {
				collecting(e, "./../../../../../outside/created.txt\n", downloadAsLink("", ""))
				return nil
			},
		},
		{
			name: "collected file listed under a name that climbs into another case",
			run: func(_ *testing.T, e *defaultEvaluator, _, _ string) map[string]string {
				collecting(e, "./../../../../case-b/with_skill/outputs/agent/run/stdout.json\n", downloadAsLink("", ""))
				return map[string]string{"case-b": ""}
			},
		},
	}
}

// TestArtifactWritesDoNotFollowLinkedFiles covers the artifact file itself: a
// link left in the target directory, a link that the download produces (as
// docker cp does when the source is a symbolic link), and a listed name that
// climbs out of the output root.
func TestArtifactWritesDoNotFollowLinkedFiles(t *testing.T) {
	t.Parallel()

	for _, tt := range linkedFileCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			outputDir := filepath.Join(base, "output")
			outsideDir := filepath.Join(base, "outside")
			if err := os.MkdirAll(outsideDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(outsideDir, "keep.txt"), []byte("outside"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := snapshotTree(t, outsideDir)

			wantInside := tt.run(t, linkTestEvaluator(outputDir), outputDir, outsideDir)

			if after := snapshotTree(t, outsideDir); !maps.Equal(before, after) {
				t.Fatalf("directory outside the output root changed:\nbefore: %v\nafter:  %v", before, after)
			}
			inside := snapshotTree(t, outputDir)
			for rel, want := range wantInside {
				if inside[rel] != want {
					t.Errorf("%s = %q, want %q (output tree: %v)", rel, inside[rel], want, inside)
				}
			}
		})
	}
}

// plantFileLink creates link pointing at target, with the link's directory.
func plantFileLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}
