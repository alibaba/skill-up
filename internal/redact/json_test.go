package redact

import (
	"bytes"
	"encoding/json"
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
	Register(" \n" + document + "\n", array)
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
