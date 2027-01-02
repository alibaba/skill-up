package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/alibaba/skill-up/internal/runtime"
)

// ListSkillFiles returns a list of files to sync for a skill,
// applying include patterns followed by exclude patterns. The evals directory
// is always excluded because it belongs to the evaluation harness.
//
// The source directory is resolved through symlinks first: filepath.Walk does
// not follow a symlinked root, which would otherwise silently select only the
// link node itself.
func ListSkillFiles(sourceDir string, include, exclude []string) ([]string, error) {
	if err := validateSkillFilePatterns(include); err != nil {
		return nil, err
	}
	if err := validateSkillFilePatterns(exclude); err != nil {
		return nil, err
	}

	resolvedDir, err := filepath.EvalSymlinks(sourceDir)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve skill source %s: %w", sourceDir, err)
	}

	selector := skillFileSelector{sourceDir: resolvedDir, include: include, exclude: exclude}
	if err := filepath.Walk(resolvedDir, selector.visit); err != nil {
		return nil, err
	}

	return selector.files, nil
}

type skillFileSelector struct {
	sourceDir string
	include   []string
	exclude   []string
	files     []string
}

func (s *skillFileSelector) visit(path string, info os.FileInfo, walkErr error) error {
	if walkErr != nil {
		return walkErr
	}
	rel, err := filepath.Rel(s.sourceDir, path)
	if err != nil {
		return err
	}
	relSlash := filepath.ToSlash(rel)
	if relSlash == "evals" {
		// Walk treats a symlink as a file, so SkipDir would skip its remaining siblings.
		if info.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}

	excluded, err := matchesSkillPatterns(s.exclude, relSlash)
	if err != nil {
		return err
	}
	if !excluded && info.IsDir() {
		excluded, err = matchesSkillDirectory(s.exclude, relSlash)
		if err != nil {
			return err
		}
	}
	if excluded {
		if info.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}
	if info.IsDir() {
		s.files = append(s.files, rel)
		return nil
	}

	included, err := s.isIncluded(relSlash)
	if err != nil {
		return err
	}
	if included {
		s.files = append(s.files, rel)
	}
	return nil
}

func (s *skillFileSelector) isIncluded(rel string) (bool, error) {
	if len(s.include) == 0 {
		return true, nil
	}
	return matchesSkillPatterns(s.include, rel)
}

func validateSkillFilePatterns(patterns []string) error {
	for _, pattern := range patterns {
		if !doublestar.ValidatePattern(pattern) {
			return fmt.Errorf("invalid skill file pattern %q", pattern)
		}
	}
	return nil
}

func matchSkillPattern(pattern, rel string) (bool, error) {
	// Walk's root is not a hidden entry. Only explicit root or whole-tree patterns match it.
	if rel == "." {
		switch pattern {
		case ".", "./**", "*", "**", "**/*":
			return true, nil
		}
		return false, nil
	}
	return doublestar.Match(strings.TrimPrefix(pattern, "./"), rel)
}

func matchesSkillPatterns(patterns []string, rel string) (bool, error) {
	for _, pattern := range patterns {
		matched, err := matchSkillPattern(pattern, rel)
		if err != nil {
			return false, fmt.Errorf("invalid skill file pattern %q: %w", pattern, err)
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

func matchesSkillDirectory(patterns []string, rel string) (bool, error) {
	for _, pattern := range patterns {
		if !strings.HasSuffix(pattern, "/**") {
			continue
		}
		dir := strings.TrimSuffix(pattern, "/**")
		matched, err := matchSkillPattern(dir, rel)
		if err != nil {
			return false, fmt.Errorf("invalid skill file pattern %q: %w", pattern, err)
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

// installSkill uploads a skill directory to the target path,
// applying its configured include and exclude patterns.
// target is relative to workspace, runtime handles path resolution.
func installSkill(ctx context.Context, rt Runtime, source, target string, include, exclude []string) error { // nolint: unparam // ctx required by interface
	filteredExclude := exclude
	if _, localWorkspace := rt.(*runtime.NoneRuntime); localWorkspace {
		var alreadyInstalled bool
		var err error
		filteredExclude, alreadyInstalled, err = excludeInstallTarget(rt.Workspace(), source, target, exclude)
		if err != nil {
			return err
		}
		if alreadyInstalled {
			return nil
		}
	}
	files, err := ListSkillFiles(source, include, filteredExclude)
	if err != nil {
		return err
	}

	uploaded := 0
	for _, file := range files {
		srcPath := filepath.Join(source, file)
		info, err := os.Stat(srcPath)
		if err != nil {
			return err
		}

		if info.IsDir() {
			continue
		}

		relDstPath := filepath.Join(target, file)
		if err := rt.UploadFile(ctx, srcPath, relDstPath); err != nil {
			return err
		}
		uploaded++
	}

	// A skill install that uploads nothing is never intentional: it means the
	// source was empty, unreadable, or the include/exclude filters matched
	// nothing — and silently running with_skill without the skill invalidates
	// the evaluation. Fail loudly instead.
	if uploaded == 0 {
		return fmt.Errorf("skill source %s selected 0 files (include=%v exclude=%v): refusing to install an empty skill", source, include, exclude)
	}

	return nil
}

func excludeInstallTarget(workspace, source, target string, exclude []string) ([]string, bool, error) {
	sourcePath, err := filepath.Abs(filepath.Clean(source))
	if err != nil {
		return nil, false, fmt.Errorf("resolve skill source: %w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(sourcePath); resolveErr == nil {
		sourcePath = resolved
	}
	targetPath := filepath.Clean(target)
	if !filepath.IsAbs(targetPath) {
		// filepath.EvalSymlinks fails for a workspace under a Windows NTFS
		// directory junction even though the directory exists and is
		// accessible (golang/go#82447). Fall back to the lexical workspace
		// root, the same bound the custom engine uses, so an install is not
		// rejected over an unresolvable workspace.
		workspacePath := filepath.Clean(workspace)
		if resolved, resolveErr := filepath.EvalSymlinks(workspace); resolveErr == nil {
			workspacePath = resolved
		}
		targetPath = filepath.Join(workspacePath, targetPath)
	}
	targetPath, err = filepath.Abs(targetPath)
	if err != nil {
		return nil, false, fmt.Errorf("resolve skill target: %w", err)
	}
	targetResolved := false
	if resolved, resolveErr := resolvePotentialInstallPath(targetPath); resolveErr == nil {
		targetPath = resolved
		targetResolved = true
	}
	if relTarget, found := relativePathByIdentity(sourcePath, targetPath); found {
		return installTargetExclusions(exclude, relTarget)
	}
	if !targetResolved {
		if relTarget, found := relativeDescendantPathByIdentity(sourcePath, targetPath); found {
			return installTargetExclusions(exclude, relTarget)
		}
	}
	relTarget, err := filepath.Rel(sourcePath, targetPath)
	if err != nil {
		if !strings.EqualFold(filepath.VolumeName(sourcePath), filepath.VolumeName(targetPath)) {
			return exclude, false, nil
		}
		return nil, false, fmt.Errorf("resolve skill target relative to source: %w", err)
	}
	if filepath.IsAbs(relTarget) || relTarget == ".." || strings.HasPrefix(relTarget, ".."+string(filepath.Separator)) {
		return exclude, false, nil
	}
	return installTargetExclusions(exclude, relTarget)
}

func resolvePotentialInstallPath(path string) (string, error) {
	current := filepath.Clean(path)
	missing := make([]string, 0)
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, resolveErr := filepath.EvalSymlinks(current)
			if resolveErr != nil {
				return "", resolveErr
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		next := filepath.Dir(current)
		if next == current {
			return path, nil
		}
		missing = append(missing, filepath.Base(current))
		current = next
	}
}

func relativePathByIdentity(parent, child string) (string, bool) {
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return "", false
	}
	current := filepath.Clean(child)
	parts := make([]string, 0)
	for {
		if info, statErr := os.Stat(current); statErr == nil && os.SameFile(parentInfo, info) {
			for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
				parts[i], parts[j] = parts[j], parts[i]
			}
			if len(parts) == 0 {
				return ".", true
			}
			return filepath.Join(parts...), true
		}
		next := filepath.Dir(current)
		if next == current {
			return "", false
		}
		parts = append(parts, filepath.Base(current))
		current = next
	}
}

func relativeDescendantPathByIdentity(parent, child string) (string, bool) {
	missing, existingInfo, ok := deepestExistingDir(child)
	if !ok {
		return "", false
	}
	var matchedRel string
	found := false
	walkErr := filepath.WalkDir(parent, func(path string, d os.DirEntry, err error) error {
		// Best-effort identity walk: unreadable entries just fail to match,
		// and the caller falls back to filepath.Rel.
		if err != nil || !d.IsDir() {
			return nil //nolint:nilerr // skip unreadable entries; absence is reported via found
		}
		info, statErr := os.Stat(path)
		if statErr != nil || !os.SameFile(info, existingInfo) {
			return nil //nolint:nilerr // an unstat-able path cannot have a verified identity
		}
		rel, relErr := filepath.Rel(parent, path)
		if relErr != nil {
			return nil //nolint:nilerr // unmatchable path; caller falls back to filepath.Rel
		}
		matchedRel = rel
		found = true
		return filepath.SkipAll
	})
	if walkErr != nil || !found {
		return "", false
	}
	parts := make([]string, 0, len(missing)+1)
	if matchedRel != "." {
		parts = append(parts, matchedRel)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		parts = append(parts, missing[i])
	}
	if len(parts) == 0 {
		return ".", true
	}
	return filepath.Join(parts...), true
}

func deepestExistingDir(path string) ([]string, os.FileInfo, bool) {
	current := filepath.Clean(path)
	missing := make([]string, 0)
	for {
		if info, err := os.Stat(current); err == nil {
			if !info.IsDir() {
				return nil, nil, false
			}
			return missing, info, true
		}
		next := filepath.Dir(current)
		if next == current {
			return nil, nil, false
		}
		missing = append(missing, filepath.Base(current))
		current = next
	}
}

// The install target is a literal directory name inside a list of doublestar patterns.
var escapeSkillTarget = strings.NewReplacer(
	`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "]", `\]`, "{", `\{`, "}", `\}`,
)

func installTargetExclusions(exclude []string, relTarget string) ([]string, bool, error) {
	if relTarget == "." {
		return exclude, true, nil
	}
	relTarget = escapeSkillTarget.Replace(filepath.ToSlash(relTarget))
	filtered := slices.Clone(exclude)
	return append(filtered, ".git", ".git/**", relTarget, relTarget+"/**"), false, nil
}
