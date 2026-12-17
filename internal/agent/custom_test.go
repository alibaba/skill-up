package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

func newCustomTestRuntime(t *testing.T) *runtime.NoneRuntime {
	t.Helper()
	rt := &runtime.NoneRuntime{}
	if err := rt.Create(context.Background()); err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func customLocalAgent(custom *config.CustomEngineConfig) *CustomAgent {
	return NewCustomAgent(Config{Name: "my-agent", Custom: custom})
}

func TestCustomAgent_OutputFileLogsRedactSecrets(t *testing.T) {
	logging.SetVerbosity(1)
	defer logging.SetVerbosity(0)

	for _, source := range []string{"api_key", "custom_env"} {
		t.Run(source, func(t *testing.T) {
			rt := newCustomTestRuntime(t)
			secret := strings.Join([]string{"output", "file", "secret"}, "-")
			custom := &config.CustomEngineConfig{Local: &config.CustomLocalConfig{OutputFile: "configured"}}
			ag := customLocalAgent(custom)
			if source == "api_key" {
				ag.Cfg.APIKey = secret
			} else {
				custom.Env = map[string]string{"CUSTOM_TOKEN": secret}
			}
			outside := filepath.Join(t.TempDir(), secret+".json")
			inside := filepath.Join(rt.Workspace(), secret+".json")
			output := captureStdout(t, func() {
				if ag.clearStaleOutputFile(context.Background(), rt, outside) {
					t.Fatal("cleared a path outside the workspace")
				}
				for _, path := range []string{outside, inside} {
					raw, produced := ag.readRawResult(context.Background(), rt, custom, ExecResult{Stdout: "fallback"}, path)
					if raw != "fallback" || produced {
						t.Fatalf("readRawResult = (%q, %v), want stdout fallback", raw, produced)
					}
				}
			})
			if strings.Contains(output, secret) || !strings.Contains(output, "***REDACTED***") {
				t.Fatalf("output file diagnostics did not redact secrets: %q", output)
			}
		})
	}
}

func TestCustomAgent_RunLocal_RejectsAPIKeyInPaths(t *testing.T) {
	for _, field := range []string{"input_file", "output_file", "cwd"} {
		for _, indirect := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/kwargs=%v", field, indirect), func(t *testing.T) {
				rt := newCustomTestRuntime(t)
				secret := "fixture-path-secret"
				path := "${api_key}.json"
				custom := &config.CustomEngineConfig{
					Transport: "local",
					Local:     &config.CustomLocalConfig{Command: "printf", Args: []string{"done"}},
				}
				if indirect {
					custom.Kwargs = map[string]string{"target": "../${api_key}.json"}
					path = "${kwargs.target}"
				}
				switch field {
				case "input_file":
					custom.Local.InputFile = path
				case "output_file":
					custom.Local.OutputFile = path
				case "cwd":
					custom.Local.Cwd = path
				}
				ag := NewCustomAgent(Config{Name: "test", APIKey: secret, Custom: custom})
				output := captureStdout(t, func() {
					_, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
					if err == nil || !strings.Contains(err.Error(), "engine.custom.local."+field+" contains the API key") {
						t.Fatalf("expected credential path rejection, got %v", err)
					}
					logging.Warnf("custom run failed: %v", err)
				})
				if strings.Contains(output, secret) {
					t.Fatalf("credential leaked in diagnostics: %s", output)
				}
				if _, err := os.Stat(filepath.Join(rt.Workspace(), secret+".json")); !os.IsNotExist(err) {
					t.Fatalf("credential path was used: %v", err)
				}
			})
		}
	}
}

func TestCustomAgent_CustomWorkspacePath_RedactsEscapingSymlink(t *testing.T) {
	rt := newCustomTestRuntime(t)
	secret := strings.Join([]string{"fixture", "symlink", "secret"}, "-")
	outside := filepath.Join(t.TempDir(), secret)
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rt.Workspace(), "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	ag := NewCustomAgent(Config{APIKey: secret})
	_, err := ag.customWorkspacePath(rt, "link/result.json", "local.input_file")
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected safe workspace error, got %v", err)
	}
}

func TestCustomAgent_CustomWorkspacePath_RejectsResolvedAPIKey(t *testing.T) {
	rt := newCustomTestRuntime(t)
	secret := strings.Join([]string{"fixture", "symlink", "secret"}, "-")
	if err := os.Mkdir(filepath.Join(rt.Workspace(), secret), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(rt.Workspace(), "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	ag := NewCustomAgent(Config{APIKey: secret})
	_, err := ag.customWorkspacePath(rt, "link/result.json", "local.input_file")
	if err == nil || !strings.Contains(err.Error(), "contains the API key") || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected safe credential path rejection, got %v", err)
	}
}

func userMessages() []transcript.Message {
	return []transcript.Message{{Role: transcript.RoleUser, Content: "review the diff"}}
}

func TestCustomAgent_RunLocal_PromptPreservesSerializedCorrection(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	correctionEnvelope := "original judge request\nprevious invalid response\ncorrection instructions"
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		ResponseFormat: "text",
		Local: &config.CustomLocalConfig{
			Command: "printf",
			Args:    []string{"%s", "${prompt}"},
		},
	})

	result, err := ag.Run(context.Background(), rt, ExecOptions{}, []transcript.Message{{
		Role:    transcript.RoleUser,
		Content: correctionEnvelope,
		Turn:    2,
	}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.FinalMessage != correctionEnvelope {
		t.Fatalf("custom ${prompt} lost correction context: got %q want %q", result.FinalMessage, correctionEnvelope)
	}
}

func TestCustomAgent_RunLocal_StdoutSessionResult(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := NewCustomAgent(Config{Name: "my-agent", ModelName: "applied-model", Custom: &config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"done","turns":2}'`},
		},
	}})

	res, err := ag.Run(context.Background(), rt, ExecOptions{AgentMetadata: &runtime.AgentMetadata{CaseID: "c1", Variant: "with_skill"}}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 || res.FinalMessage != "done" || res.Turns != 2 {
		t.Fatalf("unexpected result: %#v", res)
	}
	if res.Engine != "my-agent" {
		t.Errorf("engine = %q, want my-agent", res.Engine)
	}
	if res.AppliedModel != "applied-model" || res.Model != "" {
		t.Fatalf("applied/observed model = %q/%q, want applied-model/unknown", res.AppliedModel, res.Model)
	}
}

func TestCustomAgent_RunLocal_PreservesReportedObservedModel(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := NewCustomAgent(Config{Name: "my-agent", ModelName: "applied-model", Custom: &config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"done","model":"observed-model"}'`},
		},
	}})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.AppliedModel != "applied-model" || res.Model != "observed-model" {
		t.Fatalf("applied/observed model = %q/%q, want applied-model/observed-model", res.AppliedModel, res.Model)
	}
}

func TestCustomAgent_RunLocal_OutputFile(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			Args:       []string{"-c", `mkdir -p "$(dirname '${output_file}')" && echo '{"exit_code":0,"final_message":"from-file"}' > '${output_file}'`},
			OutputFile: "${output_file}",
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "from-file" {
		t.Fatalf("final_message = %q, want from-file", res.FinalMessage)
	}
}

func TestCustomAgent_RunLocal_RelativeCwd(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// "inputs" is created under the workspace when the session input is
	// written; a relative cwd must resolve against the workspace.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Cwd:     "inputs",
			Args:    []string{"-c", `printf '{"exit_code":0,"final_message":"%s"}' "$(pwd)"`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.HasSuffix(res.FinalMessage, "/inputs") {
		t.Fatalf("cwd = %q, want it resolved under the workspace inputs/ dir", res.FinalMessage)
	}
}

func TestCustomAgent_InstallMCP_NoopWithServers(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local:     &config.CustomLocalConfig{Command: "/opt/agent"},
	})

	// CLIAgent.InstallMCP would error here (empty InstallMCPCmd + servers);
	// CustomAgent overrides it to a no-op.
	err := ag.InstallMCP(context.Background(), rt, runtime.MCPConfig{
		Servers: []runtime.MCPServerConfig{{Name: "demo", Mode: "mocked"}},
	})
	if err != nil {
		t.Fatalf("InstallMCP: %v", err)
	}
}

//nolint:dupl // distinct scenario from InputFileEqualsOutputFile (relative cwd vs path collision)
func TestCustomAgent_RunLocal_RelativeOutputFileWithCwd(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// A relative output_file combined with a non-default cwd must still be
	// resolved against the workspace, so readRawResult finds the file.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			Cwd:        "inputs",
			OutputFile: "result.json",
			Args:       []string{"-c", `echo '{"exit_code":0,"final_message":"rel-file"}' > '${output_file}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "rel-file" {
		t.Fatalf("final_message = %q, want rel-file (result read from the relative output file)", res.FinalMessage)
	}
}

func TestCustomAgent_RunLocal_TextFormat(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		ResponseFormat: "text",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", "echo plain output text"},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "plain output text" {
		t.Fatalf("final_message = %q, want plain output text", res.FinalMessage)
	}
}

func TestCustomAgent_RunLocal_IgnoresStaleOutputFile(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// Pre-seed a stale default output file, as a fixture or setup step might.
	stale := filepath.Join(rt.Workspace(), "outputs", "session-result.json")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte(`{"exit_code":0,"final_message":"STALE"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// The command returns its result on stdout and never writes the file.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"fresh-stdout"}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "fresh-stdout" {
		t.Fatalf("final_message = %q, want fresh-stdout (stale output file must be ignored)", res.FinalMessage)
	}
	// output_file was not configured, so the default path must be left
	// untouched — it may be ordinary fixture input.
	if _, statErr := os.Stat(stale); statErr != nil {
		t.Fatalf("default output file was removed though output_file is unset: %v", statErr)
	}
}

func TestCustomAgent_RunLocal_KwargsInOutputFilePath(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// output_file references a kwarg; kwargs must be resolved before the I/O
	// path templates so ${kwargs.profile} expands rather than vanishing.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Kwargs:    map[string]string{"profile": "rep"},
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			OutputFile: "outputs/${kwargs.profile}.json",
			Args:       []string{"-c", `mkdir -p "$(dirname '${output_file}')" && echo '{"exit_code":0,"final_message":"kwarg-path"}' > '${output_file}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "kwarg-path" {
		t.Fatalf("final_message = %q, want kwarg-path (kwargs must resolve in output_file)", res.FinalMessage)
	}
}

func TestCustomAgent_RunLocal_InputFileOmitsKwargs(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// custom.kwargs is adapter configuration, not part of the payload handed to
	// the engine: the local transport materializes the SessionInput inside the
	// runtime workspace, where the engine's child processes — including the
	// agent under test — can read it. The kwarg must still reach the engine
	// through its declared command line.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		ResponseFormat: "text",
		Kwargs:         map[string]string{"profile": "strict"},
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args: []string{"-c", `set -e
test -s "${input_file}" || { echo "input file missing" >&2; exit 1; }
case "$(cat "${input_file}")" in
  *'"kwargs"'*) echo "kwargs leaked into the workspace input file" >&2; exit 1 ;;
esac
printf '%s' "${kwargs.profile}"`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "strict" {
		t.Fatalf("final_message = %q, want strict (kwargs must still render into local.args)", res.FinalMessage)
	}
}

func TestCustomAgent_RunLocal_ClearedStaleOutputRegistered(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// With an explicitly configured output_file, a stale file from a previous
	// run is cleared before the run; that path must be registered so the
	// deletion is excluded from workspace diffs even when the engine returns
	// its result on stdout and never recreates the file.
	stale := filepath.Join(rt.Workspace(), "result.json")
	if err := os.WriteFile(stale, []byte(`{"exit_code":0,"final_message":"STALE"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			OutputFile: "result.json",
			Args:       []string{"-c", `echo '{"exit_code":0,"final_message":"fresh"}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !containsBasename(res.Artifacts.GeneratedFileSources, "result.json") {
		t.Fatalf("generated_file_sources = %v, want the cleared output path registered", res.Artifacts.GeneratedFileSources)
	}
}

func TestCustomAgent_RunLocal_TextIgnoresOutputFile(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// A text engine prints the answer on stdout but also writes a bookkeeping
	// file at the default ${output_file} path; stdout must be graded.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		ResponseFormat: "text",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `mkdir -p outputs && echo bookkeeping > outputs/session-result.json && echo stdout-answer`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "stdout-answer" {
		t.Fatalf("final_message = %q, want stdout-answer (output file must not be graded)", res.FinalMessage)
	}
}

func TestCustomAgent_RunLocal_NonZeroExitCodePreserved(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":3,"final_message":"boom","stderr":"bad"}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil {
		t.Fatal("expected error for non-zero exit_code")
	}
	if res == nil || res.ExitCode != 3 || res.FinalMessage != "boom" {
		t.Fatalf("session result not preserved: %#v", res)
	}
}

func TestCustomAgent_RunLocal_NonZeroExitWithoutJSON(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// The command crashes (non-zero exit) without ever emitting JSON.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo boom-stderr >&2; exit 42`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil || !strings.Contains(err.Error(), "exited 42") {
		t.Fatalf("error = %v, want the real command exit surfaced", err)
	}
	if res.ExitCode != 42 {
		t.Fatalf("res.ExitCode = %d, want 42", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "boom-stderr") {
		t.Fatalf("res.Stderr = %q, want the command stderr preserved", res.Stderr)
	}
}

func TestCustomAgent_RunLocal_UnparseableResult(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", "echo not-json-at-all"},
		},
	})

	_, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("error = %v, want JSON parse error", err)
	}
}

func TestCustomAgent_RunLocal_MissingExitCode(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"final_message":"hi"}'`},
		},
	})

	_, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil || !strings.Contains(err.Error(), "exit_code") {
		t.Fatalf("error = %v, want missing exit_code error", err)
	}
}

func TestCustomAgent_RunLocal_NonZeroProcessExitFails(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// The JSON reports success but the process crashes afterwards.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"ok"}'; exit 7`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil || !strings.Contains(err.Error(), "exited 7") {
		t.Fatalf("error = %v, want non-zero process exit error", err)
	}
	if res == nil {
		t.Fatal("expected session result to be preserved")
		return
	}
	// The real process exit code must surface in the result, not the JSON's 0.
	if res.ExitCode != 7 {
		t.Fatalf("res.ExitCode = %d, want 7 (the process exit code)", res.ExitCode)
	}
}

func TestCustomAgent_RunLocal_NilLocalConfigNoPanic(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// transport: local with no local block (can slip past validation via a
	// --engine override) must error, not panic.
	ag := customLocalAgent(&config.CustomEngineConfig{Transport: "local"})

	_, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil || !strings.Contains(err.Error(), "local.command is required") {
		t.Fatalf("error = %v, want local.command required error", err)
	}
}

func TestCustomAgent_RunLocal_FallbackTranscript(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// The engine returns final_message but no transcript.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"the answer"}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Transcript) != 2 {
		t.Fatalf("transcript = %#v, want input message + assistant reply", res.Transcript)
	}
	if res.Transcript[0].Role != transcript.RoleUser ||
		res.Transcript[1].Role != transcript.RoleAssistant ||
		res.Transcript[1].Content != "the answer" {
		t.Fatalf("unexpected fallback transcript: %#v", res.Transcript)
	}
}

func TestCustomAgent_RunLocal_RejectsPathTraversalInOutputFile(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// A literal "../" escape in output_file would otherwise let the pre-run
	// cleanup remove arbitrary host files; workspacePath must reject it.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command:    "true",
			OutputFile: "../../etc/important",
		},
	})

	_, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil || !strings.Contains(err.Error(), "escapes the runtime workspace") {
		t.Fatalf("error = %v, want path-escape rejection", err)
	}
}

func TestCustomAgent_RunLocal_RejectsTemplateDrivenPathTraversal(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// A template-driven traversal (via a kwarg) must also be confined to the
	// workspace at resolve time.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Kwargs:    map[string]string{"target": "../../etc/important"},
		Local: &config.CustomLocalConfig{
			Command:    "true",
			OutputFile: "${kwargs.target}",
		},
	})

	_, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil || !strings.Contains(err.Error(), "escapes the runtime workspace") {
		t.Fatalf("error = %v, want template-driven path-escape rejection", err)
	}
}

func TestCustomAgent_RunLocal_RejectsAPIKeyInArgs(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := NewCustomAgent(Config{
		Name:   "my-agent",
		APIKey: "sk-super-secret",
		Custom: &config.CustomEngineConfig{
			Transport: "local",
			Local: &config.CustomLocalConfig{
				Command: "sh",
				Args:    []string{"-c", "true", "--api-key", "${api_key}"},
			},
		},
	})

	_, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil || !strings.Contains(err.Error(), "custom.env") {
		t.Fatalf("error = %v, want rejection of API key in command line", err)
	}
}

func TestCustomAgent_RunLocal_PathArtifactPreservesName(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	artifactDir := t.TempDir()
	// The engine writes a file whose basename differs from the declared name.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args: []string{"-c", `mkdir -p outputs && echo body > outputs/gen-xyz.tmp && ` +
				`echo '{"exit_code":0,"final_message":"ok","artifacts":{"files":[{"name":"report.md","path":"outputs/gen-xyz.tmp"}]}}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: artifactDir}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(artifactDir, "report.md")); statErr != nil {
		t.Fatalf("artifact not archived under declared name: %v", statErr)
	}
	if !containsBasename(res.Artifacts.GeneratedFiles, "report.md") {
		t.Fatalf("generated_files = %v, want an entry named report.md", res.Artifacts.GeneratedFiles)
	}
	// The original workspace path must also be registered so the workspace
	// diff collector excludes it.
	if !containsBasename(res.Artifacts.GeneratedFiles, "gen-xyz.tmp") {
		t.Fatalf("generated_files = %v, want the original path kept for diff exclusion", res.Artifacts.GeneratedFiles)
	}
}

// assertCustomFrameworkFileExcluded runs a local custom agent with the given
// shell args and asserts that a framework path is excluded from workspace
// diffs without being exposed to judges as a generated artifact.
func assertCustomFrameworkFileExcluded(t *testing.T, scriptArgs []string, wantBasename string) {
	t.Helper()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local:     &config.CustomLocalConfig{Command: "sh", Args: scriptArgs},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if containsBasename(res.Artifacts.GeneratedFiles, wantBasename) {
		t.Fatalf("generated_files = %v, framework file %s must not be exposed", res.Artifacts.GeneratedFiles, wantBasename)
	}
	if !containsBasename(res.Artifacts.GeneratedFileSources, wantBasename) {
		t.Fatalf("generated_file_sources = %v, want %s registered", res.Artifacts.GeneratedFileSources, wantBasename)
	}
}

func TestCustomAgent_RunLocal_RegistersFrameworkInputFile(t *testing.T) {
	t.Parallel()
	// The framework-written input file must be registered only for workspace
	// diff exclusion because it can contain a resumable session ID.
	assertCustomFrameworkFileExcluded(t,
		[]string{"-c", `echo '{"exit_code":0,"final_message":"ok"}'`},
		"messages.json")
}

func TestCustomAgent_RunLocal_PartialResultOnTimeout(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// The engine prints a valid result, then hangs well past the timeout.
	// The 2s budget keeps the echo reliably captured even on a loaded CI.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		TimeoutSeconds: 2,
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"partial answer"}'; sleep 30`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if res == nil || res.FinalMessage != "partial answer" {
		t.Fatalf("res = %#v, want the partial result preserved", res)
	}
	// An interrupted run must not report exit_code 0 even though the partial
	// JSON did, or the evaluator could treat it as a clean success.
	if res.ExitCode == 0 {
		t.Fatalf("res.ExitCode = 0, want a non-zero code for an interrupted run")
	}
}

func TestCustomAgent_RunLocal_RendersTemplatedKwargs(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// kwargs reference a built-in template variable; it must be rendered
	// before reaching ${kwargs.*}.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		ResponseFormat: "text",
		Kwargs:         map[string]string{"cid": "${case_id}"},
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", "printf %s ${kwargs.cid}"},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{AgentMetadata: &runtime.AgentMetadata{CaseID: "case-42"}}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "case-42" {
		t.Fatalf("final_message = %q, want the rendered case_id (case-42)", res.FinalMessage)
	}
}

func TestCustomAgent_RunLocal_TimeoutEnforced(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		TimeoutSeconds: 1,
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", "sleep 5"},
		},
	})

	start := time.Now()
	_, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	// 1s deadline + NoneRuntime's WaitDelay grace; well under the 5s sleep.
	if elapsed > 4500*time.Millisecond {
		t.Fatalf("run took %s, want the 1s timeout to be enforced", elapsed)
	}
}

func TestCustomAgent_RunLocal_InlineArtifactRegistered(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	artifactDir := t.TempDir()
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"ok","artifacts":{"files":[{"name":"report.md","content":"hello-artifact"}]}}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: artifactDir}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !containsBasename(res.Artifacts.GeneratedFiles, "report.md") {
		t.Fatalf("generated_files = %v, want the inline artifact registered", res.Artifacts.GeneratedFiles)
	}
	data, readErr := os.ReadFile(filepath.Join(artifactDir, "report.md"))
	if readErr != nil || string(data) != "hello-artifact" {
		t.Fatalf("inline artifact = %q (err %v), want hello-artifact", data, readErr)
	}
}

func containsBasename(paths []string, base string) bool {
	for _, p := range paths {
		if filepath.Base(p) == base {
			return true
		}
	}
	return false
}

func TestCustomAgent_RunLocal_DefaultsTurnsFromTranscript(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// Engine returns the documented minimal SessionResult (no turns); the
	// agent must default Turns from the produced transcript.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"ok"}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Turns < 1 {
		t.Fatalf("res.Turns = %d, want it defaulted from the transcript (>=1)", res.Turns)
	}
}

func TestCustomAgent_RunLocal_DerivesTurnsFromTranscriptWithoutTurnField(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// Engine supplies a transcript whose messages omit the `turn` field
	// (matches the design's transcript example). Turns must still be > 0.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"answer","transcript":[{"role":"user","content":"q1"},{"role":"assistant","content":"a1"},{"role":"user","content":"q2"},{"role":"assistant","content":"answer"}]}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Two assistant replies → 2 turns inferred from conversation structure.
	if res.Turns != 2 {
		t.Fatalf("res.Turns = %d, want 2 (one per assistant reply)", res.Turns)
	}
}

func TestCustomAgent_RunLocal_DerivesFinalMessageFromTranscript(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// Engine omits final_message but provides a transcript; the agent must
	// derive final_message from the last assistant reply so judges and
	// reports do not grade or display a blank answer.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"transcript":[{"role":"user","content":"q"},{"role":"assistant","content":"derived-answer"}]}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "derived-answer" {
		t.Fatalf("final_message = %q, want it derived from the transcript", res.FinalMessage)
	}
}

func TestCustomAgent_RunLocal_PreservesResultOnWaitDelay(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// The parent prints a valid SessionResult and exits 0, but a backgrounded
	// child keeps stdout open past NoneRuntime's WaitDelay. classifyExecError
	// now treats a bare exec.ErrWaitDelay as a clean exit 0 (the process
	// itself completed; only the pipe lingered), so the agent surfaces a
	// successful result rather than a hard exec error — otherwise any
	// agent that backgrounds a child would be reported as failed.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `echo '{"exit_code":0,"final_message":"recovered"}'; (sleep 30 &); exit 0`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v (WaitDelay should classify as a clean exit 0)", err)
	}
	if res == nil || res.FinalMessage != "recovered" {
		t.Fatalf("res = %#v, want the result preserved across WaitDelay", res)
	}
}

//nolint:dupl // distinct scenario: input/output path collision, asserted via a different command shape than RelativeOutputFileWithCwd
func TestCustomAgent_RunLocal_InputFileEqualsOutputFile(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// Both paths resolve to the same file. The framework must not delete the
	// SessionInput it just wrote, so the command can still read it before
	// overwriting it with its own SessionResult.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			InputFile:  "io.json",
			OutputFile: "io.json",
			Args: []string{"-c", `set -e
test -s '${input_file}' || { echo "input was deleted" >&2; exit 1; }
echo '{"exit_code":0,"final_message":"same-path-ok"}' > '${output_file}'`},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "same-path-ok" {
		t.Fatalf("final_message = %q, want same-path-ok (input must survive when paths collide)", res.FinalMessage)
	}
}

func TestRenderTemplate(t *testing.T) {
	t.Setenv("RT_TEST_ENV", "env-value")

	vars := map[string]string{
		"workspace":      "/ws",
		"api_key":        "sk-secret",
		"kwargs.profile": "strict",
	}
	tests := []struct {
		in   string
		want string
	}{
		{"${workspace}/run", "/ws/run"},
		{"key=${api_key}", "key=sk-secret"},
		{"profile=${kwargs.profile}", "profile=strict"},
		{"missing kwarg=${kwargs.absent}", "missing kwarg="},
		{"${RT_TEST_ENV}", "env-value"},
		{"${UNSET_VAR:-fallback}", "fallback"},
		{"plain", "plain"},
	}
	for _, tc := range tests {
		got, err := renderTemplate(tc.in, vars)
		if err != nil {
			t.Errorf("renderTemplate(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("renderTemplate(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRenderTemplate_EmptyBuiltinHonorsDefaultAndError(t *testing.T) {
	t.Parallel()
	// Built-in vars present but empty (e.g. unconfigured api_key / model).
	vars := map[string]string{"api_key": "", "model": ""}

	got, err := renderTemplate("model=${model:-gpt-fallback}", vars)
	if err != nil || got != "model=gpt-fallback" {
		t.Fatalf("renderTemplate default = %q (err %v), want model=gpt-fallback", got, err)
	}

	if _, err := renderTemplate("${api_key?api key required}", vars); err == nil ||
		!strings.Contains(err.Error(), "api key required") {
		t.Fatalf("error = %v, want required-form error for empty api_key", err)
	}

	// A plain reference to an empty built-in still resolves to empty.
	if got, err := renderTemplate("[${model}]", vars); err != nil || got != "[]" {
		t.Fatalf("renderTemplate plain = %q (err %v), want []", got, err)
	}
}

func TestRenderTemplate_UnresolvedErrors(t *testing.T) {
	t.Parallel()
	if _, err := renderTemplate("${NOPE}", map[string]string{}); err == nil {
		t.Error("expected error for unresolved variable")
	}
	if _, err := renderTemplate("${NOPE?need it}", map[string]string{}); err == nil ||
		!strings.Contains(err.Error(), "need it") {
		t.Errorf("expected custom error message, got %v", err)
	}
}

func TestDetectAgent_CustomDispatch(t *testing.T) {
	t.Parallel()
	custom := &config.CustomEngineConfig{
		Transport: "local",
		Local:     &config.CustomLocalConfig{Command: "/opt/agent"},
	}
	ag, err := DetectAgent("my-agent", Config{Name: "my-agent", Custom: custom})
	if err != nil {
		t.Fatalf("DetectAgent: %v", err)
	}
	if _, ok := ag.(*CustomAgent); !ok {
		t.Fatalf("agent type = %T, want *CustomAgent", ag)
	}
	if _, ok := ag.(SessionResumer); ok {
		t.Fatalf("batch custom agent type %T unexpectedly implements SessionResumer", ag)
	}
}

func TestDetectAgent_StatefulCustomDispatch(t *testing.T) {
	t.Parallel()
	custom := &config.CustomEngineConfig{
		Transport:        "local",
		ConversationMode: "stateful",
		Local:            &config.CustomLocalConfig{Command: "/opt/agent"},
	}
	ag, err := DetectAgent("my-agent", Config{Name: "my-agent", Custom: custom})
	if err != nil {
		t.Fatalf("DetectAgent: %v", err)
	}
	if _, ok := ag.(SessionResumer); !ok {
		t.Fatalf("stateful custom agent type %T does not implement SessionResumer", ag)
	}
	if _, ok := ag.(*CustomAgent); ok {
		t.Fatalf("stateful custom agent type = %T, want opt-in wrapper", ag)
	}
}

func TestCustomAgent_RunTurnLocal_PropagatesSessionID(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	custom := &config.CustomEngineConfig{
		Transport:        "local",
		ConversationMode: "stateful",
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args:    []string{"-c", `session_id=$(sed -n 's/.*"session_id":"\([^"]*\)".*/\1/p' "$1"); printf '{"exit_code":0,"session_id":"next","final_message":"%s"}' "$session_id"`, "sh", "${input_file}"},
		},
	}
	ag, err := DetectAgent("my-agent", Config{Name: "my-agent", Custom: custom})
	if err != nil {
		t.Fatalf("DetectAgent: %v", err)
	}
	resumer, ok := ag.(SessionResumer)
	if !ok {
		t.Fatalf("agent type %T does not implement SessionResumer", ag)
	}
	result, err := resumer.RunTurn(context.Background(), rt, ExecOptions{}, transcript.Message{Role: transcript.RoleUser, Content: "continue"}, "prior-session")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if result.FinalMessage != "prior-session" || result.SessionID != "next" {
		t.Fatalf("result = %#v, want propagated prior session and returned next session", result)
	}
}

func TestDetectAgent_NonBuiltinWithoutCustom(t *testing.T) {
	t.Parallel()
	_, err := DetectAgent("my-agent", Config{Name: "my-agent"})
	if err == nil || !strings.Contains(err.Error(), "missing engine.custom") {
		t.Fatalf("error = %v, want missing engine.custom", err)
	}
}

func TestDetectAgentWithResolvedConfig_KeepsAutoModelForCustom(t *testing.T) {
	t.Parallel()
	custom := &config.CustomEngineConfig{
		Transport: "local",
		Local:     &config.CustomLocalConfig{Command: "/opt/agent"},
	}
	ag, err := detectMaterializedAgentForTest(credential.ResolvedAgentConfig{
		Engine: "my-agent",
		Model:  modelAuto,
		Custom: custom,
	})
	if err != nil {
		t.Fatalf("DetectAgentWithResolvedConfig: %v", err)
	}
	ca, ok := ag.(*CustomAgent)
	if !ok {
		t.Fatalf("agent type = %T, want *CustomAgent", ag)
	}
	// "auto" must not be stripped for a custom engine.
	if ca.Cfg.ModelName != modelAuto {
		t.Fatalf("ModelName = %q, want auto preserved for custom engine", ca.Cfg.ModelName)
	}
}

func TestValidateArtifactFiles_RejectsOversizedInlineContent(t *testing.T) {
	t.Parallel()
	files := []ArtifactFile{{
		Name:    "huge.bin",
		Content: strings.Repeat("x", maxInlineArtifactBytes+1),
	}}
	err := validateArtifactFiles(files)
	if err == nil || !strings.Contains(err.Error(), "per-file limit") {
		t.Fatalf("error = %v, want per-file size cap rejection", err)
	}
}

func TestValidateArtifactFiles_RejectsOversizedTotalInline(t *testing.T) {
	t.Parallel()
	// Five 50MB files = 250MB > 200MB total cap.
	chunk := strings.Repeat("y", maxInlineArtifactBytes)
	files := make([]ArtifactFile, 5)
	for i := range files {
		files[i] = ArtifactFile{Name: "f.bin", Content: chunk}
	}
	err := validateArtifactFiles(files)
	if err == nil || !strings.Contains(err.Error(), "total inline content size") {
		t.Fatalf("error = %v, want total size cap rejection", err)
	}
}

func TestValidateArtifactFiles_AllowsSmallInlineContent(t *testing.T) {
	t.Parallel()
	files := []ArtifactFile{
		{Name: "a.txt", Content: "hello"},
		{Name: "b.txt", ContentBase64: "aGVsbG8="},
	}
	if err := validateArtifactFiles(files); err != nil {
		t.Fatalf("validateArtifactFiles: %v", err)
	}
}

func TestCustomAgent_MaskAPIKey_InStderr(t *testing.T) {
	t.Parallel()
	a := &CustomAgent{BaseAgent: BaseAgent{Cfg: Config{Name: "x", APIKey: "sk-real-secret-token"}}} //nolint:gosec // fake credential fixture
	got := a.maskAPIKey("auth error: token sk-real-secret-token rejected")
	if strings.Contains(got, "sk-real-secret-token") {
		t.Fatalf("maskAPIKey leaked the key: %q", got)
	}
	if !strings.Contains(got, "***REDACTED***") {
		t.Fatalf("maskAPIKey output missing redaction marker: %q", got)
	}
	if a.maskAPIKey("") != "" {
		t.Fatalf("empty input must stay empty")
	}
	// Empty APIKey is a no-op.
	a2 := &CustomAgent{BaseAgent: BaseAgent{Cfg: Config{Name: "x"}}}
	if got := a2.maskAPIKey("plain text"); got != "plain text" {
		t.Fatalf("no-key mask changed string: %q", got)
	}
}

func TestCustomAgent_RunLocal_CustomTimeoutClampedToCaseTimeout(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// Engine declares 600s but the case only grants 5s. The agent must see
	// the smaller value in ${timeout_seconds} so it doesn't think it has more
	// budget than the outer case context actually allows.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		TimeoutSeconds: 600,
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args: []string{
				"-c",
				`printf '{"exit_code":0,"final_message":"%s"}' '${timeout_seconds}'`,
			},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{TimeoutSec: 5}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalMessage != "5" {
		t.Fatalf("final_message = %q, want %q (case timeout must clamp engine.custom.timeout_seconds)", res.FinalMessage, "5")
	}
}

func TestWorkspacePath_RejectsSymlinkOutsideWorkspace(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	outside := t.TempDir()
	// Plant a symlink inside the workspace pointing outside it.
	link := filepath.Join(ws, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unsupported on this filesystem: %v", err)
	}
	rt := &stubRuntime{workspace: ws}

	if _, err := workspacePath(rt, "escape/out.json"); err == nil {
		t.Fatalf("workspacePath accepted a symlinked path that escapes the workspace")
	}
}

func TestWorkspacePath_AllowsNonExistingLeafUnderWorkspace(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	rt := &stubRuntime{workspace: ws}
	// Output files don't exist before the run; EvalSymlinks must not require
	// the leaf to exist.
	got, err := workspacePath(rt, "outputs/result.json")
	if err != nil {
		t.Fatalf("workspacePath: %v", err)
	}
	// macOS resolves /var to /private/var; compare against the symlink-resolved
	// workspace so the prefix check is meaningful.
	resolvedWS, _ := filepath.EvalSymlinks(ws)
	if !strings.HasPrefix(got, ws) && !strings.HasPrefix(got, resolvedWS) {
		t.Fatalf("workspacePath = %q, want path under %q (or its resolved form %q)", got, ws, resolvedWS)
	}
}

// stubRuntime is a minimal Runtime implementation for workspacePath tests.
type stubRuntime struct {
	runtime.NoneRuntime

	workspace string
}

func (s *stubRuntime) Workspace() string { return s.workspace }

func TestValidateArtifactFiles_RejectsEmptyName(t *testing.T) {
	t.Parallel()
	err := validateArtifactFiles([]ArtifactFile{{Content: "x"}})
	if err == nil || !strings.Contains(err.Error(), "name is required") {
		t.Fatalf("error = %v, want empty name rejected", err)
	}
}

func TestCustomAgent_CollectArtifacts_DropsPathOutsideWorkspace(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local:     &config.CustomLocalConfig{Command: "/opt/agent"},
	})
	// A malicious engine returns /etc/passwd via files[].path and an absolute
	// /tmp path via generated_files. Both must be dropped before the
	// evaluator copies them into the report.
	artifacts := &SessionArtifacts{
		GeneratedFiles: []string{"/etc/passwd"},
		Files: []ArtifactFile{
			{Name: "leak.txt", Path: "/etc/passwd"},
		},
	}
	ag.collectArtifacts(context.Background(), rt, ExecOptions{}, artifacts)
	for _, p := range artifacts.GeneratedFiles {
		if strings.HasPrefix(p, "/etc") || strings.HasPrefix(p, "/tmp") {
			t.Fatalf("collectArtifacts kept escaping path %q", p)
		}
	}
	_ = rt // keep ref used
}

func TestCustomAgent_CollectArtifacts_KeepsWorkspacePath(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local:     &config.CustomLocalConfig{Command: "/opt/agent"},
	})
	// A path inside the workspace must survive the filter. Create the file
	// so EvalSymlinks succeeds.
	in := filepath.Join(rt.Workspace(), "ok.txt")
	if err := os.WriteFile(in, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	artifacts := &SessionArtifacts{
		Files: []ArtifactFile{{Name: "ok.txt", Path: in}},
	}
	ag.collectArtifacts(context.Background(), rt, ExecOptions{}, artifacts)
	if len(artifacts.GeneratedFiles) == 0 {
		t.Fatalf("workspace-local path was dropped: %+v", artifacts)
	}
}

func TestCustomAgent_MaskAPIKey_StripsCustomEnvValues(t *testing.T) {
	t.Parallel()
	// engine.custom.env is the user-declared secret channel. A value
	// echoed back by the agent (e.g. on auth failure) must not survive
	// into SessionResult.Stderr or the rendered report.
	a := &CustomAgent{BaseAgent: BaseAgent{Cfg: Config{
		Name: "x",
		Custom: &config.CustomEngineConfig{
			Env: map[string]string{ //nolint:gosec // fake credential fixture
				"MY_TOKEN": "ghp_realtokenvalue_xxxxxxxxxxxx",
				"SHORT":    "yes", // too short, intentionally not masked to avoid collapsing flags/words
			},
		},
	}}}
	got := a.maskAPIKey("error: token ghp_realtokenvalue_xxxxxxxxxxxx invalid; flag=yes")
	if strings.Contains(got, "ghp_realtokenvalue") {
		t.Fatalf("custom.env value leaked: %q", got)
	}
	if !strings.Contains(got, "***REDACTED***") {
		t.Fatalf("missing redaction marker: %q", got)
	}
	if !strings.Contains(got, "flag=yes") {
		t.Fatalf("short value got masked too aggressively: %q", got)
	}
}

func TestCustomAgent_CollectArtifacts_MixedSafeAndEscaping(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Local:     &config.CustomLocalConfig{Command: "/opt/agent"},
	})
	// Create a real file under the workspace so the safe entry survives.
	safe := filepath.Join(rt.Workspace(), "safe.txt")
	if err := os.WriteFile(safe, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	artifacts := &SessionArtifacts{
		GeneratedFiles: []string{safe, "/etc/passwd"},
		Files: []ArtifactFile{
			{Name: "leak.txt", Path: "/etc/shadow"},
			{Name: "safe.txt", Path: safe},
		},
	}
	ag.collectArtifacts(context.Background(), rt, ExecOptions{}, artifacts)

	// Safe entries must survive; escaping entries must be dropped. Use
	// filepath.Base for the safe-suffix check so the assertion is OS-neutral
	// — on Windows the path separator is `\`, which would otherwise miss a
	// `/safe.txt` suffix match.
	hasSafe := false
	for _, p := range artifacts.GeneratedFiles {
		if strings.HasPrefix(p, "/etc") {
			t.Fatalf("escaping path leaked through: %q", p)
		}
		if filepath.Base(p) == "safe.txt" {
			hasSafe = true
		}
	}
	if !hasSafe {
		t.Fatalf("safe.txt was dropped along with the escaping entries: %+v", artifacts.GeneratedFiles)
	}
}

func TestCustomAgent_MasksFinalMessageAndTranscript(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	const token = "ghp_realtokenvalue_xxxxxxxxxxxx" //nolint:gosec // fake credential fixture
	// Configure custom.env so the token is recognized as a user-declared
	// secret. The agent echoes it in both final_message and the transcript;
	// neither must survive to judges or the report.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport: "local",
		Env:       map[string]string{"MY_TOKEN": token}, //nolint:gosec // fake credential fixture
		Local: &config.CustomLocalConfig{
			Command: "sh",
			Args: []string{
				"-c",
				`cat <<EOF
{"exit_code":0,"final_message":"auth ` + token + ` ok","transcript":[{"role":"user","content":"hi"},{"role":"assistant","content":"token is ` + token + `"}]}
EOF`,
			},
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Contains(res.FinalMessage, token) {
		t.Fatalf("FinalMessage leaked the token: %q", res.FinalMessage)
	}
	for i, m := range res.Transcript {
		if strings.Contains(m.Content, token) {
			t.Fatalf("Transcript[%d].Content leaked the token: %q", i, m.Content)
		}
	}
}

func TestCustomAgent_RunLocal_TimeoutSynthesizesArchivedResult(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// The engine hangs without ever writing its output file — a deadline kill
	// must leave a synthesized session-result archived in the per-case
	// artifact directory, and nothing masquerading as engine output inside
	// the runtime workspace.
	artifactDir := t.TempDir()
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		TimeoutSeconds: 1,
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			Args:       []string{"-c", "sleep 30"},
			OutputFile: "${output_file}",
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: artifactDir}, userMessages())
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if res == nil {
		t.Fatal("expected a synthesized session result")
	}
	if res.ExitCode != 124 {
		t.Fatalf("res.ExitCode = %d, want 124 for a synthesized timeout result", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "synthesized") {
		t.Fatalf("res.Stderr = %q, want it to name the artifact as synthesized", res.Stderr)
	}
	if containsBasename(res.Artifacts.GeneratedFileSources, "session-result.json") {
		t.Fatalf("generated_file_sources = %v, want the synthesized result kept out of workspace diff exclusion", res.Artifacts.GeneratedFileSources)
	}
	if len(res.Artifacts.GeneratedFiles) != 0 {
		t.Fatalf("generated_files = %v, want the synthesized result kept out of the judge-facing artifact list", res.Artifacts.GeneratedFiles)
	}
	// The archival copy must exist in the case artifact directory with
	// parseable content — this is the file per-case inspection reads.
	data, err := os.ReadFile(filepath.Join(artifactDir, "session-result.json"))
	if err != nil {
		t.Fatalf("read archived synthesized result: %v", err)
	}
	var parsed struct {
		ExitCode int    `json:"exit_code"`
		Stderr   string `json:"stderr"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("synthesized output is not valid JSON: %v (%s)", err, data)
	}
	if parsed.ExitCode != 124 || !strings.Contains(parsed.Stderr, "synthesized") {
		t.Fatalf("synthesized payload = {exit:%d, stderr:%q}, want exit 124 and a synthesized marker", parsed.ExitCode, parsed.Stderr)
	}
	// The runtime workspace must stay untouched — no fake engine output.
	tmpName := filepath.Join(t.TempDir(), "workspace-check.json")
	if err := rt.DownloadFile(context.Background(), "outputs/session-result.json", tmpName); err == nil {
		t.Fatal("synthesized result must not be written into the runtime workspace")
	}
}

func TestCustomAgent_RunLocal_TimeoutPreservesUsableStdoutResult(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// The engine prints a valid session result to stdout and then hangs past
	// the deadline without writing its output file — the stdout fallback is
	// usable and must be preserved, not replaced by an empty synthesized
	// payload (base behavior).
	artifactDir := t.TempDir()
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		TimeoutSeconds: 1,
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			Args:       []string{"-c", `printf '%s' '{"engine":"my-agent","exit_code":0,"final_message":"useful partial answer","input_tokens":42}'; sleep 30`},
			OutputFile: "${output_file}",
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: artifactDir}, userMessages())
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if res == nil {
		t.Fatal("expected a recovered session result")
	}
	if res.FinalMessage != "useful partial answer" {
		t.Fatalf("res.FinalMessage = %q, want the stdout answer preserved", res.FinalMessage)
	}
	if res.InputTokens != 42 {
		t.Fatalf("res.InputTokens = %d, want the stdout usage preserved", res.InputTokens)
	}
	if res.Usage == nil || res.Usage.InputTokens == nil || *res.Usage.InputTokens != 42 {
		t.Fatalf("res.Usage = %#v, want preserved input usage", res.Usage)
	}
	if res.Usage.OutputTokens != nil {
		t.Fatalf("unreported output usage must stay unknown, got %v", *res.Usage.OutputTokens)
	}
	if res.ExitCode == 0 {
		t.Fatal("an interrupted run must not be graded a success even with exit_code 0 in the payload")
	}
	if strings.Contains(res.Stderr, "synthesized") {
		t.Fatalf("res.Stderr = %q, want no synthesized marker when stdout carried a usable result", res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(artifactDir, "session-result.json")); err == nil {
		t.Fatal("no synthesized result must be archived when stdout carried a usable result")
	}
}

func TestParsedSessionResult_TokenUsagePresence(t *testing.T) {
	t.Parallel()

	var missing parsedSessionResult
	if err := json.Unmarshal([]byte(`{"exit_code":0}`), &missing); err != nil {
		t.Fatal(err)
	}
	if missing.InputTokens != nil || missing.OutputTokens != nil || missing.CacheReadInputTokens != nil ||
		missing.CacheWriteInputTokens != nil || missing.TotalTokens != nil {
		t.Fatalf("missing token fields must stay unknown: %#v", missing)
	}

	var explicitZero parsedSessionResult
	if err := json.Unmarshal([]byte(`{"exit_code":0,"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_write_input_tokens":0,"total_tokens":0}`), &explicitZero); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]*int{
		"input":       explicitZero.InputTokens,
		"output":      explicitZero.OutputTokens,
		"cache_read":  explicitZero.CacheReadInputTokens,
		"cache_write": explicitZero.CacheWriteInputTokens,
		"total":       explicitZero.TotalTokens,
	} {
		if value == nil || *value != 0 {
			t.Fatalf("%s explicit zero was lost: %v", name, value)
		}
	}
}

func TestCustomAgent_RunLocal_TimeoutGarbageStdoutStillSynthesizes(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// Garbage on stdout is not a usable result: synthesis still applies.
	artifactDir := t.TempDir()
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		TimeoutSeconds: 1,
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			Args:       []string{"-c", "echo not-json-at-all; sleep 30"},
			OutputFile: "${output_file}",
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: artifactDir}, userMessages())
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if res == nil || res.ExitCode != 124 || !strings.Contains(res.Stderr, "synthesized") {
		t.Fatalf("res = %+v, want a synthesized result (exit 124, synthesized marker)", res)
	}
	if _, err := os.Stat(filepath.Join(artifactDir, "session-result.json")); err != nil {
		t.Fatalf("archived synthesized result missing: %v", err)
	}
}

func TestCustomAgent_RunLocal_TimeoutSynthesizesWithoutArtifactDir(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// No output directory configured: nothing can be archived, but the
	// payload itself must still reach the result.
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		TimeoutSeconds: 1,
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			Args:       []string{"-c", "sleep 30"},
			OutputFile: "${output_file}",
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{}, userMessages())
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if res == nil || res.ExitCode != 124 || !strings.Contains(res.Stderr, "synthesized") {
		t.Fatalf("res = %+v, want the synthesized payload even without an artifact dir", res)
	}
	if containsBasename(res.Artifacts.GeneratedFileSources, "session-result.json") {
		t.Fatalf("generated_file_sources = %v, want no synthesized entries", res.Artifacts.GeneratedFileSources)
	}
}

func TestCustomAgent_RunLocal_TimeoutArchiveFailureKeepsPayload(t *testing.T) {
	t.Parallel()
	rt := newCustomTestRuntime(t)
	// ArtifactDir points at a regular file, so the archival write fails —
	// the payload must still be returned and graded.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ag := customLocalAgent(&config.CustomEngineConfig{
		Transport:      "local",
		TimeoutSeconds: 1,
		Local: &config.CustomLocalConfig{
			Command:    "sh",
			Args:       []string{"-c", "sleep 30"},
			OutputFile: "${output_file}",
		},
	})

	res, err := ag.Run(context.Background(), rt, ExecOptions{ArtifactDir: blocker}, userMessages())
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if res == nil || res.ExitCode != 124 || !strings.Contains(res.Stderr, "synthesized") {
		t.Fatalf("res = %+v, want the synthesized payload preserved when archival fails", res)
	}
}
