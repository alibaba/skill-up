package redact

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJSONRedactionPreservesNumericMetrics(t *testing.T) {
	const numeric = "12345678"
	t.Setenv("PASSWORD", numeric)
	input := `{"duration_ms":12345678,"larger":1123456789,"text":"12345678","password":12345678,"api_key":"opaque-unregistered-value-1234567890","nested":"{\"duration_ms\":12345678,\"secret\":\"12345678\"}"}`
	want := `{"duration_ms":12345678,"larger":1123456789,"text":"***REDACTED***","password":0,"api_key":"***REDACTED***","nested":"{\"duration_ms\":12345678,\"secret\":\"***REDACTED***\"}"}`
	for _, tc := range []struct{ name, input, want string }{
		{"json", input, want},
		{"jsonl", input + "\n" + input + "\n", want + "\n" + want + "\n"},
		{"concatenated", input + input, want + want},
		{"mixed logs", "credential: " + numeric + "\n" + input + "\n", "credential: " + Marker + "\n" + want + "\n"},
		{"HTML report", "<script>\n    var DATA = " + input + ";\n</script>\n", "<script>\n    var DATA = " + want + ";\n</script>\n"},
		{"escaped credential", `{"text":"\u0031\u0032\u0033\u0034\u0035\u0036\u0037\u0038"}`, `{"text":"***REDACTED***"}`},
		{"plaintext numeric credential", numeric, Marker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Bytes([]byte(tc.input))
			if string(got) != tc.want {
				t.Fatalf("redacted output = %q; want %q", got, tc.want)
			}
			if !bytes.Equal(Bytes(got), got) {
				t.Fatal("redaction must be idempotent")
			}
		})
	}
	if got := JSON([]byte(numeric)); string(got) != numeric || !json.Valid(got) {
		t.Fatal("typed top-level numeric JSON value changed")
	}
}

func TestJSONRedactionPreservesWhitespaceAndEscapes(t *testing.T) {
	value := "synthetic-json-credential-12345"
	Register(value)
	input := "{\r\n  \"a\" : \"" + value + "\", \"b\": [true, null, 1.20e+2], \"c\": \"unchanged\\ntext\"\r\n}\r\n"
	want := strings.ReplaceAll(input, value, Marker)
	if got := Bytes([]byte(input)); string(got) != want || !json.Valid(got) {
		t.Fatalf("formatting or JSON syntax changed: %s", got)
	}
}

func TestJSONRedactionMasksRegisteredJSONShapedString(t *testing.T) {
	value := `{"fixture":"synthetic-json-shaped-credential"}`
	Register(value)
	data, err := json.Marshal(map[string]string{"content": value})
	if err != nil {
		t.Fatal(err)
	}
	got := Bytes(data)
	if string(got) != `{"content":"***REDACTED***"}` {
		t.Fatal("JSON-shaped string credential was not redacted")
	}
}

func TestJSONRedactionMasksWholeRegisteredDocument(t *testing.T) {
	const document = `{"id":"synthetic-entire-document","note":"example document credential","secret":"opaque-synthetic-value-for-testing"}`
	const array = `["synthetic-registered-document-array",42]`
	Register(" \n"+document+"\n", array)
	for _, tc := range []struct{ name, input, want string }{
		{"object", document, "{}"},
		{"array", array, "[]"},
		{"whitespace", " \n" + document + "\n", " \n{}\n"},
		{"jsonl", document + "\n" + `{"duration_ms":42}` + "\n", "{}\n" + `{"duration_ms":42}` + "\n"},
		{"nested", `{"duration_ms":42,"credential":` + document + "}", `{"duration_ms":42,"credential":{}}`},
		{"concatenated", document + array, "{}[]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Bytes([]byte(tc.input))
			if string(got) != tc.want || !bytes.Equal(Bytes(got), got) {
				t.Fatal("registered JSON document was not safely redacted")
			}
			safe, err := Artifact([]byte(tc.input))
			if err != nil || !bytes.Equal(safe, got) {
				t.Fatal("registered JSON document escaped artifact sanitization")
			}
		})
	}
}

func TestRegisteredJSONDocumentRedaction(t *testing.T) {
	// The private value is deliberately not a vendor-shaped token. Matching
	// the complete registered credential must protect it even if the document
	// is reformatted, reordered or embedded in another JSON structure.
	document := `{"private_key":"fixture-value","project_id":"synthetic-project","serial":12345678}`
	t.Setenv("SERVICE_ACCOUNT_CREDENTIALS", document)
	formatted := `{
  "serial":12345678,
  "project_id":"synthetic-project",
  "private_key":"fixture-\u0076alue"
}`
	masked := `{}`
	array := `["synthetic-array-value",12345678]`
	Register(array)
	Register("synthetic-earlier-credential")
	for _, tc := range []struct{ name, input, want string }{
		{"exact", document, masked},
		{"reformatted", formatted, masked},
		{"embedded", `{"duration_ms":12345678,"credential":` + formatted + `,"unrelated":true}`, `{"duration_ms":12345678,"credential":` + masked + `,"unrelated":true}`},
		{"prior edit", `{"text":"synthetic-earlier-credential","credential":` + formatted + `}`, `{"text":"***REDACTED***","credential":` + masked + `}`},
		{"jsonl", `{"duration_ms":12345678}` + "\n" + document + "\n", `{"duration_ms":12345678}` + "\n" + masked + "\n"},
		{"array", array, `[]`},
		{"unrelated", `{"private_key":"different-value","project_id":"synthetic-project","serial":12345678}`, `{"private_key":"different-value","project_id":"synthetic-project","serial":12345678}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Bytes([]byte(tc.input))
			if string(got) != tc.want {
				t.Fatalf("redacted record = %q, want %q", got, tc.want)
			}
			if !bytes.Equal(Bytes(got), got) {
				t.Fatal("document redaction is not idempotent")
			}
		})
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "credential.json")
	if err := os.WriteFile(path, []byte(formatted), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Tree(dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != masked || !json.Valid(data) {
		t.Fatal("CI artifact sanitizer did not mask registered JSON credential")
	}
}

func TestPrivateKeyFieldRedaction(t *testing.T) {
	fixture := "-----BEGIN PRIVATE KEY-----\nsynthetic-fixture-not-a-real-key\n-----END PRIVATE KEY-----"
	data, err := json.Marshal(map[string]string{"private_key": fixture})
	if err != nil {
		t.Fatal(err)
	}
	if got := Bytes(data); string(got) != `{"private_key":"***REDACTED***"}` {
		t.Fatal("private key field not redacted")
	}
}
