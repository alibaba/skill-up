package redact

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompressedArtifactCannotHideCredential(t *testing.T) {
	value := "synthetic-compressed-model-credential-123456"
	Register(value)
	for _, tc := range []struct {
		name, content string
		blocked       bool
	}{{"clean", "normal content", false}, {"secret", value, true}} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			writer := zip.NewWriter(&buf)
			entry, err := writer.Create("session.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write([]byte(tc.content)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			_, err = Artifact(buf.Bytes())
			if (err != nil) != tc.blocked {
				t.Fatal("compressed credential detection failed")
			}
		})
	}
}

func TestWindowsUTF16LogRedaction(t *testing.T) {
	value := "synthetic-windows-log-value-12345"
	Register(value)
	data := append([]byte{0xff, 0xfe}, encodeUTF16("stdout: "+value, binary.LittleEndian)...)
	safe, err := Artifact(data)
	want := append([]byte{0xff, 0xfe}, encodeUTF16("stdout: "+Marker, binary.LittleEndian)...)
	if err != nil || !bytes.Equal(safe, want) {
		t.Fatal("Windows UTF-16 log was not correctly sanitized")
	}
}

func TestTextCredentialSources(t *testing.T) {
	envSecret := "synthetic-env-credential-12345" //nolint:gosec // synthetic regression fixture
	configured := "synthetic-config-credential<&/12345"
	t.Setenv("DASHSCOPE_API_KEY", envSecret)
	Register(configured)
	shape := "sk-" + strings.Repeat("a", 32)
	quoted, err := json.Marshal(configured)
	if err != nil {
		t.Fatal(err)
	}
	tests := []string{envSecret, configured, string(quoted[1 : len(quoted)-1]), url.QueryEscape(configured), base64.StdEncoding.EncodeToString([]byte(configured)), shape, "Authorization: Bearer opaque-example-token-1234567890", "ANTHROPIC_API_KEY=unregistered-opaque-value-1234567890"}
	for i, value := range tests {
		got := Text("before " + value + " after")
		if !strings.Contains(got, Marker) || strings.Contains(got, value) || !strings.HasSuffix(got, " after") {
			t.Fatalf("case %d did not redact the credential while preserving surrounding text", i)
		}
		if Text(got) != got {
			t.Fatalf("case %d redaction is not idempotent", i)
		}
	}
	if got := Text("OPENAI_API_KEY: configured; model=qwen3.6-plus"); got != "OPENAI_API_KEY: configured; model=qwen3.6-plus" {
		t.Fatal("redaction changed status text")
	}
	cause := errors.New("provider returned " + configured)
	wrapped := Error(fmt.Errorf("request failed: %w", cause))
	if !errors.Is(wrapped, cause) || strings.Contains(wrapped.Error(), configured) {
		t.Fatal("error redaction lost identity or exposed the credential")
	}
}

func TestTreeSanitizesJSONLAndRejectsUnsafeArtifacts(t *testing.T) {
	secret := "synthetic-upload-credential-123456"
	t.Setenv("QODER_ACCESS_TOKEN", secret)
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(`{"tool_result":{"content":"ANTHROPIC_API_KEY=`+secret+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Tree(dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(data) || strings.Contains(string(data), secret) || !strings.Contains(string(data), Marker) {
		t.Fatal("JSONL archive was not safely redacted")
	}
	binaryPath := filepath.Join(dir, "data.bin")
	if err := os.WriteFile(binaryPath, append([]byte{0, 1}, []byte(secret)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Tree(dir); !errors.Is(err, ErrUnsafeArtifact) {
		t.Fatal("upload must fail when redaction would corrupt binary content")
	}
	if err := os.Remove(binaryPath); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := Tree(dir); err == nil {
		t.Fatal("upload must fail closed for a symbolic link")
	}
	data, err = os.ReadFile(outside)
	if err != nil || string(data) != secret {
		t.Fatal("sanitizer modified an external file")
	}
}
