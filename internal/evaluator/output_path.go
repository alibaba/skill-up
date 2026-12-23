package evaluator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/alibaba/skill-up/internal/redact"
	"github.com/alibaba/skill-up/internal/runtime"
)

// openOutputRoot opens the configured output directory as an os.Root, creating
// the directory itself when it is missing. Callers remove, create and write
// below it through the returned root, so the operating system resolves every
// path component inside the output directory and refuses one that leaves it,
// whether through a ".." segment or through a symbolic link already present
// in the tree. Comparing path names cannot see such a link. os.Root follows a
// link only when its target is relative and stays inside the root.
func (e *defaultEvaluator) openOutputRoot() (*os.Root, error) {
	if err := os.MkdirAll(e.outputDir, 0o755); err != nil {
		return nil, err
	}
	return os.OpenRoot(e.outputDir)
}

// mkdirRoot creates rel below root and returns it opened as its own os.Root,
// which confines whatever is written through it to that one directory.
func mkdirRoot(root *os.Root, rel string) (*os.Root, error) {
	if err := root.MkdirAll(rel, 0o755); err != nil {
		return nil, err
	}
	return root.OpenRoot(rel)
}

// resetOutputDir removes whatever is at rel below the output directory,
// recreates it as an empty directory and returns it opened as its own os.Root.
func (e *defaultEvaluator) resetOutputDir(rel string) (*os.Root, error) {
	root, err := e.openOutputRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck
	if err := root.RemoveAll(rel); err != nil {
		return nil, err
	}
	return mkdirRoot(root, rel)
}

// openArtifactDir creates targetDir when needed and returns it opened as its
// own os.Root. With a configured output directory, targetDir is created and
// opened through the output root, so a target outside it is refused. Without
// one, targetDir is a caller-owned artifact directory and is used as given.
func (e *defaultEvaluator) openArtifactDir(targetDir string) (*os.Root, error) {
	if e.outputDir == "" {
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			return nil, err
		}
		return os.OpenRoot(targetDir)
	}
	rootAbs, err := filepath.Abs(e.outputDir)
	if err != nil {
		return nil, err
	}
	targetAbs, err := filepath.Abs(targetDir)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil {
		return nil, err
	}
	root, err := e.openOutputRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck
	return mkdirRoot(root, rel)
}

// ensureArtifactDir creates targetDir under the same rules as openArtifactDir.
func (e *defaultEvaluator) ensureArtifactDir(targetDir string) error {
	dir, err := e.openArtifactDir(targetDir)
	if err != nil {
		return err
	}
	return dir.Close()
}

// downloadIntoRoot copies the runtime file source to name inside dir.
//
// Runtime.DownloadFile only takes a host path, and the operating system
// resolves a path string with no regard for dir. The file is therefore
// downloaded into a private staging directory first, and the copy into the
// output tree goes through dir, which refuses a destination that leaves it.
// A download that is not a regular file is rejected rather than copied: docker
// cp reproduces a symbolic link as a link, and following one here would read a
// host file the runtime never had access to.
func downloadIntoRoot(ctx context.Context, rt runtime.Runtime, dir *os.Root, source, name string) error {
	if redact.Text(name) != name {
		return errors.New("artifact name contains a credential")
	}
	stagingDir, err := os.MkdirTemp("", "skill-up-artifact-*")
	if err != nil {
		return fmt.Errorf("create artifact staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	staged := filepath.Join(stagingDir, "artifact")
	if err := rt.DownloadFile(ctx, source, staged); err != nil {
		return err
	}
	info, err := os.Lstat(staged)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("downloaded artifact is not a regular file (%s)", info.Mode())
	}
	data, err := os.ReadFile(staged)
	if err != nil {
		return err
	}
	safe, err := redact.Artifact(data)
	if err != nil {
		return err
	}

	if parent := filepath.Dir(name); parent != "." {
		if err := dir.MkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	dst, err := dir.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := dst.Write(safe); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}
