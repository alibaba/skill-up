package agent

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/platform"
	"github.com/alibaba/skill-up/internal/runtime"
)

// modelAuto is the QoderCLI "auto" model tier, shared across agent tests.
const modelAuto = "auto"

func TestListSkillFiles_ExcludesEvals(t *testing.T) {
	t.Parallel()

	// Create temp dir with evals and regular files
	dir := t.TempDir()

	// Create regular files (should be included)
	subdir := filepath.Join(dir, "subdir")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subdir, "README.md"), []byte("readme"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Create evals directory (should be excluded)
	evalsDir := filepath.Join(dir, "evals")
	if err := os.MkdirAll(evalsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evalsDir, "test.yaml"), []byte("test: true"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create nested evals (should be excluded)
	nestedEvals := filepath.Join(dir, "evals", "nested", "data")
	if err := os.MkdirAll(nestedEvals, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedEvals, "file.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	files, err := ListSkillFiles(dir, nil, nil)
	if err != nil {
		t.Fatalf("ListSkillFiles failed: %v", err)
	}

	// Check included files
	fileSet := make(map[string]bool)
	for _, f := range files {
		fileSet[f] = true
	}

	if !fileSet["SKILL.md"] {
		t.Error("SKILL.md should be included")
	}
	if !fileSet[filepath.Join("subdir", "README.md")] {
		t.Error("subdir/README.md should be included")
	}
	// Check excluded files
	if fileSet["evals/test.yaml"] {
		t.Error("evals/test.yaml should be excluded")
	}
	if fileSet[filepath.Join("evals", "nested", "data", "file.txt")] {
		t.Error("evals/nested/data/file.txt should be excluded")
	}
}

func TestListSkillFiles_SymlinkedEvalsKeepsSiblings(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == platform.GOOSWindows {
		t.Skip("symlink creation requires extra privileges on this platform")
	}

	dir := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "evals")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SKILL.md", "helper.py"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	files, err := ListSkillFiles(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".", "SKILL.md", "helper.py"}; !slices.Equal(files, want) {
		t.Errorf("ListSkillFiles = %v, want %v", files, want)
	}
}

func TestListSkillFiles_DefaultIncludesHiddenFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fixtures := map[string]string{
		".claude/memory.md":                          "memory",
		".qoder/repowiki/knowledge/zh/_module.yaml":  "yaml",
		".qoder/repowiki/knowledge/zh/_module.yamlx": "yamlx",
	}
	for name, content := range fixtures {
		filePath := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filePath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	files, err := ListSkillFiles(dir, nil, nil)
	if err != nil {
		t.Fatalf("ListSkillFiles failed: %v", err)
	}
	for name := range fixtures {
		if !slices.Contains(files, filepath.FromSlash(name)) {
			t.Errorf("%q should be included by default, got %v", name, files)
		}
	}
}

func TestListSkillFiles_AppliesIncludeThenExclude(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fixtures := map[string]string{
		"SKILL.md":                      "# Skill",
		"README.md":                     "not selected",
		"resources/config.yaml":         "enabled: true",
		"resources/private/secret.yaml": "secret: true",
		".claude/memory.md":             "important memory",
		".qoder/repowiki/knowledge/zh/_module.yaml":     "generated: true",
		".qoder/repowiki/knowledge/zh/notes.tmp":        "generated",
		"resources/nested/generated/temporary-file.tmp": "generated",
	}
	for name, content := range fixtures {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	include := []string{"SKILL.md", "resources/**", ".claude/**", ".qoder/**"}
	exclude := []string{".qoder/repowiki/**", "resources/private/**", "**/*.tmp"}
	files, err := ListSkillFiles(dir, include, exclude)
	if err != nil {
		t.Fatalf("ListSkillFiles failed: %v", err)
	}

	for _, want := range []string{"SKILL.md", "resources/config.yaml", ".claude/memory.md"} {
		if !slices.Contains(files, filepath.FromSlash(want)) {
			t.Errorf("expected %q to be included, got %v", want, files)
		}
	}
	for _, unwanted := range []string{
		"README.md",
		"resources/private/secret.yaml",
		".qoder/repowiki/knowledge/zh/_module.yaml",
		".qoder/repowiki/knowledge/zh/notes.tmp",
		"resources/nested/generated/temporary-file.tmp",
	} {
		if slices.Contains(files, filepath.FromSlash(unwanted)) {
			t.Errorf("expected %q to be excluded, got %v", unwanted, files)
		}
	}
}

func TestListSkillFiles_RelativePrefixes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, file := range []string{
		"SKILL.md", ".hidden", "refs/keep.md", "refs/draft.md", "refs/private/note.md",
		"refs/.hidden", "refs/.private/note.md",
	} {
		path := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	include := []string{"./SKILL.md", "refs/**", "./.hidden"}
	exclude := []string{"./refs/draft.md", "./refs/private/**"}
	visible := []string{".", "SKILL.md", "refs", filepath.FromSlash("refs/keep.md")}
	nested := []string{
		".", "SKILL.md", "refs", filepath.FromSlash("refs/.hidden"),
		filepath.FromSlash("refs/.private"), filepath.FromSlash("refs/.private/note.md"),
		filepath.FromSlash("refs/keep.md"),
	}
	for _, tc := range []struct {
		patterns []string
		want     []string
	}{
		{exclude, slices.Insert(slices.Clone(nested), 1, ".hidden")},
		{append(exclude, "./.*"), nested},
		{append(exclude, ".*"), nested},
		{append(exclude, "{.hidden,}"), nested},
		{append(exclude, "**/.*"), visible},
		{[]string{"./*"}, []string{"."}},
		{[]string{"."}, nil},
		{[]string{"./**"}, nil},
		{[]string{"*"}, nil},
		{[]string{"**"}, nil},
	} {
		files, err := ListSkillFiles(dir, include, tc.patterns)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(files, tc.want) {
			t.Errorf("exclude %q: got %v, want %v", tc.patterns, files, tc.want)
		}
	}
}

func TestListSkillFiles_InvalidPattern(t *testing.T) {
	t.Parallel()

	_, err := ListSkillFiles(t.TempDir(), []string{"["}, nil)
	if err == nil || !strings.Contains(err.Error(), "invalid skill file pattern") {
		t.Fatalf("ListSkillFiles error = %v, want invalid pattern", err)
	}
}

func TestInstallSkill_PreservesExecutableScripts(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("Unix file modes are not meaningful on Windows")
	}

	// A skill that ships an executable helper script alongside SKILL.md.
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(src, "scripts", "run.sh")
	//nolint:gosec // fixture must be executable to verify permission preservation
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	rt := &runtime.NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	if err := installSkill(context.Background(), rt, src, "skill", nil, nil); err != nil {
		t.Fatalf("installSkill failed: %v", err)
	}

	info, err := os.Stat(filepath.Join(rt.Workspace(), "skill", "scripts", "run.sh"))
	if err != nil {
		t.Fatalf("installed script should exist: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("installed script lost its executable bit: mode = %o", info.Mode().Perm())
	}
}

func TestInstallSkill_AppliesFilters(t *testing.T) {
	t.Parallel()

	source := t.TempDir()
	fixtures := map[string]string{
		"SKILL.md":          "# Skill",
		".claude/memory.md": "required memory",
		".qoder/repowiki/knowledge/zh/_module.yaml": "generated metadata",
	}
	for name, content := range fixtures {
		path := filepath.Join(source, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	rt := &runtime.NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	if err := installSkill(context.Background(), rt, source, "skill", nil, []string{".qoder/repowiki/**"}); err != nil {
		t.Fatalf("installSkill failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rt.Workspace(), "skill", ".claude", "memory.md")); err != nil {
		t.Fatalf("included memory file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rt.Workspace(), "skill", ".qoder", "repowiki", "knowledge", "zh", "_module.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("excluded RepoWiki file stat error = %v, want not exist", err)
	}
}

func TestInstallSkill_TargetInsideSourceDoesNotRecurse(t *testing.T) {
	t.Parallel()

	source := t.TempDir()
	const sibling = ".qoder/skills/test-a/notes.md"
	for name, content := range map[string]string{
		"SKILL.md":    "# Skill",
		".git/config": "private repository metadata",
		sibling:       "keep this file",
	} {
		path := filepath.Join(source, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rt, err := runtime.NewRuntime(runtime.Config{Type: "none", WorkspaceDir: source})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	const target = ".qoder/skills/test-[ab]"
	for range 2 {
		if err := installSkill(context.Background(), rt, source, target, nil, nil); err != nil {
			t.Fatalf("installSkill failed: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(source, target, "SKILL.md")); err != nil {
		t.Fatalf("installed skill missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(source, target, sibling)); err != nil {
		t.Errorf("sibling matching the target as a glob was skipped: %v", err)
	}
	for _, unwanted := range []string{
		filepath.Join(source, target, ".git"),
		filepath.Join(source, target, filepath.FromSlash(target)),
	} {
		if _, err := os.Stat(unwanted); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("recursive/private source path was installed at %s: %v", unwanted, err)
		}
	}
	if err := installSkill(context.Background(), rt, source, "", nil, nil); err != nil {
		t.Fatalf("installing an already-present source at the workspace root should be a no-op: %v", err)
	}
}

func TestInstallSkill_TargetAliasInsideSourceDoesNotRecurse(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "source-alias")
	if err := os.Symlink(source, alias); err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.NewRuntime(runtime.Config{Type: "none", WorkspaceDir: alias})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	const target = ".codex/skills/test-skill"
	for range 2 {
		if err := installSkill(context.Background(), rt, source, target, nil, nil); err != nil {
			t.Fatalf("installSkill failed: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(source, target, "SKILL.md")); err != nil {
		t.Fatalf("installed skill missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(source, target, filepath.FromSlash(target))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recursive target was installed through a workspace alias: %v", err)
	}
}

func TestExcludeInstallTarget_DifferentWindowsVolumes(t *testing.T) {
	if goruntime.GOOS != platform.GOOSWindows {
		t.Skip("Windows filepath semantics are required")
	}

	exclude := []string{"private/**"}
	got, alreadyInstalled, err := excludeInstallTarget(
		`C:\Users\runneradmin\AppData\Local\Temp\skill-up-workspace`,
		`D:\a\skill-up\skill-up\e2e\testdata\mock-engine`,
		`C:\Users\runneradmin\AppData\Local\Temp\skill-up-workspace\.qoder\skills\mock-engine`,
		exclude,
	)
	if err != nil {
		t.Fatalf("excludeInstallTarget failed for different volumes: %v", err)
	}
	if alreadyInstalled {
		t.Fatal("target on a different volume reported as already installed")
	}
	if !slices.Equal(got, exclude) {
		t.Fatalf("excludeInstallTarget exclusions = %v, want %v", got, exclude)
	}
}

func TestExcludeInstallTarget_UnresolvableWorkspaceFallsBackToLexicalPath(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == platform.GOOSWindows {
		t.Skip("symlink creation requires extra privileges on this platform")
	}

	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A workspace under a path filepath.EvalSymlinks cannot resolve, the way a
	// workspace under a Windows NTFS directory junction cannot be resolved
	// (golang/go#82447) even though the directory itself stays usable. The
	// install must still be classified against the lexical workspace root
	// instead of failing with "resolve runtime workspace".
	workspace := filepath.Join(source, "workspace-link")
	if err := os.Symlink(filepath.Join(root, "missing"), workspace); err != nil {
		t.Fatal(err)
	}

	got, alreadyInstalled, err := excludeInstallTarget(workspace, source, ".codex/skills/test-skill", []string{"private/**"})
	if err != nil {
		t.Fatalf("excludeInstallTarget failed for an unresolvable workspace: %v", err)
	}
	if alreadyInstalled {
		t.Fatal("target reported as already installed")
	}
	const relTarget = "workspace-link/.codex/skills/test-skill"
	want := []string{"private/**", ".git", ".git/**", relTarget, relTarget + "/**"}
	if !slices.Equal(got, want) {
		t.Fatalf("excludeInstallTarget exclusions = %v, want %v", got, want)
	}
}

func TestInstallSkill_WindowsJunctionToSourceSubdirDoesNotRecurse(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != platform.GOOSWindows {
		t.Skip("Windows NTFS directory junction requires Windows")
	}

	root := t.TempDir()
	source := filepath.Join(root, "source")
	subdir := filepath.Join(source, "scratch")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}

	junction := filepath.Join(root, "ws-junction")
	cmd := exec.CommandContext(t.Context(), "cmd", "/c", "mklink", "/J", junction, subdir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s %s failed: %v\n%s", junction, subdir, err, out)
	}

	rt, err := runtime.NewRuntime(runtime.Config{Type: "none", WorkspaceDir: junction})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	const target = ".codex/skills/test-skill"
	for range 2 {
		if err := installSkill(context.Background(), rt, source, target, nil, nil); err != nil {
			t.Fatalf("installSkill failed: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(subdir, filepath.FromSlash(target), "SKILL.md")); err != nil {
		t.Fatalf("installed skill missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(subdir, filepath.FromSlash(target), "scratch")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recursive install copied source subdir into target: %v", err)
	}
}

func TestInstallSkill_RemoteWorkspaceDoesNotRequireHostPath(t *testing.T) {
	t.Parallel()

	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := &promptDeliveryTestRuntime{workspace: "/remote/workspace-that-does-not-exist-on-host"}
	if err := installSkill(context.Background(), rt, source, ".codex/skills/test-skill", nil, nil); err != nil {
		t.Fatalf("installSkill failed for a remote workspace path: %v", err)
	}
	if rt.uploadedTarget != filepath.Join(".codex/skills/test-skill", "SKILL.md") {
		t.Fatalf("uploaded target = %q, want remote skill target", rt.uploadedTarget)
	}
}

func TestListSkillFiles_EmptyDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	files, err := ListSkillFiles(dir, nil, nil)
	if err != nil {
		t.Fatalf("ListSkillFiles failed: %v", err)
	}
	// Empty dir still returns ["."]
	if len(files) != 1 || files[0] != "." {
		t.Errorf("expected [.], got %v", files)
	}
}

func TestListSkillFiles_SymlinkedSourceDir(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == platform.GOOSWindows {
		t.Skip("symlink creation requires extra privileges on this platform")
	}

	realDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(realDir, "SKILL.md"), []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(realDir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "references", "guide.md"), []byte("ref"), 0o600); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(t.TempDir(), "skill-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}

	files, err := ListSkillFiles(link, nil, nil)
	if err != nil {
		t.Fatalf("ListSkillFiles failed: %v", err)
	}
	if !slices.Contains(files, "SKILL.md") {
		t.Errorf("symlinked source should list SKILL.md, got %v", files)
	}
	if !slices.Contains(files, filepath.Join("references", "guide.md")) {
		t.Errorf("symlinked source should list references/guide.md, got %v", files)
	}
}

func TestInstallSkill_SymlinkedSource(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == platform.GOOSWindows {
		t.Skip("symlink creation requires extra privileges on this platform")
	}

	realDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(realDir, "SKILL.md"), []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "skill-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}

	rt := &runtime.NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	if err := installSkill(context.Background(), rt, link, "skills/my-skill", nil, nil); err != nil {
		t.Fatalf("installSkill failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(rt.Workspace(), "skills", "my-skill", "SKILL.md"))
	if err != nil {
		t.Fatalf("expected SKILL.md installed into workspace: %v", err)
	}
	if string(data) != "# Skill" {
		t.Errorf("installed content mismatch: %q", data)
	}
}

func TestInstallSkill_ZeroFilesSelectedFails(t *testing.T) {
	t.Parallel()

	rt := &runtime.NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	// Empty source dir: an install that would upload nothing must fail loudly
	// instead of silently running with_skill without the skill.
	err := installSkill(context.Background(), rt, t.TempDir(), "skills/my-skill", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "0 files") {
		t.Fatalf("expected zero-files install error, got %v", err)
	}
}

func TestDetectAgent_QoderCLI(t *testing.T) {
	t.Parallel()

	cfg := Config{Name: agentkind.QoderCLIAlias}
	agent, err := DetectAgent(agentkind.QoderCLIAlias, cfg)
	if err != nil {
		t.Fatalf("DetectAgent failed: %v", err)
	}
	if agent.Name() != agentkind.QoderCLIAlias {
		t.Errorf("expected %s, got %s", agentkind.QoderCLIAlias, agent.Name())
	}
}

func TestDetectAgent_QoderCLILegacyAlias(t *testing.T) {
	t.Parallel()

	cfg := Config{Name: agentkind.QoderCLI}
	agent, err := DetectAgent(agentkind.QoderCLI, cfg)
	if err != nil {
		t.Fatalf("DetectAgent failed: %v", err)
	}
	if agent.Name() != agentkind.QoderCLI {
		t.Errorf("expected legacy alias %s, got %s", agentkind.QoderCLI, agent.Name())
	}
}

func TestDetectAgent_ClaudeCode(t *testing.T) {
	t.Parallel()

	cfg := Config{Name: "claude-code"}
	agent, err := DetectAgent("claude-code", cfg)
	if err != nil {
		t.Fatalf("DetectAgent failed: %v", err)
	}
	if agent.Name() != "claude-code" {
		t.Errorf("expected claude-code, got %s", agent.Name())
	}
}

func TestDetectAgent_Codex(t *testing.T) {
	t.Parallel()

	cfg := Config{Name: "codex"}
	agent, err := DetectAgent("codex", cfg)
	if err != nil {
		t.Fatalf("DetectAgent failed: %v", err)
	}
	if agent.Name() != "codex" {
		t.Errorf("expected codex, got %s", agent.Name())
	}
}

func TestDetectAgent_QwenCode(t *testing.T) {
	t.Parallel()

	for _, name := range []string{agentkind.QwenCode, agentkind.QwenCodeAlias, agentkind.QwenAlias} {
		cfg := Config{Name: name}
		ag, err := DetectAgent(name, cfg)
		if err != nil {
			t.Fatalf("DetectAgent(%q) failed: %v", name, err)
		}
		if _, ok := ag.(*QwenCodeAgent); !ok {
			t.Fatalf("DetectAgent(%q) returned %T, want *QwenCodeAgent", name, ag)
		}
		if ag.Name() != name {
			t.Errorf("expected %s, got %s", name, ag.Name())
		}
	}
}

func TestNewBaseAgent_PreservesExplicitConfig(t *testing.T) {
	base := NewBaseAgent(Config{
		EnvVars: map[string]string{"AGENT_TEST_FLAG": "1"},
		APIKey:  "explicit-key",
		BaseURL: "https://explicit.example.com/v1",
	})

	if got := base.Cfg.APIKey; got != "explicit-key" {
		t.Fatalf("APIKey = %q, want explicit value", got)
	}
	if got := base.Cfg.BaseURL; got != "https://explicit.example.com/v1" {
		t.Fatalf("BaseURL = %q, want explicit value", got)
	}
	if got := base.Cfg.EnvVars["AGENT_TEST_FLAG"]; got != "1" {
		t.Fatalf("AGENT_TEST_FLAG = %q, want preserved runtime env", got)
	}
}

func TestBaseAgentMergeExecOptionsEnvMergesRuntimeAndTelemetry(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://process-collector:4318")
	t.Setenv("SKILL_UP_AGENT_OTEL_RESOURCE_ATTRIBUTES", "telemetry.project.id=745")

	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatal(err)
	}
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	}))

	base := NewBaseAgent(Config{
		Name:               "codex",
		Protocol:           string(ProtocolOpenAI),
		RequestedProvider:  "openai",
		ModelProvider:      "openai",
		RequestedModelName: "gpt-5.4",
		ModelName:          "gpt-5.4",
	})
	opts := base.mergeExecOptionsEnv(
		ctx,
		ExecOptions{Env: map[string]string{
			"AGENT_TEST_FLAG":             "call",
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://call-collector:4318",
		}},
		map[string]string{
			"AGENT_TEST_FLAG": "base",
			"BASE_ONLY":       "1",
		},
		base.buildAgentObservabilityAttrs(map[string]string{"skill_up.case.id": "case-1"}),
	)

	if got := opts.Env["AGENT_TEST_FLAG"]; got != "call" {
		t.Fatalf("AGENT_TEST_FLAG = %q, want call env to override base env", got)
	}
	if got := opts.Env["BASE_ONLY"]; got != "1" {
		t.Fatalf("BASE_ONLY = %q, want preserved base env", got)
	}
	if _, ok := opts.Env["PATH"]; ok {
		t.Fatalf("PATH should not be injected by mergeExecOptionsEnv; PATH now flows from runtime baseline via probeAndMergePATH. got %q", opts.Env["PATH"])
	}
	if got := opts.Env["OTEL_EXPORTER_OTLP_ENDPOINT"]; got != "http://call-collector:4318" {
		t.Fatalf("OTEL_EXPORTER_OTLP_ENDPOINT = %q, want call env to override process env", got)
	}
	if opts.Env["TRACEPARENT"] == "" {
		t.Fatalf("expected TRACEPARENT in merged env, got %v", opts.Env)
	}
	resourceAttrs := opts.Env["OTEL_RESOURCE_ATTRIBUTES"]
	for _, want := range []string{
		"telemetry.project.id=745",
		"skill_up.engine=codex",
		"skill_up.protocol.applied=openai",
		"skill_up.provider.requested=openai",
		"skill_up.provider.applied=openai",
		"skill_up.model=openai/gpt-5.4",
		"skill_up.model.applied=openai/gpt-5.4",
		"skill_up.model.requested=openai/gpt-5.4",
		"skill_up.case.id=case-1",
		"skill_up.parent_trace_id=4bf92f3577b34da6a3ce929d0e0e4736",
		"skill_up.parent_span_id=00f067aa0ba902b7",
	} {
		if !strings.Contains(resourceAttrs, want) {
			t.Fatalf("expected resource attrs to contain %q, got %q", want, resourceAttrs)
		}
	}
}

func TestMergeExecOptionsEnv_PreservesConfiguredPATH(t *testing.T) {
	t.Parallel()

	base := NewBaseAgent(Config{Name: "codex"})
	opts := base.mergeExecOptionsEnv(
		context.Background(),
		ExecOptions{Env: map[string]string{"PATH": "/call/bin"}},
		map[string]string{"PATH": "/agent/bin"},
		nil,
	)

	if got := opts.Env["PATH"]; got != "/call/bin" {
		t.Fatalf("PATH = %q, want call env to override defaults", got)
	}
}

// probeMergeTestRuntime captures probe Exec calls and MergeEnv calls so
// TestProbeAndMergePATH can verify the helper's wiring without dragging
// in a full agent test fixture.
type probeMergeTestRuntime struct {
	probeCmd    string
	probeStdout string
	probeExit   int
	probeErr    error
	merged      map[string]string
	shell       platform.Shell
	workspace   string
}

func (r *probeMergeTestRuntime) Create(context.Context) error                     { return nil }
func (r *probeMergeTestRuntime) Close() error                                     { return nil }
func (r *probeMergeTestRuntime) Start(context.Context) error                      { return nil }
func (r *probeMergeTestRuntime) Stop(context.Context) error                       { return nil }
func (r *probeMergeTestRuntime) UploadFile(context.Context, string, string) error { return nil }
func (r *probeMergeTestRuntime) UploadDir(context.Context, string, string) error  { return nil }
func (r *probeMergeTestRuntime) DownloadFile(context.Context, string, string) error {
	return nil
}
func (r *probeMergeTestRuntime) DownloadDir(context.Context, string, string) error { return nil }
func (r *probeMergeTestRuntime) Exists(context.Context, string) (bool, error) {
	return false, runtime.ErrFileNotFound
}

func (r *probeMergeTestRuntime) ReadFile(context.Context, string) ([]byte, error) {
	return nil, runtime.ErrFileNotFound
}
func (r *probeMergeTestRuntime) Workspace() string            { return r.workspace }
func (r *probeMergeTestRuntime) RequiresProcessSandbox() bool { return false }
func (r *probeMergeTestRuntime) Exec(_ context.Context, cmd string, _ ExecOptions) (ExecResult, error) {
	r.probeCmd = cmd
	return ExecResult{Stdout: r.probeStdout, ExitCode: r.probeExit}, r.probeErr
}

func (r *probeMergeTestRuntime) MergeEnv(env map[string]string) {
	if r.merged == nil {
		r.merged = make(map[string]string, len(env))
	}
	maps.Copy(r.merged, env)
}

func (r *probeMergeTestRuntime) Shell() platform.Shell {
	if r.shell.GOOS != "" {
		return r.shell
	}
	return platform.Shell{GOOS: platform.GOOSLinux, Family: platform.ShellPOSIX}
}

func TestRequireBashTargetShell(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		shell   platform.Shell
		wantErr bool
	}{
		{name: "linux posix", shell: platform.Shell{GOOS: platform.GOOSLinux, Family: platform.ShellPOSIX}},
		{name: "windows bash", shell: platform.Shell{GOOS: platform.GOOSWindows, Family: platform.ShellPOSIX, BashPath: `C:\\Git\\bin\\bash.exe`}},
		{name: "windows cmd", shell: platform.Shell{GOOS: platform.GOOSWindows, Family: platform.ShellCmd}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := requireBashTargetShell(&probeMergeTestRuntime{shell: tt.shell})
			if tt.wantErr && !errors.Is(err, ErrAgentRequiresBash) {
				t.Fatalf("error = %v, want ErrAgentRequiresBash", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestProbeAndMergePATH_HappyPath(t *testing.T) {
	t.Parallel()
	base := NewBaseAgent(Config{Name: "claude-code"})
	rt := &probeMergeTestRuntime{probeStdout: "  /resolved/bin:/usr/bin\n"}

	base.probeAndMergePATH(context.Background(), rt, `printf '%s' "$HOME/.local/bin:$PATH"`)

	if rt.probeCmd != `printf '%s' "$HOME/.local/bin:$PATH"` {
		t.Fatalf("probe cmd = %q, want the supplied probeCmd verbatim", rt.probeCmd)
	}
	if got := rt.merged["PATH"]; got != "/resolved/bin:/usr/bin" {
		t.Fatalf("merged PATH = %q, want trimmed probe stdout", got)
	}
}

func TestProbeAndMergePATH_SkipsMergeOnProbeFailure(t *testing.T) {
	t.Parallel()
	base := NewBaseAgent(Config{Name: "claude-code"})
	rt := &probeMergeTestRuntime{probeExit: 127, probeStdout: "garbage"}

	base.probeAndMergePATH(context.Background(), rt, `printf '%s' "$HOME/.local/bin:$PATH"`)

	if rt.merged != nil {
		t.Fatalf("MergeEnv should not have been called on probe failure; got %+v", rt.merged)
	}
}

func TestProbeAndMergePATH_SkipsMergeOnEmptyStdout(t *testing.T) {
	t.Parallel()
	base := NewBaseAgent(Config{Name: "claude-code"})
	rt := &probeMergeTestRuntime{probeStdout: "   \n"} // whitespace only

	base.probeAndMergePATH(context.Background(), rt, `printf '%s' "$HOME/.local/bin:$PATH"`)

	if rt.merged != nil {
		t.Fatalf("MergeEnv should not have been called on empty probe stdout; got %+v", rt.merged)
	}
}

func detectMaterializedAgentForTest(params credential.ResolvedAgentConfig) (Agent, error) {
	return DetectAgentWithResolvedConfig(ResolveAdapterConfig(params, nil))
}

func TestDetectAgentWithResolvedConfig_RequiresMaterialization(t *testing.T) {
	t.Parallel()

	_, err := DetectAgentWithResolvedConfig(credential.ResolvedAgentConfig{Engine: "codex"})
	if err == nil || !strings.Contains(err.Error(), "was not materialized") {
		t.Fatalf("error = %v, want materialization error", err)
	}
}

func TestDetectAgentIgnoresNonConcreteSupportedVersion(t *testing.T) {
	t.Parallel()

	for _, version := range []string{"latest", "2.1", "1.2.3.4"} {
		ag, err := DetectAgent("codex", Config{Version: version})
		if err != nil {
			t.Fatalf("DetectAgent version %q error = %v, want nil", version, err)
		}
		codexAgent, ok := ag.(*CodexAgent)
		if !ok || codexAgent.Cfg.Version != "" || !containsWarning(codexAgent.Cfg.Warnings, "is ignored") {
			t.Fatalf("DetectAgent version %q produced %#v, want ignored version", version, ag)
		}
	}
}

func TestInstalledVersionGuardMatchesCompleteVersion(t *testing.T) {
	t.Parallel()

	guard := installedVersionGuard("example", "1.2.3")
	if guard == "" {
		t.Fatal("installedVersionGuard returned an empty guard")
	}
	for _, test := range []struct {
		name    string
		version string
		want    bool
	}{
		{name: "exact", version: "1.2.3", want: true},
		{name: "v prefix", version: "v1.2.3", want: true},
		{name: "prerelease", version: "1.2.3-beta.1", want: false},
		{name: "build metadata", version: "1.2.3+build.1", want: false},
		{name: "four part", version: "1.2.3.4", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cmd := "example() { printf '%s\\n' " + shellQuote(test.version) + "; }; " + guard + "; exit 1"
			rt := &runtime.NoneRuntime{}
			if err := rt.Create(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rt.Close() }()
			result, err := rt.Exec(context.Background(), cmd, ExecOptions{})
			if err != nil {
				t.Fatalf("execute guard: %v", err)
			}
			if got := result.ExitCode == 0; got != test.want {
				t.Fatalf("guard match for %q = %v, want %v", test.version, got, test.want)
			}
		})
	}
}

func TestDetectAgentWithResolvedConfig_ConsumesAppliedConnection(t *testing.T) {
	t.Parallel()

	params := ResolveAdapterConfig(credential.ResolvedAgentConfig{
		Engine:   "claude_code",
		Provider: "anthropic",
		APIKey:   "connection-key",
		BaseURL:  "https://connection.example.test",
	}, nil)
	params.AppliedAPIKey = "stale-key"
	params.AppliedBaseURL = "https://stale.example.test"

	ag, err := DetectAgentWithResolvedConfig(params)
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}
	claudeAgent, ok := ag.(*ClaudeCodeAgent)
	if !ok {
		t.Fatalf("agent = %T, want *ClaudeCodeAgent", ag)
	}
	if claudeAgent.Cfg.APIKey != "connection-key" || claudeAgent.Cfg.BaseURL != "https://connection.example.test" {
		t.Fatalf("adapter config = key %q base URL %q, want applied connection values", claudeAgent.Cfg.APIKey, claudeAgent.Cfg.BaseURL)
	}
}

func TestDetectAgentWithResolvedConfig_SetsTypedCredentialFields(t *testing.T) {
	t.Parallel()

	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{
		Engine:   "codex",
		Provider: "openai",
		Model:    "gpt-5.4",
		APIKey:   "openai-test-token",
		BaseURL:  "https://openai.example.com/v1",
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}

	codexAgent, ok := ag.(*CodexAgent)
	if !ok {
		t.Fatalf("expected *CodexAgent, got %T", ag)
	}
	if got := codexAgent.Cfg.APIKey; got != "openai-test-token" {
		t.Fatalf("APIKey = %q, want openai-test-token", got)
	}
	if got := codexAgent.Cfg.BaseURL; got != "https://openai.example.com/v1" {
		t.Fatalf("BaseURL = %q, want explicit value", got)
	}
	if got := codexAgent.Cfg.ModelName; got != "gpt-5.4" {
		t.Fatalf("ModelName = %q, want gpt-5.4", got)
	}
	if got := codexAgent.Cfg.RequestedModelName; got != "gpt-5.4" {
		t.Fatalf("RequestedModelName = %q, want gpt-5.4", got)
	}
	if got := codexAgent.Cfg.Protocol; got != string(ProtocolOpenAI) {
		t.Fatalf("Protocol = %q, want %q", got, ProtocolOpenAI)
	}
	if got := codexAgent.Cfg.RequestedProvider; got != "openai" {
		t.Fatalf("RequestedProvider = %q, want openai", got)
	}
	if got := codexAgent.Cfg.ModelProvider; got != codexOpenAIOverrideProvider {
		t.Fatalf("ModelProvider = %q, want %q", got, codexOpenAIOverrideProvider)
	}
}

func TestDetectAgentWithResolvedConfig_CodexFallbackOmitsRejectedProviderCredential(t *testing.T) {
	t.Parallel()

	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{ //nolint:gosec // dummy test credential
		Engine:   "codex",
		Provider: testDashscopeProvider,
		Model:    "qwen3.6-plus",
		APIKey:   "dashscope-test-token",
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}
	codexAgent, ok := ag.(*CodexAgent)
	if !ok {
		t.Fatalf("expected *CodexAgent, got %T", ag)
	}
	if codexAgent.Cfg.RequestedProvider != testDashscopeProvider || codexAgent.Cfg.RequestedModelName != "qwen3.6-plus" {
		t.Fatalf("requested identity was not preserved: %+v", codexAgent.Cfg)
	}
	if codexAgent.Cfg.ModelProvider != "" || codexAgent.Cfg.ModelName != "" || codexAgent.Cfg.APIKey != "" || codexAgent.Cfg.BaseURL != "" {
		t.Fatalf("fallback forwarded rejected provider config: provider=%q model=%q key=%q baseURL=%q", codexAgent.Cfg.ModelProvider, codexAgent.Cfg.ModelName, codexAgent.Cfg.APIKey, codexAgent.Cfg.BaseURL)
	}
	if got := codexAgent.credentialEnvVars(credential.EnvOpenAIAPIKey, credential.EnvOpenAIBaseURL); len(got) != 0 {
		t.Fatalf("fallback credential env = %v, want empty", got)
	}
}

func TestDetectAgentWithResolvedConfig_QoderMapsAPIKeyToRuntimeEnv(t *testing.T) {
	token := "qoder-runtime-token" //nolint:gosec // test credential, not real
	t.Setenv(credential.EnvQoderPersonalAccessToken, token)

	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{
		Engine:   "qoder-cli",
		Provider: "qoder",
		Model:    "auto",
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}

	qoderAgent, ok := ag.(*QoderCLIAgent)
	if !ok {
		t.Fatalf("expected *QoderCLIAgent, got %T", ag)
	}
	if got := qoderAgent.Cfg.EnvVars[credential.EnvQoderPersonalAccessToken]; got != token {
		t.Fatalf("%s = %q, want %q", credential.EnvQoderPersonalAccessToken, got, token)
	}
}

func TestDetectAgentWithResolvedConfig_QoderCNMapsKeychainAliasToOfficialEnv(t *testing.T) {
	token := "qoder-cn-runtime-token" //nolint:gosec // test credential, not real
	t.Setenv(credential.EnvQoderCNAccessToken, token)
	t.Setenv(credential.EnvQoderCNPersonalAccessToken, "")

	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{
		Engine:   "qoder-cli",
		Provider: "qoder",
		Model:    "auto",
		Kwargs:   map[string]string{KwargEdition: qoderEditionCN},
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}

	qoderAgent, ok := ag.(*QoderCLIAgent)
	if !ok {
		t.Fatalf("expected *QoderCLIAgent, got %T", ag)
	}
	if got := qoderAgent.Cfg.EnvVars[credential.EnvQoderCNPersonalAccessToken]; got != token {
		t.Fatalf("%s = %q, want mapped Keychain alias value", credential.EnvQoderCNPersonalAccessToken, got)
	}
	if _, leaked := qoderAgent.Cfg.EnvVars[credential.EnvQoderCNAccessToken]; leaked {
		t.Fatalf("local alias %s must not be forwarded to qodercn", credential.EnvQoderCNAccessToken)
	}
}

func TestDetectAgentWithResolvedConfig_QoderCNPrefersOfficialEnv(t *testing.T) {
	t.Setenv(credential.EnvQoderCNPersonalAccessToken, "official-token")
	t.Setenv(credential.EnvQoderCNAccessToken, "alias-token")

	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{
		Engine: "qoder-cli",
		Kwargs: map[string]string{KwargEdition: qoderEditionCN},
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}
	qoderAgent, ok := ag.(*QoderCLIAgent)
	if !ok {
		t.Fatalf("expected *QoderCLIAgent, got %T", ag)
	}
	if got := qoderAgent.Cfg.EnvVars[credential.EnvQoderCNPersonalAccessToken]; got != "official-token" {
		t.Fatalf("official CN env must win, got %q", got)
	}
}

func TestDetectAgentWithResolvedConfig_QoderIgnoresParamsAPIKey(t *testing.T) {
	t.Setenv(credential.EnvQoderPersonalAccessToken, "")

	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{ //nolint:gosec // test dummy key
		Engine:   "qoder-cli",
		Provider: "anthropic",
		Model:    "auto",
		APIKey:   "sk-ant-should-not-appear",
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}

	qoderAgent, ok := ag.(*QoderCLIAgent)
	if !ok {
		t.Fatalf("expected *QoderCLIAgent, got %T", ag)
	}
	if got := qoderAgent.Cfg.EnvVars[credential.EnvQoderPersonalAccessToken]; got != "" {
		t.Fatal("expected empty token in EnvVars (params.APIKey should not leak)")
	}
}

func TestDetectAgent_Unsupported(t *testing.T) {
	t.Parallel()

	cfg := Config{Name: "unknown"}
	_, err := DetectAgent("unknown-agent", cfg)
	if err == nil {
		t.Fatal("expected error for unsupported agent")
	}
	var unsupportedErr *UnsupportedAgentError
	if !errors.As(err, &unsupportedErr) {
		t.Errorf("expected UnsupportedAgentError, got %T", err)
	}
}

func TestUnsupportedAgentError(t *testing.T) {
	t.Parallel()

	err := &UnsupportedAgentError{Name: "test-agent"}
	if err.Error() != `unsupported agent "test-agent": missing engine.custom` {
		t.Errorf("unexpected error message: %s", err.Error())
	}
}

func TestDetectAgentWithResolvedConfig_UsesResolvedModelWithoutNormalization(t *testing.T) {
	t.Parallel()

	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{
		Engine: "claude-code",
		Model:  "",
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}

	ccAgent, ok := ag.(*ClaudeCodeAgent)
	if !ok {
		t.Fatalf("expected *ClaudeCodeAgent, got %T", ag)
	}
	if got := ccAgent.Cfg.ModelName; got != "" {
		t.Fatalf("ModelName = %q, want the already-resolved empty value", got)
	}
}

func TestDetectAgentWithResolvedConfig_PreservesAutoForQoderCLI(t *testing.T) {
	t.Parallel()

	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{
		Engine: "qoder-cli",
		Model:  "auto",
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}

	qoderAgent, ok := ag.(*QoderCLIAgent)
	if !ok {
		t.Fatalf("expected *QoderCLIAgent, got %T", ag)
	}
	if got := qoderAgent.Cfg.ModelName; got != "auto" {
		t.Fatalf("ModelName = %q, want auto (should be preserved for qoder-cli)", got)
	}
}

func TestDetectAgentWithResolvedConfig_ForwardsKwargs(t *testing.T) {
	t.Parallel()

	kwargs := map[string]string{KwargBypassSandbox: "true", "future_key": "x"}
	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{
		Engine:   "codex",
		Provider: "openai",
		Model:    "gpt-5.4",
		Kwargs:   kwargs,
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig failed: %v", err)
	}

	codexAgent, ok := ag.(*CodexAgent)
	if !ok {
		t.Fatalf("expected *CodexAgent, got %T", ag)
	}
	if got := codexAgent.Cfg.Kwargs[KwargBypassSandbox]; got != "true" {
		t.Fatalf("Cfg.Kwargs[%s] = %q, want true", KwargBypassSandbox, got)
	}
	if _, ok := codexAgent.Cfg.Kwargs["future_key"]; ok {
		t.Fatalf("unsupported future_key must not reach Codex adapter: %v", codexAgent.Cfg.Kwargs)
	}
	if !containsWarning(codexAgent.Cfg.Warnings, `does not support kwarg "future_key"`) {
		t.Fatalf("Warnings = %v, want unsupported kwarg warning", codexAgent.Cfg.Warnings)
	}
}

func TestExtractSessionIDFromPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "jsonl extension", path: "/home/user/.qoder/projects/ws/abc-123.jsonl", want: "abc-123"},
		{name: "uuid format", path: "/home/user/.claude/projects/ws/550e8400-e29b-41d4-a716-446655440000.jsonl", want: "550e8400-e29b-41d4-a716-446655440000"},
		{name: "no extension", path: "/path/to/session-id", want: "session-id"},
		{name: "bare filename", path: "my-session.jsonl", want: "my-session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := extractSessionIDFromPath(tt.path)
			if got != tt.want {
				t.Fatalf("extractSessionIDFromPath(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// TestCanonicalWorkspaceKey covers the comparison form both sides of the session
// lookup are reduced to. Windows spellings must survive unexpanded (an 8.3 short
// name stays short), because the CLI derives its directory name from the cwd it
// was handed.
func TestCanonicalWorkspaceKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		workspace string
		shell     platform.Shell
		want      string
	}{
		{
			name:      "windows backslashes",
			workspace: `C:\Users\tester\AppData\Local\Temp\skill-up-123`,
			shell:     platform.Shell{GOOS: platform.GOOSWindows, Family: platform.ShellPOSIX, BashPath: `C:\Git\bin\bash.exe`},
			want:      "C--Users-tester-AppData-Local-Temp-skill-up-123",
		},
		{
			name:      "windows forward slashes",
			workspace: "C:/Users/tester/AppData/Local/Temp/skill-up-123",
			shell:     platform.Shell{GOOS: platform.GOOSWindows, Family: platform.ShellPOSIX, BashPath: `C:\Git\bin\bash.exe`},
			want:      "C--Users-tester-AppData-Local-Temp-skill-up-123",
		},
		{
			name:      "windows short path",
			workspace: `C:\Users\RUNNER~1\AppData\Local\Temp\skill-up-123`,
			shell:     platform.Shell{GOOS: platform.GOOSWindows, Family: platform.ShellPOSIX, BashPath: `C:\Git\bin\bash.exe`},
			want:      "C--Users-RUNNER-1-AppData-Local-Temp-skill-up-123",
		},
		{
			name:      "posix underscores dots and colons",
			workspace: "/tmp/skill_up.eval:123",
			shell:     platform.Shell{GOOS: platform.GOOSLinux, Family: platform.ShellPOSIX},
			want:      "-tmp-skill-up-eval-123",
		},
		{
			name:      "posix spaces and non-ascii",
			workspace: "/tmp/eval space/中文",
			shell:     platform.Shell{GOOS: platform.GOOSLinux, Family: platform.ShellPOSIX},
			want:      "-tmp-eval-space---",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &probeMergeTestRuntime{workspace: tt.workspace, shell: tt.shell}
			if got := canonicalWorkspaceKey(workspaceForRuntime(rt)); got != tt.want {
				t.Fatalf("canonicalWorkspaceKey() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildSessionLookupScriptPathFormat(t *testing.T) {
	t.Parallel()

	lookup := agentSessionLookup{
		projectsRootTmpl: "$home/.claude/projects",
		sessionDepth:     1,
	}
	tests := []struct {
		name        string
		build       func(agentSessionLookup) string
		wantCygpath bool
	}{
		{name: "posix path", build: buildSessionLookupScript, wantCygpath: false},
		{name: "windows native path", build: buildWindowsSessionLookupScript, wantCygpath: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			script := tt.build(lookup)
			if got := strings.Contains(script, `cygpath -w "$best"`); got != tt.wantCygpath {
				t.Fatalf("cygpath conversion present = %v, want %v\n%s", got, tt.wantCygpath, script)
			}
		})
	}
}
