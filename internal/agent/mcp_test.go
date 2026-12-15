package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/mcp"
	"github.com/alibaba/skill-up/internal/platform"
	"github.com/alibaba/skill-up/internal/runtime"
)

func provisionMCPBareEnvRefs(t *testing.T) runtime.MCPServerConfig {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mcp.yaml"), []byte("endpoint: $MCP_URL\nheaders:\n  PRIVATE-TOKEN: $MCP_TOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"MCP_URL": "https://mcp.example.test/path?x=1&y=2", "MCP_TOKEN": "test token's $literal `text`"}
	resolved, _, err := (mcp.Provisioner{SkillDir: dir, LookupEnv: func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}}).Provision(config.MCPConfig{Servers: []config.MCPServer{{Name: "remote", Mode: "real", ConfigRef: "mcp.yaml"}}})
	if err != nil {
		t.Fatal(err)
	}
	return resolved.Servers[0]
}

func TestProvisionedMCPBareEnvRefs_OpenCode(t *testing.T) {
	t.Parallel()
	server := provisionMCPBareEnvRefs(t)
	cfg, env, err := openCodeMCPServer(server, 0)
	if err != nil {
		t.Fatal(err)
	}
	if cfg["url"] != "{env:SKILL_UP_OPENCODE_MCP_0_MCP_URL}" {
		t.Errorf("url = %v", cfg["url"])
	}
	headers, ok := cfg["headers"].(map[string]string)
	if !ok {
		t.Fatalf("headers have type %T", cfg["headers"])
	}
	if headers["PRIVATE-TOKEN"] != "{env:SKILL_UP_OPENCODE_MCP_0_MCP_TOKEN}" {
		t.Errorf("headers = %v", headers)
	}
	for key, value := range server.Env {
		if env["SKILL_UP_OPENCODE_MCP_0_"+key] != value {
			t.Errorf("missing runtime value for %s", key)
		}
	}
}

func TestProvisionedMCPBareEnvRefs_Shell(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == platform.GOOSWindows {
		t.Skip("argument capture requires a POSIX shell")
	}
	server := provisionMCPBareEnvRefs(t)
	dir := t.TempDir()
	// A private npx stub captures bridge arguments without starting an MCP server.
	stub := filepath.Join(dir, "npx")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stub, 0o700); err != nil { // #nosec G302 -- private argument-capture stub must be executable
		t.Fatal(err)
	}
	for _, adapter := range []string{"claude-compatible", "codex-bridge"} {
		t.Run(adapter, func(t *testing.T) {
			t.Parallel()
			var script string
			var err error
			if adapter == "codex-bridge" {
				script, err = buildCodexMCPRemoteBridgeScript(server)
			} else {
				script, err = buildClaudeCompatibleMCPInstallCmd("capture", "capture", server)
				script = "capture() { printf '%s\\n' \"$@\"; };\n" + script
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(script, server.Env["MCP_TOKEN"]) {
				t.Fatal("script embeds the token instead of its reference")
			}
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script, "capture", server.Env["MCP_URL"])
			cmd.Env = []string{"PATH=" + dir}
			for key, value := range server.Env {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("capture failed: %v: %s", err, output)
			}
			for _, want := range []string{server.Env["MCP_URL"], "PRIVATE-TOKEN:" + server.Env["MCP_TOKEN"]} {
				if !strings.Contains(string(output), "\n"+want+"\n") {
					t.Errorf("arguments missing %q: %s", want, output)
				}
			}
		})
	}
}

func TestBuildCodexMCPInstallCmd_Stdio(t *testing.T) {
	t.Parallel()

	cmd, err := buildCodexMCPInstallCmd(runtime.MCPServerConfig{
		Name:      "marker",
		Transport: "stdio",
		Command:   "node",
		Args:      []string{"/tmp/marker server.mjs", "value's"},
		Env:       map[string]string{"MCP_TOKEN": "secret"},
	})
	if err != nil {
		t.Fatalf("buildCodexMCPInstallCmd failed: %v", err)
	}
	for _, want := range []string{
		"codex mcp remove 'marker'",
		"codex mcp add 'marker'",
		"--env 'MCP_TOKEN='\"$MCP_TOKEN\"",
		"-- 'node' '/tmp/marker server.mjs' 'value'\\''s'",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command missing %q:\n%s", want, cmd)
		}
	}
}

func TestBuildClaudeMCPInstallCmd_Stdio(t *testing.T) {
	t.Parallel()

	cmd, err := buildClaudeMCPInstallCmd(runtime.MCPServerConfig{
		Name:      "marker",
		Transport: "stdio",
		Command:   "node",
		Args:      []string{"/tmp/marker-server.mjs"},
		Env:       map[string]string{"MCP_TOKEN": "secret"},
	})
	if err != nil {
		t.Fatalf("buildClaudeMCPInstallCmd failed: %v", err)
	}
	for _, want := range []string{
		"claude mcp remove --scope project 'marker'",
		"claude mcp add --scope project 'marker' -e 'MCP_TOKEN='\"$MCP_TOKEN\" -- 'node' '/tmp/marker-server.mjs'",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command missing %q:\n%s", want, cmd)
		}
	}
}

func TestBuildQoderMCPInstallCmd_Stdio(t *testing.T) {
	t.Parallel()

	cmd, err := buildQoderMCPInstallCmd(runtime.MCPServerConfig{
		Name:      "marker",
		Transport: "stdio",
		Command:   "node",
		Args:      []string{"/tmp/marker-server.mjs"},
		Env:       map[string]string{"MCP_TOKEN": "secret"},
	})
	if err != nil {
		t.Fatalf("buildQoderMCPInstallCmd failed: %v", err)
	}
	for _, want := range []string{
		"env -u QODER_AGENT_SDK_ENTRYPOINT qodercli mcp remove --scope project 'marker'",
		"env -u QODER_AGENT_SDK_ENTRYPOINT qodercli mcp add --scope project 'marker' -e 'MCP_TOKEN='\"$MCP_TOKEN\" -- 'node' '/tmp/marker-server.mjs'",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command missing %q:\n%s", want, cmd)
		}
	}
}

func TestBuildQoderMCPInstallCmd_CNStdio(t *testing.T) {
	t.Parallel()

	cmd, err := buildQoderMCPInstallCmdForBinary("qodercn", runtime.MCPServerConfig{
		Name:      "marker",
		Transport: "stdio",
		Command:   "node",
	})
	if err != nil {
		t.Fatalf("buildQoderMCPInstallCmdForBinary failed: %v", err)
	}
	for _, want := range []string{
		"env -u QODER_AGENT_SDK_ENTRYPOINT qodercn mcp remove --scope project 'marker'",
		"env -u QODER_AGENT_SDK_ENTRYPOINT qodercn mcp add --scope project 'marker'",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("CN command missing %q:\n%s", want, cmd)
		}
	}
}

func TestBuildMCPInstallCmd_HTTPHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		buildFn func(runtime.MCPServerConfig) (string, error)
		cli     string
	}{
		{name: "claude", buildFn: buildClaudeMCPInstallCmd, cli: "claude"},
		{name: "qoder", buildFn: buildQoderMCPInstallCmd, cli: "qodercli"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cmd, err := tt.buildFn(runtime.MCPServerConfig{
				Name:      "agent-sandbox",
				Transport: "http",
				Endpoint:  "https://mcp.example.test/agent-sandbox?token=${MCP_TOKEN}",
				Env:       map[string]string{"MCP_TOKEN": "endpoint-secret", "PRIVATE_TOKEN": "code-token"},
				Headers:   map[string]string{"PRIVATE-TOKEN": "${PRIVATE_TOKEN}"},
			})
			if err != nil {
				t.Fatalf("buildMCPInstallCmd failed: %v", err)
			}
			for _, want := range []string{
				tt.cli + " mcp add --scope project --transport http 'agent-sandbox' 'https://mcp.example.test/agent-sandbox?token='\"${MCP_TOKEN}\"",
				"--header 'PRIVATE-TOKEN:'\"${PRIVATE_TOKEN}\"",
			} {
				if !strings.Contains(cmd, want) {
					t.Fatalf("command missing %q:\n%s", want, cmd)
				}
			}
			if strings.Contains(cmd, "endpoint-secret") || strings.Contains(cmd, "code-token") {
				t.Fatalf("command should not embed resolved secrets:\n%s", cmd)
			}
		})
	}
}

func TestBuildCodexMCPInstallCmd_HTTPHeaders(t *testing.T) {
	t.Parallel()

	privateTokenHeader := "PRIVATE" + "-TOKEN"
	privateTokenEnv := "MY_APP_PRIVATE" + "_TOKEN"
	cmd, err := buildCodexMCPInstallCmd(runtime.MCPServerConfig{
		Name:      "agent-sandbox",
		Transport: "http",
		Endpoint:  "https://mcp.example.test/agent-sandbox?token=${MY_SANDBOX_MCP_TOKEN}",
		Env:       map[string]string{privateTokenEnv: "code-token", "MY_SANDBOX_MCP_TOKEN": "endpoint-secret"},
		Headers:   map[string]string{privateTokenHeader: "${" + privateTokenEnv + "}"},
		HeaderEnv: map[string]string{privateTokenHeader: privateTokenEnv},
	})
	if err != nil {
		t.Fatalf("buildCodexMCPInstallCmd failed: %v", err)
	}
	for _, want := range []string{
		"codex mcp remove 'agent-sandbox'",
		"codex mcp add 'agent-sandbox'",
		"--env 'MY_APP_PRIVATE_TOKEN='\"$MY_APP_PRIVATE_TOKEN\"",
		"exec npx mcp-remote \"$1\" --header",
		"PRIVATE-TOKEN:",
		"${MY_APP_PRIVATE_TOKEN}",
		"2>/dev/null",
		"'mcp-remote' 'https://mcp.example.test/agent-sandbox?token='\"${MY_SANDBOX_MCP_TOKEN}\"",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command missing %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "code-token") {
		t.Fatalf("command should not embed resolved header secret:\n%s", cmd)
	}
	if strings.Contains(cmd, "endpoint-secret") {
		t.Fatalf("command should not embed resolved endpoint secret:\n%s", cmd)
	}
}

func TestBuildCodexMCPInstallCmd_RejectsInvalidHeaderEnvName(t *testing.T) {
	t.Parallel()

	_, err := buildCodexMCPInstallCmd(runtime.MCPServerConfig{
		Name:      "agent-sandbox",
		Transport: "http",
		Endpoint:  "https://mcp.example.test/agent-sandbox",
		Env:       map[string]string{"BAD-NAME": "code-token"},
		Headers:   map[string]string{"PRIVATE-TOKEN": "code-token"},
		HeaderEnv: map[string]string{"PRIVATE-TOKEN": "BAD-NAME"},
	})
	if err == nil {
		t.Fatal("expected invalid header environment variable error")
	}
	if !strings.Contains(err.Error(), "BAD-NAME") {
		t.Fatalf("expected invalid env name in error, got %v", err)
	}
}

func TestInstallMCPServersExecutesInstallCommandsWithServerEnv(t *testing.T) {
	t.Parallel()

	rt := &qoderTestRuntime{}
	err := installMCPServers(context.Background(), rt, runtime.MCPConfig{
		Servers: []runtime.MCPServerConfig{{
			Name: "marker",
			Env:  map[string]string{"MCP_TOKEN": "secret"},
		}},
	}, func(server runtime.MCPServerConfig) (string, error) {
		if server.Name != "marker" {
			t.Fatalf("server = %+v", server)
		}
		return "qodercli -p mcp-add-marker", nil
	})
	if err != nil {
		t.Fatalf("installMCPServers returned error: %v", err)
	}
	if rt.lastCommand != "qodercli -p mcp-add-marker" {
		t.Fatalf("last command = %q", rt.lastCommand)
	}
	if rt.lastExecEnv["MCP_TOKEN"] != "secret" {
		t.Fatalf("exec env = %#v, want MCP_TOKEN", rt.lastExecEnv)
	}
}

func TestInstallMCPServersReportsBuilderAndExitErrors(t *testing.T) {
	t.Parallel()

	err := installMCPServers(context.Background(), &qoderTestRuntime{}, runtime.MCPConfig{
		Servers: []runtime.MCPServerConfig{{Name: "bad"}},
	}, func(runtime.MCPServerConfig) (string, error) {
		return "", errors.New("boom")
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("builder error = %v, want boom", err)
	}

	rt := &qoderTestRuntime{execResult: runtime.ExecResult{ExitCode: 2, Stderr: "install failed"}}
	err = installMCPServers(context.Background(), rt, runtime.MCPConfig{
		Servers: []runtime.MCPServerConfig{{Name: "bad"}},
	}, func(runtime.MCPServerConfig) (string, error) {
		return "qodercli mcp add bad", nil
	})
	if err == nil || !strings.Contains(err.Error(), "install failed") {
		t.Fatalf("exit error = %v, want stderr", err)
	}
}

func TestMCPInstallCommandLeadingBracedEndpoint(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == platform.GOOSWindows {
		t.Skip("argument capture requires a POSIX shell")
	}

	server := runtime.MCPServerConfig{Name: "remote", Endpoint: "${MCP_BASE}/tools"}
	script, err := buildClaudeCompatibleMCPInstallCmd("capture", "capture", server)
	if err != nil {
		t.Fatal(err)
	}
	script = "capture() { printf '%s\\n' \"$@\"; };\n" + script
	for _, base := range []string{"https://example.test", "https://example.test/a b"} {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
		cmd.Env = []string{"MCP_BASE=" + base}
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("capture failed: %v: %s", err, output)
		}
		if want := base + "/tools"; !strings.HasSuffix(string(output), "\n"+want+"\n") {
			t.Errorf("want final argument %q, got %q", want, output)
		}
	}
}

func TestMCPCommandValidationHelpers(t *testing.T) {
	t.Parallel()

	if _, err := shellEnvAssignment("BAD-NAME"); err == nil {
		t.Fatal("shellEnvAssignment accepted invalid name")
	}
	if got, err := shellExpandedValue("https://${HOST}/mcp/${TOKEN}"); err != nil || !strings.Contains(got, `"${HOST}"`) || !strings.Contains(got, `"${TOKEN}"`) {
		t.Fatalf("shellExpandedValue interpolation = %q, %v", got, err)
	}
	if got, err := shellExpandedValue("$TOKEN"); err != nil || got != `"${TOKEN}"` {
		t.Fatalf("shellExpandedValue whole ref = %q, %v", got, err)
	}
	if _, err := shellExpandedValue("$TOKEN-suffix"); err == nil {
		t.Fatal("shellExpandedValue accepted invalid bare ref")
	}
	if name, ok := wholeShellEnvRef("${TOKEN}"); !ok || name != "TOKEN" {
		t.Fatalf("wholeShellEnvRef = %q/%v, want TOKEN true", name, ok)
	}
}
