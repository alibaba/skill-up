package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/internal/config"
)

const nodeCommand = "node"

func TestProvisioner_WholeEnvRefs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, ref, endpoint, endpointVar string
	}{
		{"bare config", "$%s", "", "MCP_URL"},
		{"braced config", "${%s}", "", "MCP_URL"},
		{"bare inline", "$%s", "$OVERRIDE_URL", "OVERRIDE_URL"},
		{"braced inline", "${%s}", "${OVERRIDE_URL}", "OVERRIDE_URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			skillDir := t.TempDir()
			content := fmt.Sprintf("endpoint: %s\nheaders:\n  PRIVATE-TOKEN: %s\n", fmt.Sprintf(tc.ref, "MCP_URL"), fmt.Sprintf(tc.ref, "MCP_TOKEN"))
			if err := os.WriteFile(filepath.Join(skillDir, "mcp.yaml"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			server := config.MCPServer{Name: "remote", Mode: "real", ConfigRef: "mcp.yaml", Endpoint: tc.endpoint}
			values := map[string]string{"MCP_URL": "https://mcp.example.test", "OVERRIDE_URL": "https://override.example.test", "MCP_TOKEN": "test-token"}
			resolved, env, err := (Provisioner{SkillDir: skillDir, LookupEnv: func(name string) (string, bool) {
				value, ok := values[name]
				return value, ok
			}}).Provision(config.MCPConfig{Servers: []config.MCPServer{server}})
			if err != nil {
				t.Fatal(err)
			}
			got := resolved.Servers[0]
			if got.Endpoint != "${"+tc.endpointVar+"}" || got.Headers["PRIVATE-TOKEN"] != "${MCP_TOKEN}" {
				t.Errorf("references = %q, %q; want braced references", got.Endpoint, got.Headers["PRIVATE-TOKEN"])
			}
			if got.HeaderEnv["PRIVATE-TOKEN"] != "MCP_TOKEN" {
				t.Errorf("HeaderEnv = %#v", got.HeaderEnv)
			}
			for _, key := range []string{tc.endpointVar, "MCP_TOKEN"} {
				if got.Env[key] != values[key] || env[key] != values[key] {
					t.Errorf("environment value for %s was not propagated", key)
				}
			}
		})
	}
}

func TestProvisioner_RealServerFromConfigRefResolvesAuthEnv(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	configPath := filepath.Join(skillDir, "evals", "fixtures", "mcp", "github.yaml")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	content := `endpoint: https://mcp.example.test/github
required_env:
  - GITHUB_TOKEN
env:
  EXTRA_TOKEN: ${EXTRA_TOKEN}
headers:
  Authorization: Bearer ${GITHUB_TOKEN}
`
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	provisioner := Provisioner{
		SkillDir: skillDir,
		LookupEnv: func(name string) (string, bool) {
			values := map[string]string{
				"GITHUB_TOKEN": "ghp-test",
				"EXTRA_TOKEN":  "extra-test",
			}
			value, ok := values[name]
			return value, ok
		},
	}
	resolved, env, err := provisioner.Provision(config.MCPConfig{
		Servers: []config.MCPServer{{
			Name:      "github",
			Mode:      "real",
			ConfigRef: "evals/fixtures/mcp/github.yaml",
		}},
	})
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	if len(resolved.Servers) != 1 {
		t.Fatalf("servers len = %d, want 1", len(resolved.Servers))
	}
	server := resolved.Servers[0]
	if server.Endpoint != "https://mcp.example.test/github" {
		t.Fatalf("Endpoint = %q", server.Endpoint)
	}
	if server.Transport != "http" {
		t.Fatalf("Transport = %q, want http", server.Transport)
	}
	if server.ConfigRef != configPath {
		t.Fatalf("ConfigRef = %q, want %q", server.ConfigRef, configPath)
	}
	if server.Env["GITHUB_TOKEN"] != "ghp-test" || server.Env["EXTRA_TOKEN"] != "extra-test" {
		t.Fatalf("server env = %#v", server.Env)
	}
	if env["GITHUB_TOKEN"] != "ghp-test" || env["EXTRA_TOKEN"] != "extra-test" {
		t.Fatalf("run env = %#v", env)
	}
	if server.Headers["Authorization"] != "Bearer ${GITHUB_TOKEN}" {
		t.Fatalf("headers = %#v", server.Headers)
	}
	if len(server.HeaderEnv) != 0 {
		t.Fatalf("HeaderEnv = %#v, want empty for interpolated header", server.HeaderEnv)
	}
}

func TestProvisioner_RealServerResolvesEndpointEnvRefs(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	configPath := filepath.Join(skillDir, "mcp.yaml")
	content := `transport: http
endpoint: https://mcp.example.com/sandbox/mcp?token=${SANDBOX_MCP_TOKEN}
headers:
  PRIVATE-TOKEN: ${CODE_PRIVATE_TOKEN}
`
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	resolved, env, err := (Provisioner{
		SkillDir: skillDir,
		LookupEnv: func(name string) (string, bool) {
			values := map[string]string{
				"SANDBOX_MCP_TOKEN":  "sandbox-token",
				"CODE_PRIVATE_TOKEN": "code-token",
			}
			value, ok := values[name]
			return value, ok
		},
	}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{Name: "agent-sandbox", Mode: "real", ConfigRef: "mcp.yaml"}},
	})
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	server := resolved.Servers[0]
	if server.Endpoint != "https://mcp.example.com/sandbox/mcp?token=${SANDBOX_MCP_TOKEN}" {
		t.Fatalf("Endpoint = %q", server.Endpoint)
	}
	if server.Headers["PRIVATE-TOKEN"] != "${CODE_PRIVATE_TOKEN}" {
		t.Fatalf("Headers = %#v", server.Headers)
	}
	if server.Env["SANDBOX_MCP_TOKEN"] != "sandbox-token" || env["SANDBOX_MCP_TOKEN"] != "sandbox-token" {
		t.Fatalf("endpoint env not propagated: server=%#v run=%#v", server.Env, env)
	}
	if server.Env["CODE_PRIVATE_TOKEN"] != "code-token" || env["CODE_PRIVATE_TOKEN"] != "code-token" {
		t.Fatalf("header env not propagated: server=%#v run=%#v", server.Env, env)
	}
	if server.HeaderEnv["PRIVATE-TOKEN"] != "CODE_PRIVATE_TOKEN" {
		t.Fatalf("HeaderEnv = %#v", server.HeaderEnv)
	}
}

func TestProvisioner_LeadingBracedEndpoint(t *testing.T) {
	t.Parallel()

	const endpoint = "${MCP_BASE}/tools"
	p := Provisioner{LookupEnv: func(name string) (string, bool) {
		return "https://example.test", name == "MCP_BASE"
	}}
	cfg := config.MCPConfig{Servers: []config.MCPServer{{Name: "remote", Mode: "real", Endpoint: endpoint}}}
	resolved, _, err := p.Provision(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server := resolved.Servers[0]
	if server.Endpoint != endpoint || server.Env["MCP_BASE"] != "https://example.test" {
		t.Fatalf("endpoint = %q, env = %v", server.Endpoint, server.Env)
	}
	for _, invalid := range []string{"${BAD-NAME}/tools", "${MCP_BASE/${MCP_BASE}", "${MCP_BASE}/${BAD-NAME}"} {
		cfg.Servers[0].Endpoint = invalid
		if _, _, err := p.Provision(cfg); err == nil || !strings.Contains(err.Error(), "invalid environment variable reference") {
			t.Errorf("endpoint %q: got %v, want invalid reference error", invalid, err)
		}
	}
}

func TestProvisioner_RejectsInvalidBareEnvRef(t *testing.T) {
	t.Parallel()

	_, _, err := (Provisioner{
		LookupEnv: func(name string) (string, bool) {
			return "value", true
		},
	}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{
			Name:     "agent-sandbox",
			Mode:     "real",
			Endpoint: "$FOO-BAR",
		}},
	})
	if err == nil {
		t.Fatal("expected invalid endpoint error")
	}
	if strings.Contains(err.Error(), "referenced environment variable FOO-BAR is not set") {
		t.Fatalf("invalid env ref was treated as a valid whole env ref: %v", err)
	}
}

func TestProvisioner_RealStdioServerFromConfig(t *testing.T) {
	t.Parallel()

	resolved, env, err := (Provisioner{}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{
			Name:      "marker",
			Mode:      "real",
			Transport: "stdio",
			Command:   "node",
			Args:      []string{"marker-server.mjs", "secret-marker"},
		}},
	})
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	if len(env) != 0 {
		t.Fatalf("run env = %#v, want empty", env)
	}
	server := resolved.Servers[0]
	if server.Transport != transportStdio {
		t.Fatalf("Transport = %q, want stdio", server.Transport)
	}
	if server.Command != nodeCommand {
		t.Fatalf("Command = %q, want node", server.Command)
	}
	if strings.Join(server.Args, "|") != "marker-server.mjs|secret-marker" {
		t.Fatalf("Args = %#v", server.Args)
	}
}

func TestProvisioner_RealStdioServerFromConfigRef(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	configPath := filepath.Join(skillDir, "mcp.yaml")
	if err := os.WriteFile(configPath, []byte("transport: stdio\ncommand: node\nargs: [server.mjs]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	resolved, _, err := (Provisioner{SkillDir: skillDir}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{Name: "marker", Mode: "real", ConfigRef: "mcp.yaml"}},
	})
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	server := resolved.Servers[0]
	if server.Transport != transportStdio || server.Command != nodeCommand || strings.Join(server.Args, "|") != "server.mjs" {
		t.Fatalf("server = %#v", server)
	}
}

func TestProvisioner_RealServerRequiresNonInteractiveAuth(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	configPath := filepath.Join(skillDir, "mcp.yaml")
	if err := os.WriteFile(configPath, []byte("endpoint: https://mcp.example.test\nrequired_env: [MCP_TOKEN]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err := (Provisioner{
		SkillDir:  skillDir,
		LookupEnv: func(string) (string, bool) { return "", false },
	}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{Name: "secure", Mode: "real", ConfigRef: "mcp.yaml"}},
	})
	if err == nil || !strings.Contains(err.Error(), "MCP_TOKEN") {
		t.Fatalf("expected missing MCP_TOKEN error, got %v", err)
	}
}

func TestProvisioner_MockedFilesystemUsesGeneratedStdioServer(t *testing.T) {
	t.Parallel()

	resolved, env, err := (Provisioner{}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{Name: "filesystem", Mode: "mocked"}},
	})
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	if len(env) != 0 {
		t.Fatalf("run env = %#v, want empty", env)
	}
	server := resolved.Servers[0]
	if server.Mode != modeMocked || server.Transport != transportStdio || server.Command != nodeCommand {
		t.Fatalf("server = %#v", server)
	}
	if len(server.Args) != 2 || server.Args[0] != "-e" {
		t.Fatalf("Args = %#v", server.Args)
	}
	if !strings.Contains(server.Args[1], "list_directory") || !strings.Contains(server.Args[1], "write_file") {
		t.Fatalf("mock script does not expose filesystem tools")
	}
}

func TestProvisioner_MockedServerFromConfigRefUsesToolResponses(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	configPath := filepath.Join(skillDir, "mcp.yaml")
	content := `tool_responses:
  create_publish_plan_simple:
    default:
      id: "plan-{{params.name | default: 'demo'}}"
      status: created
`
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	resolved, env, err := (Provisioner{SkillDir: skillDir}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{Name: "project-mgmt", Mode: "mocked", ConfigRef: "mcp.yaml"}},
	})
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}
	if len(env) != 0 {
		t.Fatalf("run env = %#v, want empty", env)
	}
	server := resolved.Servers[0]
	if server.ConfigRef != configPath {
		t.Fatalf("ConfigRef = %q, want %q", server.ConfigRef, configPath)
	}
	if server.Transport != transportStdio || server.Command != nodeCommand {
		t.Fatalf("server = %#v", server)
	}
	if len(server.Args) != 2 || !strings.Contains(server.Args[1], "create_publish_plan_simple") {
		t.Fatalf("mock script missing fixture tool: %#v", server.Args)
	}
}

func TestProvisioner_SameNameMockedServersDifferentFixtures(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	openPath := filepath.Join(skillDir, "project-open.yaml")
	closedPath := filepath.Join(skillDir, "project-closed.yaml")
	if err := os.WriteFile(openPath, []byte("tool_responses:\n  get_project:\n    default:\n      status: OPEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(closedPath, []byte("tool_responses:\n  get_project:\n    default:\n      status: CLOSED\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	provisioner := Provisioner{SkillDir: skillDir}
	openCfg, _, err := provisioner.Provision(config.MCPConfig{
		Servers: []config.MCPServer{{Name: "project-mgmt", Mode: "mocked", ConfigRef: "project-open.yaml"}},
	})
	if err != nil {
		t.Fatalf("Provision(open) failed: %v", err)
	}
	closedCfg, _, err := provisioner.Provision(config.MCPConfig{
		Servers: []config.MCPServer{{Name: "project-mgmt", Mode: "mocked", ConfigRef: "project-closed.yaml"}},
	})
	if err != nil {
		t.Fatalf("Provision(closed) failed: %v", err)
	}

	openScript := openCfg.Servers[0].Args[1]
	closedScript := closedCfg.Servers[0].Args[1]

	// Case-level config_ref resolves relative to SkillDir.
	if openCfg.Servers[0].ConfigRef != openPath {
		t.Errorf("open ConfigRef = %q, want %q", openCfg.Servers[0].ConfigRef, openPath)
	}
	// The same server name must yield distinct embedded fixture JSON.
	if openScript == closedScript {
		t.Fatal("expected different generated scripts for different fixtures")
	}
	if !strings.Contains(openScript, "OPEN") || !strings.Contains(closedScript, "CLOSED") {
		t.Errorf("scripts do not embed their respective fixture status values")
	}
}

func TestProvisioner_MockedServerRejectsInvalidToolMetadata(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		tool string
		want string
	}{
		{
			name: "unknown field",
			tool: "    description: Look up a project.\n    inputSchema:\n      type: object\n    response: {status: OPEN}\n",
			want: `has unknown field "inputSchema"; supported fields are description, input_schema, response and is_error`,
		},
		{
			name: "scalar input schema",
			tool: "    input_schema: object\n    response: {status: OPEN}\n",
			want: "input_schema must be a mapping with type: object",
		},
		{
			name: "missing response",
			tool: "    description: Look up a project.\n",
			want: "has no response; set response (null is allowed)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			skillDir := t.TempDir()
			content := "tools:\n  get_project:\n" + tt.tool
			if err := os.WriteFile(filepath.Join(skillDir, "mcp.yaml"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}

			_, _, err := (Provisioner{SkillDir: skillDir}).Provision(config.MCPConfig{
				Servers: []config.MCPServer{{Name: "project-mgmt", Mode: "mocked", ConfigRef: "mcp.yaml"}},
			})
			want := `mcp server "project-mgmt" mock fixture tool "get_project" ` + tt.want
			if err == nil || err.Error() != want {
				t.Fatalf("Provision error = %v, want %q", err, want)
			}
		})
	}
}

func TestProvisionerValidationAndTransportErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		server  config.MCPServer
		wantErr string
	}{
		{
			name:    "missing mode",
			server:  config.MCPServer{Name: "missing"},
			wantErr: "mode is required",
		},
		{
			name:    "unknown mode",
			server:  config.MCPServer{Name: "bad", Mode: "proxy"},
			wantErr: "mode must be one of",
		},
		{
			name:    "http missing endpoint",
			server:  config.MCPServer{Name: "http", Mode: "real", Transport: "http"},
			wantErr: "requires endpoint",
		},
		{
			name:    "stdio missing command",
			server:  config.MCPServer{Name: "stdio", Mode: "real", Transport: "stdio"},
			wantErr: "requires command",
		},
		{
			name:    "unknown transport",
			server:  config.MCPServer{Name: "bad-transport", Mode: "real", Transport: "sse", Endpoint: "https://example.test"},
			wantErr: "transport must be one of",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := (Provisioner{}).Provision(config.MCPConfig{Servers: []config.MCPServer{tt.server}})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Provision error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateRealServersMatchesProvision(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	files := map[string]string{
		"http.yaml":  "endpoint: ${MCP_URL}\nrequired_env: [MCP_TOKEN]\n",
		"stdio.yaml": "transport: stdio\ncommand: node\n",
		"empty.yaml": "headers: {}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(skillDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setEnv := func(string) (string, bool) { return "https://mcp.example.test", true }

	for _, tc := range []struct {
		name   string
		server config.MCPServer
		valid  bool
	}{
		{"misspelled transport", config.MCPServer{Transport: "htpp", Endpoint: "https://x.test"}, false},
		{"uppercase transport", config.MCPServer{Transport: "HTTP", Endpoint: "https://x.test"}, false},
		{"no endpoint or command", config.MCPServer{}, false},
		{"http with only a command", config.MCPServer{Transport: "http", Command: nodeCommand}, false},
		{"stdio with only an endpoint", config.MCPServer{Transport: "stdio", Endpoint: "https://x.test"}, false},
		{"blank endpoint", config.MCPServer{Endpoint: "  "}, false},
		{"inferred http", config.MCPServer{Endpoint: "https://x.test"}, true},
		{"inferred stdio", config.MCPServer{Command: nodeCommand}, true},
		{"padded transport", config.MCPServer{Transport: " http ", Endpoint: "https://x.test"}, true},
		{"streamable-http alias", config.MCPServer{Transport: "streamable-http", Endpoint: "https://x.test"}, true},
		{"streamable_http alias", config.MCPServer{Transport: "streamable_http", Endpoint: "https://x.test"}, true},
		{"endpoint from environment", config.MCPServer{Endpoint: "${MCP_URL}"}, true},
		{"endpoint from config_ref", config.MCPServer{ConfigRef: "http.yaml"}, true},
		{"command from config_ref", config.MCPServer{Transport: "stdio", ConfigRef: "stdio.yaml"}, true},
		{"config_ref with misspelled transport", config.MCPServer{Transport: "htpp", ConfigRef: "stdio.yaml"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := tc.server
			server.Name, server.Mode = "remote", "real"
			cfg := config.MCPConfig{Servers: []config.MCPServer{server}}

			validateErr := ValidateRealServers(cfg)
			_, _, provisionErr := (Provisioner{SkillDir: skillDir, LookupEnv: setEnv}).Provision(cfg)
			if (validateErr == nil) != tc.valid || (provisionErr == nil) != tc.valid {
				t.Fatalf("ValidateRealServers = %v, Provision = %v; want valid = %t", validateErr, provisionErr, tc.valid)
			}
			if validateErr != nil && validateErr.Error() != provisionErr.Error() {
				t.Fatalf("ValidateRealServers = %q, want the Provision error %q", validateErr, provisionErr)
			}
		})
	}

	t.Run("values a config_ref must supply are left to run time", func(t *testing.T) {
		t.Parallel()
		for _, ref := range []string{"empty.yaml", "missing.yaml"} {
			cfg := config.MCPConfig{Servers: []config.MCPServer{{Name: "remote", Mode: "real", ConfigRef: ref}}}
			if err := ValidateRealServers(cfg); err != nil {
				t.Fatalf("ValidateRealServers(%s) = %v, want nil", ref, err)
			}
		}
	})
}

func TestProvisionerServerOverridesConfigRefFields(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	configPath := filepath.Join(skillDir, "mcp.yaml")
	if err := os.WriteFile(configPath, []byte("transport: stdio\ncommand: node\nargs: [from-file]\nendpoint: https://file.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	resolved, _, err := (Provisioner{SkillDir: skillDir}).Provision(config.MCPConfig{
		Servers: []config.MCPServer{{
			Name:      "override",
			Mode:      "real",
			ConfigRef: "mcp.yaml",
			Transport: "streamable-http",
			Endpoint:  "https://server.example.test",
			Command:   "ignored-because-http",
			Args:      []string{"from-server"},
		}},
	})
	if err != nil {
		t.Fatalf("Provision returned error: %v", err)
	}
	server := resolved.Servers[0]
	if server.Transport != transportHTTP {
		t.Fatalf("Transport = %q, want http", server.Transport)
	}
	if server.Endpoint != "https://server.example.test" {
		t.Fatalf("Endpoint = %q, want server override", server.Endpoint)
	}
	if server.Command != "ignored-because-http" {
		t.Fatalf("Command = %q, want explicit command preserved", server.Command)
	}
	if len(server.Args) != 1 || server.Args[0] != "from-server" {
		t.Fatalf("Args = %#v, want server override", server.Args)
	}
}

func TestResolveEnvReferences(t *testing.T) {
	t.Parallel()

	lookup := func(name string) (string, bool) {
		values := map[string]string{
			"TOKEN": "secret",
			"HOST":  "example.test",
		}
		value, ok := values[name]
		return value, ok
	}

	value, err := resolveEnvValue("https://${HOST}/mcp?token=${TOKEN}", lookup)
	if err != nil {
		t.Fatalf("resolveEnvValue returned error: %v", err)
	}
	if value != "https://example.test/mcp?token=secret" {
		t.Fatalf("resolved value = %q", value)
	}

	refs, err := resolveReferencedEnv("Bearer ${TOKEN}", lookup)
	if err != nil {
		t.Fatalf("resolveReferencedEnv returned error: %v", err)
	}
	if refs["TOKEN"] != "secret" {
		t.Fatalf("refs = %#v, want TOKEN", refs)
	}

	if _, err := resolveEnvValue("$TOKEN-suffix", lookup); err == nil || !strings.Contains(err.Error(), "invalid environment variable reference") {
		t.Fatalf("resolveEnvValue invalid ref error = %v", err)
	}
	if _, err := resolveReferencedEnv("${MISSING}", lookup); err == nil || !strings.Contains(err.Error(), "MISSING") {
		t.Fatalf("resolveReferencedEnv missing error = %v", err)
	}
	if name, ok := wholeEnvRef("$TOKEN"); !ok || name != "TOKEN" {
		t.Fatalf("wholeEnvRef($TOKEN) = %q/%v, want TOKEN true", name, ok)
	}
	if _, ok := wholeEnvRef("$TOKEN-suffix"); ok {
		t.Fatal("wholeEnvRef should reject invalid bare refs")
	}
}
