package runtime

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/platform"
)

// osWindows is the goruntime.GOOS value for Windows, used by tests that skip
// POSIX-only behavior. Named to satisfy goconst (the literal recurs across
// several skip guards).
const osWindows = "windows"

var logCaptureMu sync.Mutex

func TestNoneRuntimeShellMatchesHostTarget(t *testing.T) {
	rt := &NoneRuntime{}
	if got, want := rt.Shell(), platform.Host().Target; got != want {
		t.Fatalf("Shell() = %+v, want host target %+v", got, want)
	}
}

func TestNoneRuntime_CreateAndClose(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{cfg: Config{Delete: true}}
	if rt.Workspace() != "" {
		t.Fatal("workspace should be empty before Create")
	}

	if err := rt.Create(context.Background()); err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if rt.Workspace() == "" {
		t.Fatal("workspace should not be empty after Create")
	}
	if _, err := os.Stat(rt.Workspace()); err != nil {
		t.Fatalf("workspace dir should exist: %v", err)
	}

	if err := rt.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if _, err := os.Stat(rt.Workspace()); !os.IsNotExist(err) {
		t.Fatal("workspace dir should be removed after Close")
	}
}

func TestNoneRuntimeDefaultWorkspaceParent(t *testing.T) {
	rt := &NoneRuntime{cfg: Config{Delete: true}}
	if err := rt.Create(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	workspace := rt.Workspace()
	if filepath.Base(workspace) != "workspace" {
		t.Fatalf("workspace = %q, want a workspace/ child of the temporary run directory", workspace)
	}
	parent := filepath.Dir(workspace)
	if err := os.WriteFile(filepath.Join(parent, "run-state"), []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("run directory after Close = %v, want removed", err)
	}
}

func TestNoneRuntime_ExistingWorkspaceIsReusedAndPreserved(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	marker := filepath.Join(workspace, "memory.db")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := &NoneRuntime{cfg: Config{
		Delete:       true,
		WorkspaceDir: workspace,
	}}

	if err := rt.Create(context.Background()); err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	want, err := filepath.Abs(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.Workspace(); got != want {
		t.Fatalf("Workspace() = %q, want %q", got, want)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
		t.Fatalf("external workspace marker after Close = %q, %v; want preserved", data, err)
	}
}

func TestNoneRuntime_ExistingWorkspaceMustBeDirectory(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "workspace.txt")
	if err := os.WriteFile(file, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := &NoneRuntime{cfg: Config{WorkspaceDir: file}}
	if err := rt.Create(context.Background()); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("Create error = %v, want not-a-directory error", err)
	}
}

func TestNoneRuntime_StartStop(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start should be no-op: %v", err)
	}
	if err := rt.Stop(context.Background()); err != nil {
		t.Fatalf("Stop should be no-op: %v", err)
	}
	if !rt.RequiresProcessSandbox() {
		t.Fatal("NoneRuntime should require process sandboxing")
	}
}

func TestNewRuntimeErrors(t *testing.T) {
	t.Parallel()

	if _, err := NewRuntime(Config{Type: "unknown"}); err == nil || !strings.Contains(err.Error(), "unknown runtime type") {
		t.Fatalf("NewRuntime unknown error = %v", err)
	}
	if _, err := NewRuntime(Config{Type: "docker"}); err == nil || !strings.Contains(err.Error(), "requires environment.image") {
		t.Fatalf("NewRuntime docker validation error = %v", err)
	}
}

func TestNoneRuntime_UploadDownloadFile(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	// Create a source file
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "input.txt")
	content := "hello world"
	if err := os.WriteFile(srcFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	// Upload
	if err := rt.UploadFile(context.Background(), srcFile, "input.txt"); err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}

	// Verify uploaded
	uploaded := filepath.Join(rt.Workspace(), "input.txt")
	data, err := os.ReadFile(uploaded)
	if err != nil {
		t.Fatalf("uploaded file should exist: %v", err)
	}
	if string(data) != content {
		t.Errorf("uploaded content mismatch: got %q, want %q", string(data), content)
	}

	// Download to another location
	dlDir := t.TempDir()
	dlFile := filepath.Join(dlDir, "output.txt")
	if err := rt.DownloadFile(context.Background(), "input.txt", dlFile); err != nil {
		t.Fatalf("DownloadFile failed: %v", err)
	}

	dlData, err := os.ReadFile(dlFile)
	if err != nil {
		t.Fatalf("downloaded file should exist: %v", err)
	}
	if string(dlData) != content {
		t.Errorf("downloaded content mismatch: got %q, want %q", string(dlData), content)
	}
}

func TestNoneRuntime_UploadFile_PreservesExecutableBit(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == osWindows {
		t.Skip("Unix file modes are not meaningful on Windows")
	}

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	// A skill helper script shipped with the executable bit set.
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "run.sh")
	//nolint:gosec // fixture must be executable to verify permission preservation
	if err := os.WriteFile(srcFile, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := rt.UploadFile(context.Background(), srcFile, "scripts/run.sh"); err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}

	info, err := os.Stat(filepath.Join(rt.Workspace(), "scripts", "run.sh"))
	if err != nil {
		t.Fatalf("uploaded script should exist: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("installed script lost its executable bit: mode = %o, want executable", info.Mode().Perm())
	}
}

func TestNoneRuntime_UploadDownloadDir(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	// Create source dir with files and subdirs
	srcDir := t.TempDir()
	subdir := filepath.Join(srcDir, "sub")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "root.txt"), []byte("root"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subdir, "nested.txt"), []byte("nested"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Upload dir
	if err := rt.UploadDir(context.Background(), srcDir, "src"); err != nil {
		t.Fatalf("UploadDir failed: %v", err)
	}

	// Verify
	if _, err := os.ReadFile(filepath.Join(rt.Workspace(), "src", "root.txt")); err != nil {
		t.Errorf("root.txt should exist: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(rt.Workspace(), "src", "sub", "nested.txt")); err != nil {
		t.Errorf("sub/nested.txt should exist: %v", err)
	}

	// Download
	dlDir := t.TempDir()
	if err := rt.DownloadDir(context.Background(), "src", filepath.Join(dlDir, "dst")); err != nil {
		t.Fatalf("DownloadDir failed: %v", err)
	}

	if _, err := os.ReadFile(filepath.Join(dlDir, "dst", "root.txt")); err != nil {
		t.Errorf("downloaded root.txt should exist: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(dlDir, "dst", "sub", "nested.txt")); err != nil {
		t.Errorf("downloaded sub/nested.txt should exist: %v", err)
	}
}

func TestNoneRuntime_UploadDirSymlinkRoot(t *testing.T) {
	t.Parallel()

	source := writeSymlinkedUploadDirFixture(t)
	rt := &NoneRuntime{workspace: t.TempDir()}
	if err := rt.UploadDir(context.Background(), source, "."); err != nil {
		t.Fatalf("UploadDir returned error: %v", err)
	}
	for rel, want := range map[string]string{"file.txt": "content", "nested/other.txt": "other"} {
		data, err := os.ReadFile(filepath.Join(rt.Workspace(), filepath.FromSlash(rel)))
		if err != nil || string(data) != want {
			t.Errorf("uploaded %s = %q, %v; want %q", rel, data, err, want)
		}
	}
	if info, err := os.Stat(filepath.Join(rt.Workspace(), "empty")); err != nil || !info.IsDir() {
		t.Fatalf("empty directory was not copied: %v", err)
	}
}

func TestNoneRuntime_UploadDirRejectsOutOfRootFileSymlink(t *testing.T) {
	t.Parallel()

	outer := t.TempDir()
	secret := filepath.Join(outer, "secret.txt")
	if err := os.WriteFile(secret, []byte("host-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(outer, "fixture")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(source, "leaked.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	rt := &NoneRuntime{workspace: t.TempDir()}
	if err := rt.UploadDir(context.Background(), source, "."); err == nil {
		t.Fatal("UploadDir succeeded for out-of-root file symlink, want error")
	}
	if _, err := os.Stat(filepath.Join(rt.Workspace(), "leaked.txt")); !os.IsNotExist(err) {
		t.Fatalf("out-of-root symlink target reached workspace: statErr=%v", err)
	}
}

func TestNoneRuntime_Exec(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	ctx := context.Background()

	// Basic command
	result, err := rt.Exec(ctx, "echo hello", ExecOptions{})
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if result.ExitCode != 0 {
		t.Errorf("exit code: got %d, want 0", result.ExitCode)
	}
	if result.Stdout == "" {
		t.Error("stdout should not be empty")
	}

	// Non-zero exit
	result, err = rt.Exec(ctx, "exit 5", ExecOptions{})
	if err != nil {
		t.Fatal("Exec should not error on non-zero exit")
	}
	if result.ExitCode != 5 {
		t.Errorf("exit code: got %d, want 5", result.ExitCode)
	}

	// With custom Cwd - verify by checking a file exists in that dir
	result, err = rt.Exec(ctx, "ls", ExecOptions{Cwd: rt.Workspace()})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 0 {
		t.Errorf("Cwd should be respected: %s", result.Stderr)
	}
}

func TestNoneRuntime_ExecReturnsContextErrorOnTimeout(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// `sleep 1` is POSIX; on Windows cmd.exe falls back to a long ping
	// so the process actually outlives the deadline and gets killed.
	sleepCmd := "sleep 1"
	if goruntime.GOOS == osWindows {
		sleepCmd = "ping -n 3 127.0.0.1 > nul"
	}
	result, err := rt.Exec(ctx, sleepCmd, ExecOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context deadline exceeded, got %v", err)
	}
	if result.ExitCode != -1 {
		t.Fatalf("expected exit code -1 for canceled process, got %d", result.ExitCode)
	}
}

func TestNoneRuntime_ExecLogsDeadlineDelta_OnTimeout(t *testing.T) {
	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	output := captureStdout(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, _ = rt.Exec(ctx, "sleep 1", ExecOptions{})
	})

	if !strings.Contains(output, "command killed by context (context deadline exceeded") {
		t.Fatalf("expected timeout reason in log, got: %s", output)
	}
	if !strings.Contains(output, "deadline elapsed by") {
		t.Fatalf("expected deadline-elapsed annotation in log, got: %s", output)
	}
}

func TestNoneRuntime_ExecOmitsDeadlineDelta_OnManualCancel(t *testing.T) {
	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	output := captureStdout(t, func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()
		_, _ = rt.Exec(ctx, "sleep 1", ExecOptions{})
	})

	if !strings.Contains(output, "command killed by context (context canceled") {
		t.Fatalf("expected cancel reason in log, got: %s", output)
	}
	// A manual cancel has no deadline; the negative-elapsed annotation must
	// not appear (it would read "deadline elapsed by -…").
	if strings.Contains(output, "deadline elapsed by") {
		t.Fatalf("must not annotate deadline on manual cancel, got: %s", output)
	}
}

func TestNoneRuntime_ExecKillsDescendantsOnTimeout(t *testing.T) {
	if goruntime.GOOS == osWindows {
		// Windows has no POSIX process-group equivalent: a backgrounded
		// grandchild spawned by `&` keeps running after its parent shell is
		// killed by ctx-cancel. configureProcessGroup is a no-op on Windows,
		// so we cannot guarantee descendant termination here. The cleanup
		// contract for native Windows agent runs is documented as best-effort.
		t.Skip("POSIX process-group kill semantics; no Windows equivalent")
	}
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	// A backgrounded descendant tries to write a marker 3s in; if the process
	// group is killed on timeout it never runs.
	_, err := rt.Exec(ctx, "(sleep 3 && touch leaked.txt) & sleep 10", ExecOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context deadline exceeded, got %v", err)
	}

	// Wait past the descendant's would-be write time.
	time.Sleep(4 * time.Second)
	if _, statErr := os.Stat(filepath.Join(rt.Workspace(), "leaked.txt")); statErr == nil {
		t.Fatal("descendant process survived the timeout and wrote leaked.txt")
	}
}

// TestNoneRuntime_ExecTerminatesGracefullyThenEscalates verifies the
// SIGTERM-first escalation path: a command that installs a SIGTERM trap gets a
// chance to run it (writing a marker) before the group is force-killed. This
// exercises the graceful half of the contract — children can release locks and
// clean up rather than being torn down by an immediate SIGKILL.
func TestNoneRuntime_ExecTerminatesGracefullyThenEscalates(t *testing.T) {
	if goruntime.GOOS == osWindows {
		t.Skip("POSIX signal-trap semantics; no Windows equivalent")
	}
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	// The shell traps SIGTERM, writes a marker, and exits. If cancellation used
	// an immediate SIGKILL the trap would never run and the marker would be
	// absent; with SIGTERM-first it is written before the process exits.
	_, err := rt.Exec(ctx, "trap 'touch cleaned.txt; exit 0' TERM; sleep 10", ExecOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context deadline exceeded, got %v", err)
	}

	if _, statErr := os.Stat(filepath.Join(rt.Workspace(), "cleaned.txt")); statErr != nil {
		t.Fatalf("SIGTERM trap did not run before termination: %v", statErr)
	}
}

// TestNoneRuntime_ExecStaleLockDoesNotHangNextCommand is the issue's lock-file
// regression: a first command times out while a background child holds a lock
// (a live process whose PID is recorded in a lock file). After the timeout the
// child's process group must be gone, so a second command that checks the lock
// sees a dead PID and does not block on the stale child.
func TestNoneRuntime_ExecStaleLockDoesNotHangNextCommand(t *testing.T) {
	if goruntime.GOOS == osWindows {
		t.Skip("POSIX process-group kill semantics; no Windows equivalent")
	}
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	// First command: spawn a long-lived background child, record its PID as a
	// lock, then block past the deadline. On timeout the whole group (including
	// the child) must be terminated.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel1()
	_, err := rt.Exec(ctx1, "sleep 60 & echo $! > lock.pid; sleep 30", ExecOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first command: expected context deadline exceeded, got %v", err)
	}

	// Give the group a moment to be reaped after the SIGTERM→SIGKILL path.
	time.Sleep(noneExecKillGrace + 500*time.Millisecond)

	// Second command: read the recorded PID and check whether that process is
	// still alive (kill -0). A stale-but-dead lock must not hold anything up;
	// the command completes promptly and reports the child as gone.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	start := time.Now()
	result, err := rt.Exec(ctx2, `pid=$(cat lock.pid); if kill -0 "$pid" 2>/dev/null; then echo ALIVE; else echo DEAD; fi`, ExecOptions{})
	if err != nil {
		t.Fatalf("second command errored: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("second command hung on stale child for %s", elapsed)
	}
	if !strings.Contains(result.Stdout, "DEAD") {
		t.Fatalf("stale lock child survived timeout; second command saw %q", result.Stdout)
	}
}

func TestNoneRuntime_ExecAddsSpanCommandAttrs(t *testing.T) {
	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	originalProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer func() {
		otel.SetTracerProvider(originalProvider)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Fatalf("shutdown tracer provider: %v", err)
		}
	}()

	ctx, span := provider.Tracer("test").Start(context.Background(), "root")
	result, err := rt.Exec(ctx, "pwd", ExecOptions{Cwd: rt.Workspace()})
	span.End()
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", result.ExitCode)
	}

	var execSpan sdktrace.ReadOnlySpan
	for _, ended := range recorder.Ended() {
		if ended.Name() == "runtime.exec" {
			execSpan = ended
			break
		}
	}
	if execSpan == nil {
		t.Fatalf("runtime.exec span not recorded: %v", recorder.Ended())
	}
	assertSpanAttr(t, execSpan.Attributes(), "process.command", "pwd")
	assertSpanAttr(t, execSpan.Attributes(), "process.cwd", rt.Workspace())
}

func TestNoneRuntime_ExecLogsExitCodeSeverity(t *testing.T) {
	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	logging.SetVerbosity(0)
	defer logging.SetVerbosity(0)

	warnOutput := captureStdout(t, func() {
		_, _ = rt.Exec(context.Background(), "exit 1", ExecOptions{})
	})
	if !strings.Contains(warnOutput, "level=WARNING") {
		t.Fatalf("expected warning log for exit 1, got %q", warnOutput)
	}

	errorOutput := captureStdout(t, func() {
		_, _ = rt.Exec(context.Background(), "exit 5", ExecOptions{})
	})
	if !strings.Contains(errorOutput, "level=ERROR") {
		t.Fatalf("expected error log for exit 5, got %q", errorOutput)
	}

	// Many CLIs (build tools, test runners) write the actual failure
	// context to stdout, not stderr. Ensure that on non-zero exit we
	// surface stdout so users don't see only an exit code with no
	// explanation.
	stdoutOnExit1 := captureStdout(t, func() {
		_, _ = rt.Exec(context.Background(), "echo build-failed-on-stdout; exit 1", ExecOptions{})
	})
	if !strings.Contains(stdoutOnExit1, "stdout: build-failed-on-stdout") {
		t.Fatalf("expected stdout to be logged on exit 1, got %q", stdoutOnExit1)
	}

	stdoutOnExit5 := captureStdout(t, func() {
		_, _ = rt.Exec(context.Background(), "echo build-failed-on-stdout; exit 5", ExecOptions{})
	})
	if !strings.Contains(stdoutOnExit5, "stdout: build-failed-on-stdout") {
		t.Fatalf("expected stdout to be logged on exit 5, got %q", stdoutOnExit5)
	}
}

func assertSpanAttr(t *testing.T, attrs []attribute.KeyValue, key, want string) {
	t.Helper()
	for _, attr := range attrs {
		if string(attr.Key) == key {
			if got := attr.Value.AsString(); got != want {
				t.Fatalf("%s = %q, want %q", key, got, want)
			}
			return
		}
	}
	t.Fatalf("missing span attr %s in %v", key, attrs)
}

func TestNoneRuntime_ExecWithEnv(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	ctx := context.Background()

	// Set a custom env var
	result, err := rt.Exec(ctx, "echo $MY_VAR", ExecOptions{Env: map[string]string{"MY_VAR": "test123"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 0 {
		t.Fatal(result.Stderr)
	}
	if result.Stdout == "" {
		t.Fatal("stdout should not be empty")
	}
}

// TestNoneRuntime_ForwardsEnvLiterally verifies that NoneRuntime forwards
// $-bearing env values literally — matching the docker and opensandbox
// runtimes. Callers that want shell expansion must resolve the value first
// (see internal/agent.probeAndMergePATH) or prepend `export X=...` to the
// command themselves. The runtime never expands.
//
// printf '%s' "$VAR" prints whatever string the runtime handed to the
// shell. If the runtime pre-expanded $CUSTOM_BIN / $PATH the child would
// see "/agent/bin:..." instead of the literal "$CUSTOM_BIN:$PATH".
func TestNoneRuntime_ForwardsEnvLiterally(t *testing.T) {
	if goruntime.GOOS == osWindows {
		// printf '%s' "$VAR" is POSIX-shell syntax; cmd.exe (Windows host
		// shell when no bash is discovered) has no printf and no $VAR
		// expansion. The behavioural contract (env values forwarded
		// literally) is the same on Windows, but this specific assertion
		// can't be expressed there.
		t.Skip("POSIX printf/$VAR assertion; no Windows equivalent")
	}

	rt := &NoneRuntime{cfg: Config{
		Env: map[string]string{
			"CUSTOM_BIN":      "/agent/bin",
			"LITERAL_PATH":    "$CUSTOM_BIN:$PATH",
			"ALSO_UNEXPANDED": "${HOME}/foo",
		},
	}}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	result, err := rt.Exec(context.Background(), `printf '%s\n%s\n' "$LITERAL_PATH" "$ALSO_UNEXPANDED"`, ExecOptions{})
	if err != nil {
		t.Fatalf("Exec returned error: %v", err)
	}
	want := "$CUSTOM_BIN:$PATH\n${HOME}/foo\n"
	if result.Stdout != want {
		t.Fatalf("env values should be passed literally; got %q want %q", result.Stdout, want)
	}
}

func TestNoneRuntime_CloseWithoutCreate(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	// Close without Create should not panic or error
	if err := rt.Close(); err != nil {
		t.Fatalf("Close without Create should be safe: %v", err)
	}
}

func TestNoneRuntime_DownloadDir_AbsoluteWorkspaceSource(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	if err := os.WriteFile(filepath.Join(rt.Workspace(), "marker.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	dlDir := t.TempDir()
	dst := filepath.Join(dlDir, "copy")
	if err := rt.DownloadDir(context.Background(), rt.Workspace(), dst); err != nil {
		t.Fatalf("DownloadDir with absolute workspace path: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dst, "marker.txt"))
	if err != nil || string(data) != "x" {
		t.Fatalf("expected marker in download: %v %q", err, data)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	logCaptureMu.Lock()
	defer logCaptureMu.Unlock()

	var buf bytes.Buffer
	restoreOutput := logging.SetOutputForTest(&buf)

	fn()

	restoreOutput()
	return buf.String()
}

func TestNoneRuntime_UploadFile_AbsoluteTargetPath(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	outDir := t.TempDir()
	targetAbs := filepath.Join(outDir, "deep", "out.txt")
	src := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(src, []byte("abs"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.UploadFile(context.Background(), src, targetAbs); err != nil {
		t.Fatalf("UploadFile absolute target: %v", err)
	}
	data, err := os.ReadFile(targetAbs)
	if err != nil || string(data) != "abs" {
		t.Fatalf("read back: %v %q", err, data)
	}
}

func TestNoneRuntime_UploadDir_AbsoluteTargetPath(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}

	outRoot := t.TempDir()
	targetAbs := filepath.Join(outRoot, "tree")
	if err := rt.UploadDir(context.Background(), srcDir, targetAbs); err != nil {
		t.Fatalf("UploadDir absolute target: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(targetAbs, "a.txt"))
	if err != nil || string(data) != "a" {
		t.Fatalf("read back: %v %q", err, data)
	}
}

func TestNoneRuntime_UploadFile_NestedPath(t *testing.T) {
	t.Parallel()

	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "f.txt")
	if err := os.WriteFile(srcFile, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Upload to nested path
	if err := rt.UploadFile(context.Background(), srcFile, "a/b/c/f.txt"); err != nil {
		t.Fatalf("UploadFile with nested path failed: %v", err)
	}

	// Verify
	if _, err := os.ReadFile(filepath.Join(rt.Workspace(), "a", "b", "c", "f.txt")); err != nil {
		t.Errorf("nested file should exist: %v", err)
	}
}

func TestNoneRuntime_UploadFile_LinkedTargets(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, link, linkTo, target string
		makeLink                   func(target, link string) error
		wantErr                    bool
		wantHost                   string
	}{
		{name: "state file symlink", link: ".skill-up/judge/a.json", linkTo: "a.json", target: ".skill-up/judge/a.json", makeLink: os.Symlink, wantHost: "host"},
		{name: "state file hard link", link: ".skill-up/judge/a.json", linkTo: "a.json", target: ".skill-up/judge/a.json", makeLink: os.Link, wantHost: "host"},
		{name: "state directory symlink", link: ".skill-up/judge", linkTo: ".", target: ".skill-up/judge/a.json", makeLink: os.Symlink, wantErr: true, wantHost: "host"},
		{name: "symlink outside the state directory", link: ".claude", linkTo: ".", target: ".claude/a.json", makeLink: os.Symlink, wantHost: "upload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := &NoneRuntime{cfg: Config{WorkspaceDir: t.TempDir()}}
			if err := rt.Create(t.Context()); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			hostFile := filepath.Join(outside, "a.json")
			source := filepath.Join(t.TempDir(), "source")
			for path, content := range map[string]string{hostFile: "host", source: "upload"} {
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(rt.Workspace(), filepath.FromSlash(tc.link))
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}

			// Callers pass both spellings of a workspace path. Each one starts
			// from a fresh link and an untouched host file.
			uploaded := filepath.Join(rt.Workspace(), filepath.FromSlash(tc.target))
			for _, target := range []string{filepath.FromSlash(tc.target), uploaded} {
				resetLinkedTarget(t, hostFile, link, func() error {
					return tc.makeLink(filepath.Join(outside, tc.linkTo), link)
				})
				err := rt.UploadFile(t.Context(), source, target)
				if (err != nil) != tc.wantErr {
					t.Fatalf("UploadFile(%s) error = %v, want error %t", target, err, tc.wantErr)
				}
				assertFileContent(t, hostFile, tc.wantHost)
				if !tc.wantErr {
					assertFileContent(t, uploaded, "upload")
				}
			}
		})
	}
}

// resetLinkedTarget restores the host file and recreates the link at link.
func resetLinkedTarget(t *testing.T, hostFile, link string, makeLink func() error) {
	t.Helper()
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostFile, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := makeLink(); err != nil {
		t.Skipf("links unavailable: %v", err)
	}
}

func TestNoneRuntime_UploadFile_StateDirectoryTarget(t *testing.T) {
	t.Parallel()
	rt := &NoneRuntime{cfg: Config{WorkspaceDir: t.TempDir()}}
	if err := rt.Create(t.Context()); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(source, []byte("upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(rt.Workspace(), ".skill-up", "judge")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := rt.UploadFile(t.Context(), source, filepath.Join(".skill-up", "judge")); err == nil {
		t.Fatal("UploadFile onto an existing directory succeeded, want an error")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("directory target was replaced: %v, %v", info, err)
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Fatalf("%s = %q, %v, want %q", path, data, err, want)
	}
}

func TestMaskCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"short", "echo hello", "echo hello"},
		{"exactly 200 runes", strings.Repeat("a", 200), strings.Repeat("a", 200)},
		{"201 runes", strings.Repeat("a", 201), strings.Repeat("a", 200) + "..."},
		{"chinese under limit", strings.Repeat("\u4f60", 200), strings.Repeat("\u4f60", 200)},
		{"chinese over limit", strings.Repeat("\u4f60", 201), strings.Repeat("\u4f60", 200) + "..."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := maskCommand(tt.input)
			if got != tt.want {
				t.Errorf("maskCommand() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNoneRuntime_MergeEnv(t *testing.T) {
	t.Parallel()
	rt := &NoneRuntime{}
	rt.MergeEnv(map[string]string{"FOO": "1", "BAR": "2"})
	if got := rt.cfg.Env["FOO"]; got != "1" {
		t.Fatalf("FOO = %q, want 1", got)
	}
	if got := rt.cfg.Env["BAR"]; got != "2" {
		t.Fatalf("BAR = %q, want 2", got)
	}
	// Second call overlays; later keys win.
	rt.MergeEnv(map[string]string{"BAR": "overridden", "BAZ": "3"})
	if got := rt.cfg.Env["BAR"]; got != "overridden" {
		t.Fatalf("BAR after overlay = %q, want overridden", got)
	}
	if got := rt.cfg.Env["BAZ"]; got != "3" {
		t.Fatalf("BAZ = %q, want 3", got)
	}
	if got := rt.cfg.Env["FOO"]; got != "1" {
		t.Fatalf("FOO after overlay = %q, want 1 preserved", got)
	}
	// Empty map is a no-op.
	rt.MergeEnv(nil)
	rt.MergeEnv(map[string]string{})
	if len(rt.cfg.Env) != 3 {
		t.Fatalf("env length = %d, want 3 after no-op calls", len(rt.cfg.Env))
	}
}

// TestMergeEnv covers the layering NoneRuntime.Exec applies: host env, then
// runtime config, then per-call env. Windows treats names that differ only in
// case as one variable, so on a Windows target a later layer must replace the
// earlier spelling instead of travelling beside it; POSIX targets keep each
// spelling distinct.
func TestMergeEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		host       []string
		persistent map[string]string
		call       map[string]string
		goos       string
		want       []string
	}{
		{
			name:       "posix keeps every spelling",
			host:       []string{"Path=host", "HOME=/home/user"},
			persistent: map[string]string{"PATH": "config"},
			call:       map[string]string{"path": "call"},
			goos:       platform.GOOSLinux,
			want:       []string{"HOME=/home/user", "PATH=config", "Path=host", "path=call"},
		},
		{
			name:       "posix same spelling still layers",
			host:       []string{"PATH=host"},
			persistent: map[string]string{"PATH": "config"},
			call:       map[string]string{"PATH": "call"},
			goos:       platform.GOOSDarwin,
			want:       []string{"PATH=call"},
		},
		{
			name:       "windows runtime config replaces host spelling",
			host:       []string{"Path=host", `SystemRoot=C:\Windows`},
			persistent: map[string]string{"PATH": "config"},
			goos:       platform.GOOSWindows,
			want:       []string{"PATH=config", `SystemRoot=C:\Windows`},
		},
		{
			name:       "windows per-call replaces runtime config and host",
			host:       []string{"Path=host", `SystemRoot=C:\Windows`},
			persistent: map[string]string{"PATH": "config"},
			call:       map[string]string{"path": "call"},
			goos:       platform.GOOSWindows,
			want:       []string{`SystemRoot=C:\Windows`, "path=call"},
		},
		{
			name: "windows per-call replaces host without runtime config",
			host: []string{"PATH=host"},
			call: map[string]string{"Path": "call"},
			goos: platform.GOOSWindows,
			want: []string{"Path=call"},
		},
		{
			name:       "windows spellings inside one layer resolve to the last sorted",
			host:       []string{"Path=host"},
			persistent: map[string]string{"PATH": "upper", "Path": "mixed", "path": "lower"},
			goos:       platform.GOOSWindows,
			want:       []string{"path=lower"},
		},
		{
			name: "windows keeps drive working directory entries",
			host: []string{`=C:=C:\work`, `=D:=D:\data`, "Path=host"},
			goos: platform.GOOSWindows,
			want: []string{`=C:=C:\work`, `=D:=D:\data`, "Path=host"},
		},
		{
			name: "values keep later equals signs and malformed entries are dropped",
			host: []string{"OPTS=a=b", "malformed"},
			goos: platform.GOOSLinux,
			want: []string{"OPTS=a=b"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Repeat: the defect this guards against followed map iteration
			// order, so a single merge could produce the right answer by luck.
			for range 50 {
				got := mergeEnv(tt.host, tt.persistent, tt.call, tt.goos)
				if !slices.Equal(got, tt.want) {
					t.Fatalf("mergeEnv() = %q, want %q", got, tt.want)
				}
			}
		})
	}
}

func TestDropEnvKeySpellings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		want map[string]string
	}{
		{
			name: "windows drops other spellings of an incoming name",
			goos: platform.GOOSWindows,
			want: map[string]string{"HOME": "home", "PATH_EXTRA": "extra", "TOKEN": "old"},
		},
		{
			name: "posix drops nothing",
			goos: platform.GOOSLinux,
			want: map[string]string{"HOME": "home", "PATH_EXTRA": "extra", "Path": "config", "TOKEN": "old"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			target := map[string]string{"Path": "config", "HOME": "home", "PATH_EXTRA": "extra", "TOKEN": "old"}
			dropEnvKeySpellings(target, map[string]string{"PATH": "probed", "TOKEN": "new"}, tt.goos)
			if !maps.Equal(target, tt.want) {
				t.Fatalf("target = %v, want %v", target, tt.want)
			}
		})
	}
}

// TestDropEnvKeySpellings_SameMap covers a caller that merges the map the
// runtime already holds: target and src are then one map, and dropping the
// names about to be set would empty it before the merge could copy them back.
func TestDropEnvKeySpellings_SameMap(t *testing.T) {
	t.Parallel()

	for _, goos := range []string{platform.GOOSWindows, platform.GOOSLinux} {
		env := map[string]string{"PATH": "configured", "Path": "other"}
		dropEnvKeySpellings(env, env, goos)
		if want := map[string]string{"PATH": "configured", "Path": "other"}; !maps.Equal(env, want) {
			t.Fatalf("%s: env = %v, want %v", goos, env, want)
		}
	}
}

// TestNoneRuntime_MergeEnv_ConfigEnvMergedIntoItself guards the idempotent
// merge: NewRuntime keeps Config.Env by reference, so merging that same map
// back must leave it intact.
func TestNoneRuntime_MergeEnv_ConfigEnvMergedIntoItself(t *testing.T) {
	t.Parallel()

	env := map[string]string{"PATH": "configured"}
	rt, err := NewRuntime(Config{Type: "none", Env: env})
	if err != nil {
		t.Fatal(err)
	}
	rt.MergeEnv(env)

	if want := map[string]string{"PATH": "configured"}; !maps.Equal(env, want) {
		t.Fatalf("env after merging into itself = %v, want %v", env, want)
	}
}

// TestNoneRuntime_EnvKeysStayCaseSensitiveOnPOSIX pins the other half of the
// Windows key folding: on a POSIX host, spellings that differ only in case
// are separate variables at every layer and all of them reach the child.
func TestNoneRuntime_EnvKeysStayCaseSensitiveOnPOSIX(t *testing.T) {
	if goruntime.GOOS == osWindows {
		t.Skip("Windows folds environment variable names; covered by the Windows e2e test")
	}
	t.Setenv("Skill_Up_Env_Probe", "process")

	rt := &NoneRuntime{cfg: Config{Env: map[string]string{"SKILL_UP_ENV_PROBE": "config"}}}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()
	rt.MergeEnv(map[string]string{"skill_up_ENV_probe": "merged"})

	res, err := rt.Exec(
		context.Background(),
		`printf '%s|%s|%s|%s' "$Skill_Up_Env_Probe" "$SKILL_UP_ENV_PROBE" "$skill_up_ENV_probe" "$skill_up_env_probe"`,
		ExecOptions{Env: map[string]string{"skill_up_env_probe": "call"}},
	)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if want := "process|config|merged|call"; res.Stdout != want {
		t.Fatalf("stdout = %q, want %q", res.Stdout, want)
	}
}

func TestNoneRuntime_MergeEnv_VisibleToSubsequentExec(t *testing.T) {
	t.Parallel()
	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()

	rt.MergeEnv(map[string]string{"SKILL_UP_MERGE_TEST": "visible"})

	res, err := rt.Exec(context.Background(), `printf '%s' "$SKILL_UP_MERGE_TEST"`, ExecOptions{})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Stdout != "visible" {
		t.Fatalf("Exec saw SKILL_UP_MERGE_TEST=%q, want visible", res.Stdout)
	}
}

func TestNoneRuntime_Exec_WaitDelayWithCleanExitIsSuccess(t *testing.T) {
	// A process that exits 0 but leaves a background child holding stdout
	// past WaitDelay must surface as a successful exec — not a hard error.
	// Before the fix, classifyExecError returned (-1, exec.ErrWaitDelay)
	// and built-in agents were reported as failed even after producing
	// valid output.
	rt := &NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })

	result, err := rt.Exec(context.Background(), `echo hello; (sleep 30 &); exit 0`, ExecOptions{})
	if err != nil {
		t.Fatalf("Exec: %v (WaitDelay must not surface as a hard error)", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
	}
	if !strings.Contains(result.Stdout, "hello") {
		t.Fatalf("Stdout = %q, want it to contain the pre-WaitDelay output", result.Stdout)
	}
}
