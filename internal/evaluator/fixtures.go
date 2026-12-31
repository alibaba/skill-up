package evaluator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/internal/shellquote"
)

// FixtureUploader uploads fixture files into the runtime environment.
type FixtureUploader interface {
	Upload(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig, skillDir, fixtureBaseDir string) error
}

type repoFixtureUploader struct{}

func (r *repoFixtureUploader) Upload(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig, skillDir, fixtureBaseDir string) error {
	if caseCfg.Context.RepoFixture == "" {
		return nil
	}

	fixtureDisplay, fixtureSource, err := resolveContainedHostPath(fixtureBaseDir, caseCfg.Context.RepoFixture, "repo_fixture")
	if err != nil {
		return err
	}
	info, err := os.Stat(fixtureSource)
	if err != nil {
		return fmt.Errorf("repo_fixture %q not found: %w", fixtureDisplay, err)
	}
	// A runtime copies the fixture's contents into the workspace root, so a
	// file has nothing to copy. OpenSandbox would report an empty upload as
	// a success.
	if !info.IsDir() {
		return fmt.Errorf("repo_fixture %q is not a directory", fixtureDisplay)
	}
	if err := verifyContainedDirTree(fixtureSource, "repo_fixture"); err != nil {
		return err
	}

	if err := rt.UploadDir(ctx, fixtureSource, "."); err != nil {
		return fmt.Errorf("failed to upload repo_fixture: %w", err)
	}
	logging.DebugContextf(ctx, "Uploaded repo_fixture %s to workspace root", caseCfg.Context.RepoFixture)
	return nil
}

// verifyContainedDirTree ensures every entry under resolvedDir stays within
// resolvedDir when symbolic links are resolved by the OS via os.OpenRoot.
func verifyContainedDirTree(resolvedDir, field string) error {
	root, err := os.OpenRoot(resolvedDir)
	if err != nil {
		return fmt.Errorf("failed to open %s root %q: %w", field, resolvedDir, err)
	}
	defer func() { _ = root.Close() }()

	return filepath.Walk(resolvedDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(resolvedDir, path)
		if err != nil || rel == "." {
			return err
		}
		if _, err := root.Stat(rel); err != nil {
			return fmt.Errorf("%s entry %q escapes fixture directory: %w", field, rel, err)
		}
		return nil
	})
}

// resolveContainedHostPath resolves a skill-relative host path against baseDir
// and verifies it cannot escape baseDir either lexically or via symlinks.
func resolveContainedHostPath(baseDir, relPath, field string) (displayPath, resolvedPath string, err error) {
	if strings.TrimSpace(relPath) == "" {
		return "", "", fmt.Errorf("%s %q must be a relative path within the skill directory", field, relPath)
	}
	normalized := strings.ReplaceAll(relPath, `\`, "/")
	if filepath.IsAbs(relPath) || strings.HasPrefix(normalized, "/") || isWindowsDrivePath(normalized) {
		return "", "", fmt.Errorf("%s %q must be a relative path within the skill directory", field, relPath)
	}
	if slices.Contains(strings.Split(normalized, "/"), "..") {
		return "", "", fmt.Errorf("%s %q escapes skill directory", field, relPath)
	}

	joined := filepath.Join(baseDir, relPath)
	resolvedBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return "", "", fmt.Errorf("failed to resolve base directory for %s: %w", field, err)
	}
	resolvedTarget, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", "", fmt.Errorf("%s %q not found: %w", field, joined, err)
	}
	rel, err := filepath.Rel(resolvedBase, resolvedTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%s %q escapes skill directory", field, relPath)
	}
	return joined, resolvedTarget, nil
}

func isWindowsDrivePath(normalized string) bool {
	return len(normalized) >= 2 &&
		((normalized[0] >= 'A' && normalized[0] <= 'Z') || (normalized[0] >= 'a' && normalized[0] <= 'z')) &&
		normalized[1] == ':'
}

type contextFilesUploader struct{}

func (c *contextFilesUploader) Upload(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig, _ string, _ string) error {
	if len(caseCfg.Context.Files) == 0 {
		return nil
	}

	paths := make([]string, 0, len(caseCfg.Context.Files))
	for path := range caseCfg.Context.Files {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	tmp, err := os.CreateTemp("", "skill-up-context-file-*")
	if err != nil {
		return fmt.Errorf("failed to create temporary context file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	for _, targetPath := range paths {
		if err := validateContextFilePath(targetPath); err != nil {
			return err
		}
		if err := uploadContextFile(ctx, rt, tmp, targetPath, caseCfg.Context.Files[targetPath]); err != nil {
			return err
		}
	}

	logging.DebugContextf(ctx, "Uploaded %d context files to workspace", len(paths))
	return nil
}

func uploadContextFile(ctx context.Context, rt runtime.Runtime, tmp *os.File, targetPath, content string) error {
	tmpPath := tmp.Name()

	if err := tmp.Truncate(0); err != nil {
		return fmt.Errorf("failed to reset context file %q: %w", targetPath, err)
	}
	if _, err := tmp.Seek(0, 0); err != nil {
		return fmt.Errorf("failed to seek context file %q: %w", targetPath, err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		return fmt.Errorf("failed to write context file %q: %w", targetPath, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("failed to flush context file %q: %w", targetPath, err)
	}

	if err := rt.UploadFile(ctx, tmpPath, targetPath); err != nil {
		return fmt.Errorf("failed to upload context file %q: %w", targetPath, err)
	}
	return nil
}

func validateContextFilePath(path string) error {
	clean := filepath.Clean(path)
	if path == "" || clean == "." {
		return fmt.Errorf("context file path %q is empty or targets workspace root", path)
	}
	if filepath.IsAbs(clean) {
		return fmt.Errorf("context file path %q must be relative", path)
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("context file path %q escapes workspace", path)
	}
	return nil
}

type gitInitUploader struct{}

func (g *gitInitUploader) Upload(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig, _ string, _ string) error {
	if caseCfg.Context.Git == nil || !caseCfg.Context.Git.Init {
		return nil
	}

	var script strings.Builder
	script.WriteString("set -eu\n")
	script.WriteString("git init -q\n")
	script.WriteString("git config user.name skill-up\n")
	script.WriteString("git config user.email skill-up@example.invalid\n")

	for _, remote := range caseCfg.Context.Git.Remotes {
		if err := validateGitRemote(remote); err != nil {
			return err
		}
		fmt.Fprintf(&script, "git remote add %s %s\n",
			shellquote.QuotePOSIX(remote.Name), shellquote.QuotePOSIX(remote.URL))
	}

	result, err := rt.Exec(ctx, script.String(), runtime.ExecOptions{
		Cwd: rt.Workspace(),
	})
	if err != nil {
		return fmt.Errorf("git init failed: %w", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("git init exited with code %d: %s", result.ExitCode, result.Stderr)
	}

	logging.DebugContextf(ctx, "Initialized git repo in workspace")
	return nil
}

type gitCheckoutUploader struct{}

func (g *gitCheckoutUploader) Upload(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig, _ string, _ string) error {
	if caseCfg.Context.Git == nil || caseCfg.Context.Git.Checkout == "" {
		return nil
	}

	branch := caseCfg.Context.Git.Checkout
	if err := validateGitBranch(branch); err != nil {
		return err
	}

	// Switch to the branch if it exists. On a freshly initialized repo with no
	// commits (unborn HEAD) the branch cannot exist yet, so create it. But if
	// the repo already has commits (e.g. from a repo_fixture with its own
	// .git) and the branch is missing, fail loudly: silently creating it from
	// the wrong HEAD would mask a typo and run branch-dependent evals against
	// the wrong revision. `git switch` is branch-only, so a same-named file can
	// never make it silently revert a path instead of changing branch.
	//
	// The branch name is single-quoted via shellquote for the `git switch`
	// invocations and is never interpolated into the error message (a
	// double-quoted echo would re-evaluate command substitutions); the Go
	// error below already reports the branch name safely via %q.
	// The script runs in a POSIX shell inside the runtime (either the
	// `none` runtime on a POSIX host, or the Linux OpenSandbox), so quote
	// with POSIX rules explicitly rather than the host-aware Quote.
	quoted := shellquote.QuotePOSIX(branch)
	script := fmt.Sprintf("set -eu\n"+
		"if git switch %[1]s 2>/dev/null; then :\n"+
		"elif ! git rev-parse --verify --quiet HEAD >/dev/null 2>&1; then git switch -c %[1]s\n"+
		"else echo 'configured branch does not exist in the fixture repo' >&2; exit 1\n"+
		"fi\n", quoted)

	result, err := rt.Exec(ctx, script, runtime.ExecOptions{
		Cwd: rt.Workspace(),
	})
	if err != nil {
		return fmt.Errorf("git checkout %q failed: %w", branch, err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("git checkout %q exited with code %d: %s", branch, result.ExitCode, result.Stderr)
	}

	logging.DebugContextf(ctx, "Checked out git branch %s", branch)
	return nil
}

// validateGitBranch rejects branch names that would be unsafe to pass to
// `git switch`, even after shell quoting (control characters git itself
// rejects, or a leading `-` that git would treat as an option).
func validateGitBranch(branch string) error {
	if strings.ContainsAny(branch, "\n\r\x00\t ") {
		return fmt.Errorf("git checkout branch %q contains whitespace or control characters", branch)
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("git checkout branch %q must not start with '-'", branch)
	}
	return nil
}

type applyDiffUploader struct{}

func (a *applyDiffUploader) Upload(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig, skillDir, fixtureBaseDir string) error {
	if caseCfg.Context.Git == nil || caseCfg.Context.Git.ApplyDiff == "" {
		return nil
	}

	_, diffSource, err := resolveContainedHostPath(skillDir, caseCfg.Context.Git.ApplyDiff, "apply_diff")
	if err != nil {
		return err
	}

	tmpPath := ".skill-up-apply-diff-" + uuid.NewString() + ".patch"
	// Cleanup must also run after a partial upload or a cancelled case.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		result, err := rt.Exec(cleanupCtx, "rm -f -- "+shellquote.QuotePOSIX(tmpPath), runtime.ExecOptions{Cwd: rt.Workspace()})
		if err != nil || result.ExitCode != 0 {
			logging.WarnContextf(cleanupCtx, "Failed to remove temporary diff %s: error=%v exit=%d stderr=%s", tmpPath, err, result.ExitCode, result.Stderr)
		}
	}()
	if err := rt.UploadFile(ctx, diffSource, tmpPath); err != nil {
		return fmt.Errorf("failed to upload diff file: %w", err)
	}

	// Quote the tmp path and use `--` to stop git from treating the path as an option.
	result, err := rt.Exec(ctx, "git apply -- "+shellquote.QuotePOSIX(tmpPath), runtime.ExecOptions{
		Cwd: rt.Workspace(),
	})
	if err != nil {
		return fmt.Errorf("failed to apply diff: %w", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("git apply failed with exit code %d: %s", result.ExitCode, result.Stderr)
	}

	logging.DebugContextf(ctx, "Applied diff %s", caseCfg.Context.Git.ApplyDiff)
	return nil
}

// validateGitRemote rejects remote entries whose Name or URL contain characters
// that would be unsafe to pass to `git remote add`, even after shell quoting
// (e.g. control characters that git itself would reject, or a leading `-`
// that could be interpreted as a git option).
func validateGitRemote(remote config.GitRemote) error {
	if remote.Name == "" {
		return errors.New("git remote name must not be empty")
	}
	if strings.ContainsAny(remote.Name, "\n\r\x00\t ") {
		return fmt.Errorf("git remote name %q contains whitespace or control characters", remote.Name)
	}
	if strings.HasPrefix(remote.Name, "-") {
		return fmt.Errorf("git remote name %q must not start with '-'", remote.Name)
	}
	if strings.ContainsAny(remote.URL, "\n\r\x00") {
		return fmt.Errorf("git remote url for %q contains control characters", remote.Name)
	}
	if strings.HasPrefix(remote.URL, "-") {
		return fmt.Errorf("git remote url for %q must not start with '-'", remote.Name)
	}
	return nil
}

type fixtureRegistry struct {
	uploaders []FixtureUploader
}

func newFixtureRegistry() *fixtureRegistry {
	return &fixtureRegistry{
		// Order matters: the git repo must exist and be on the right branch
		// before inline context.files are written, so those files land on the
		// target branch as case overrides instead of being clobbered by (or
		// aborting) the branch switch. apply_diff runs last, on top of both.
		uploaders: []FixtureUploader{
			&repoFixtureUploader{},
			&gitInitUploader{},
			&gitCheckoutUploader{},
			&contextFilesUploader{},
			&applyDiffUploader{},
		},
	}
}

func (fr *fixtureRegistry) UploadAll(ctx context.Context, rt runtime.Runtime, caseCfg *config.CaseConfig, skillDir, fixtureBaseDir string) error {
	for _, uploader := range fr.uploaders {
		if err := uploader.Upload(ctx, rt, caseCfg, skillDir, fixtureBaseDir); err != nil {
			return err
		}
	}
	return nil
}
