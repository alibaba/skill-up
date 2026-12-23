package evaluator

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/runtime"
)

func TestResolveCollectArtifacts(t *testing.T) {
	evalCfg := &config.EvalConfig{
		Cases: config.CasesConfig{
			Defaults: config.CaseDefaults{CollectArtifacts: []string{"**/*.json", "docs/*.md", " "}},
		},
	}
	caseCfg := &config.CaseConfig{
		CollectArtifacts: []string{"docs/*.md", "out/**", ""}, // dup + new + empty
	}

	got := resolveCollectArtifacts(evalCfg, caseCfg)
	want := []string{"**/*.json", "docs/*.md", "out/**"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resolveCollectArtifacts = %v, want %v", got, want)
	}

	if got := resolveCollectArtifacts(&config.EvalConfig{}, &config.CaseConfig{}); len(got) != 0 {
		t.Fatalf("expected empty result, got %v", got)
	}
}

// newNoneRuntimeWithFiles creates a real none runtime and seeds its workspace
// with the given relative path -> content files.
func newNoneRuntimeWithFiles(t *testing.T, files map[string]string) runtime.Runtime {
	t.Helper()
	rt, err := runtime.NewRuntime(runtime.Config{Type: "none", Delete: true})
	if err != nil {
		t.Fatalf("failed to create runtime: %v", err)
	}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatalf("failed to create workspace: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	for rel, content := range files {
		full := filepath.Join(rt.Workspace(), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return rt
}

func TestCollectGlobArtifacts_PreservesRelativePaths(t *testing.T) {
	rt := newNoneRuntimeWithFiles(t, map[string]string{
		"a/b/data.json":  `{"k":1}`,
		"docs/readme.md": "# hi",
		"top.md":         "top",
		"skip.txt":       "nope",
	})
	outputDir := t.TempDir()
	e := newTestEvaluator(EvalOptions{
		OutputDir: outputDir,
		EvalCfg: &config.EvalConfig{
			Cases: config.CasesConfig{
				Defaults: config.CaseDefaults{CollectArtifacts: []string{"**/*.json", "docs/*.md"}},
			},
		},
	})
	caseCfg := &config.CaseConfig{ID: "case-a"}

	e.collectGlobArtifacts(context.Background(), rt, "with_skill", caseCfg)

	base := filepath.Join(outputDir, "case-a", "with_skill", "outputs", "workspace")
	assertFileContent(t, filepath.Join(base, "a", "b", "data.json"), `{"k":1}`)
	assertFileContent(t, filepath.Join(base, "docs", "readme.md"), "# hi")
	assertFileAbsent(t, filepath.Join(base, "top.md"))   // *.md (single star) doesn't cross dirs
	assertFileAbsent(t, filepath.Join(base, "skip.txt")) // no matching pattern
}

func TestCollectGlobArtifacts_LeadingDotSlash(t *testing.T) {
	rt := newNoneRuntimeWithFiles(t, map[string]string{
		"out/report.md": "report",
		"a.json":        "{}",
		"skip.txt":      "nope",
	})
	outputDir := t.TempDir()
	e := newTestEvaluator(EvalOptions{
		OutputDir: outputDir,
		EvalCfg: &config.EvalConfig{
			Cases: config.CasesConfig{
				Defaults: config.CaseDefaults{CollectArtifacts: []string{"./out/*.md", "out/*.md"}},
			},
		},
	})
	caseCfg := &config.CaseConfig{ID: "case-d", CollectArtifacts: []string{"./a.json"}}

	if got, want := resolveCollectArtifacts(e.evalCfg, caseCfg), []string{"out/*.md", "a.json"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("resolveCollectArtifacts = %v, want %v", got, want)
	}

	e.collectGlobArtifacts(context.Background(), rt, "with_skill", caseCfg)

	base := filepath.Join(outputDir, "case-d", "with_skill", "outputs", "workspace")
	assertFileContent(t, filepath.Join(base, "out", "report.md"), "report")
	assertFileContent(t, filepath.Join(base, "a.json"), "{}")
	assertFileAbsent(t, filepath.Join(base, "skip.txt"))
}

func TestCollectGlobArtifacts_DownloadsEvenWhenContextCancelled(t *testing.T) {
	rt := newNoneRuntimeWithFiles(t, map[string]string{"out/result.json": "{}"})
	outputDir := t.TempDir()
	e := newTestEvaluator(EvalOptions{
		OutputDir: outputDir,
		EvalCfg: &config.EvalConfig{
			Cases: config.CasesConfig{
				Defaults: config.CaseDefaults{CollectArtifacts: []string{"out/**"}},
			},
		},
	})

	// Simulate a timed-out / cancelled case context: collection must detach and
	// still run.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	e.collectGlobArtifacts(ctx, rt, "with_skill", &config.CaseConfig{ID: "case-t"})

	assertFileContent(t, filepath.Join(outputDir, "case-t", "with_skill", "outputs", "workspace", "out", "result.json"), "{}")
}

func TestCollectGlobArtifacts_ClearsStaleArtifacts(t *testing.T) {
	outputDir := t.TempDir()
	e := newTestEvaluator(EvalOptions{
		OutputDir: outputDir,
		EvalCfg: &config.EvalConfig{
			Cases: config.CasesConfig{
				Defaults: config.CaseDefaults{CollectArtifacts: []string{"**/*.json"}},
			},
		},
	})
	caseCfg := &config.CaseConfig{ID: "case-r"}
	base := filepath.Join(outputDir, "case-r", "with_skill", "outputs", "workspace")

	// First attempt produces old.json.
	rt1 := newNoneRuntimeWithFiles(t, map[string]string{"old.json": "1"})
	e.collectGlobArtifacts(context.Background(), rt1, "with_skill", caseCfg)
	assertFileContent(t, filepath.Join(base, "old.json"), "1")

	// Second attempt (e.g. retry) produces only new.json; old.json must not linger.
	rt2 := newNoneRuntimeWithFiles(t, map[string]string{"new.json": "2"})
	e.collectGlobArtifacts(context.Background(), rt2, "with_skill", caseCfg)
	assertFileContent(t, filepath.Join(base, "new.json"), "2")
	assertFileAbsent(t, filepath.Join(base, "old.json"))
}

func TestCollectGlobArtifacts_PartialListing(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "partial.json"), []byte("readable"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := &mockRuntime{workspace: workspace, execFunc: func(context.Context, string, runtime.ExecOptions) (runtime.ExecResult, error) {
		return runtime.ExecResult{Stdout: "./partial.json\n", Stderr: "incomplete listing", ExitCode: 1}, nil
	}}
	caseCfg := &config.CaseConfig{ID: "case-a", CollectArtifacts: []string{"*.json"}}
	for _, tt := range []struct {
		name   string
		reused bool
	}{{"fresh_output", false}, {"reused_output", true}} {
		t.Run(tt.name, func(t *testing.T) {
			outputDir := t.TempDir()
			base := filepath.Join(outputDir, caseCfg.ID, "with_skill", "outputs", "workspace")
			saved := filepath.Join(base, "saved.json")
			if tt.reused {
				if err := os.MkdirAll(base, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(saved, []byte("previous"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			e := newTestEvaluator(EvalOptions{OutputDir: outputDir})
			e.collectGlobArtifacts(t.Context(), rt, "with_skill", caseCfg)

			if tt.reused {
				assertFileContent(t, saved, "previous")
			}
			assertFileContent(t, filepath.Join(base, "partial.json"), "readable")
		})
	}
}

func TestCollectGlobArtifacts_ExcludesGitDir(t *testing.T) {
	rt := newNoneRuntimeWithFiles(t, map[string]string{
		".git/objects/ab/cd": "obj",
		".git/config":        "[core]",
		"report/result.json": "{}",
	})
	outputDir := t.TempDir()
	e := newTestEvaluator(EvalOptions{
		OutputDir: outputDir,
		EvalCfg: &config.EvalConfig{
			Cases: config.CasesConfig{
				Defaults: config.CaseDefaults{CollectArtifacts: []string{"**"}}, // broadest glob
			},
		},
	})

	e.collectGlobArtifacts(context.Background(), rt, "with_skill", &config.CaseConfig{ID: "case-g"})

	base := filepath.Join(outputDir, "case-g", "with_skill", "outputs", "workspace")
	assertFileContent(t, filepath.Join(base, "report", "result.json"), "{}")
	assertFileAbsent(t, filepath.Join(base, ".git", "config"))
	assertFileAbsent(t, filepath.Join(base, ".git", "objects", "ab", "cd"))
}

func TestCollectGlobArtifacts_NoPatternsIsNoop(t *testing.T) {
	rt := newNoneRuntimeWithFiles(t, map[string]string{"a.json": "{}"})
	outputDir := t.TempDir()
	e := newTestEvaluator(EvalOptions{OutputDir: outputDir, EvalCfg: &config.EvalConfig{}})

	e.collectGlobArtifacts(context.Background(), rt, "with_skill", &config.CaseConfig{ID: "case-n"})

	if _, err := os.Stat(filepath.Join(outputDir, "case-n")); !os.IsNotExist(err) {
		t.Fatalf("expected no output dir to be created, stat err=%v", err)
	}
}

func TestCollectGlobArtifacts_RejectsOutputEscape(t *testing.T) {
	rt := newNoneRuntimeWithFiles(t, map[string]string{"result.json": "{}"})
	root := t.TempDir()
	victimDir := filepath.Join(root, "victim")
	victimFile := filepath.Join(victimDir, "keep.txt")
	if err := os.MkdirAll(victimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victimFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newTestEvaluator(EvalOptions{
		OutputDir: filepath.Join(root, "outputs"),
		EvalCfg:   &config.EvalConfig{Cases: config.CasesConfig{Defaults: config.CaseDefaults{CollectArtifacts: []string{"**"}}}},
	})

	e.collectGlobArtifacts(context.Background(), rt, "with_skill", &config.CaseConfig{ID: "../../victim"})

	if data, err := os.ReadFile(victimFile); err != nil || string(data) != "keep" {
		t.Fatalf("victim file changed after rejected collect_artifacts path: data=%q err=%v", data, err)
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test reads controlled temp path
	if err != nil {
		t.Fatalf("expected file %s: %v", path, err)
	}
	if string(data) != want {
		t.Fatalf("file %s content = %q, want %q", path, string(data), want)
	}
}

func assertFileAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected file %s to be absent, stat err=%v", path, err)
	}
}
