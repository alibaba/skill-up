package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

var (
	credentialField       = regexp.MustCompile(`(?i)^(?:[a-z0-9]+[_-])*(?:api[_-]?key|access[_-]?token|auth[_-]?token|refresh[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|password|token|secret|authorization)$`)
	opaqueCredentialValue = regexp.MustCompile(`^[A-Za-z0-9_./+=-]{24,}`)
)

// JSON redacts a JSON value while preserving its syntax and noncredential
// numeric values, including top-level numbers in structured tool results.
func JSON(data []byte) []byte {
	current := currentRules()
	if safe, ok := redactJSON(data, current); ok {
		return safe
	}
	return redactBytes(data, current)
}

func redactBytes(data []byte, current *redactionRules) []byte {
	if looksLikeJSON(data) {
		if safe, ok := redactJSON(data, current); ok {
			return safe
		}
	}
	// Session logs can mix JSON records and ordinary text. Preserve the
	// formatting and typed values of each complete record independently.
	var result bytes.Buffer
	offset, plainStart := 0, 0
	for line := range bytes.SplitAfterSeq(data, []byte{'\n'}) {
		if safe, ok := redactRecord(line, current); ok {
			result.WriteString(redactText(string(data[plainStart:offset]), current))
			result.Write(safe)
			plainStart = offset + len(line)
		}
		offset += len(line)
	}
	result.WriteString(redactText(string(data[plainStart:]), current))
	return result.Bytes()
}

func redactRecord(line []byte, current *redactionRules) ([]byte, bool) {
	if looksLikeJSON(line) {
		if safe, ok := redactJSON(line, current); ok {
			return safe, true
		}
	}
	return redactJSONAssignment(line, current)
}

func looksLikeJSON(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[' || trimmed[0] == '"')
}

// Generated HTML reports embed JSON in JavaScript variable assignments.
// Treat the payload as JSON even when the surrounding file is markup.
func redactJSONAssignment(line []byte, current *redactionRules) ([]byte, bool) {
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("var ")) && !bytes.HasPrefix(trimmed, []byte("let ")) && !bytes.HasPrefix(trimmed, []byte("const ")) {
		return nil, false
	}
	start := bytes.Index(line, []byte(" = "))
	end := bytes.LastIndexByte(line, ';')
	if start < 0 || end <= start+3 {
		return nil, false
	}
	start += 3
	if !looksLikeJSON(line[start:end]) {
		return nil, false
	}
	safe, ok := redactJSON(line[start:end], current)
	if !ok {
		return nil, false
	}
	return bytes.Join([][]byte{[]byte(redactText(string(line[:start]), current)), safe, []byte(redactText(string(line[end:]), current))}, nil), true
}

// redactJSON scans complete JSON values with Decoder.Token. It rewrites
// individual string tokens, explicit numeric credential fields, or complete
// registered credential containers. Other numeric tokens and formatting remain intact.
func redactJSON(data []byte, current *redactionRules) ([]byte, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var edits []jsonEdit
	var containers []jsonContainer
	var field string
	previous, tokenIndex := 0, 0
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			if previous == 0 || len(containers) != 0 {
				return nil, false
			}
			return applyJSONEdits(data, edits), true
		}
		if err != nil {
			return nil, false
		}
		end := int(decoder.InputOffset())
		start := skipSeparators(data, previous)
		previous = end
		tokenIndex++
		if delim, ok := token.(json.Delim); ok {
			containers, edits = redactContainer(data, current, delim, start, end, tokenIndex, containers, edits)
			field = ""
			continue
		}
		valueField := field
		field = ""
		if value, ok := token.(string); ok && bytes.HasPrefix(bytes.TrimLeft(data[end:], " \t\r\n"), []byte{':'}) {
			field, valueField = value, ""
		}
		replacement := redactJSONToken(token, valueField, current)
		if replacement == nil {
			continue
		}
		edits = append(edits, jsonEdit{start: start, end: end, replacement: replacement})
	}
}

type jsonEdit struct {
	start, end  int
	replacement []byte
}

type jsonContainer struct {
	start, firstToken, firstEdit int
	delim                        json.Delim
}

func redactContainer(data []byte, current *redactionRules, delim json.Delim, start, end, tokenIndex int, containers []jsonContainer, edits []jsonEdit) ([]jsonContainer, []jsonEdit) {
	if delim == '{' || delim == '[' {
		return append(containers, jsonContainer{start: start, firstToken: tokenIndex, firstEdit: len(edits), delim: delim}), edits
	}
	container := containers[len(containers)-1]
	containers = containers[:len(containers)-1]
	if current.matchesDocument(data[container.start:end], tokenIndex-container.firstToken+1) {
		replacement := []byte(`{}`)
		if container.delim == '[' {
			replacement = []byte(`[]`)
		}
		edits = append(edits[:container.firstEdit], jsonEdit{start: container.start, end: end, replacement: replacement})
	}
	return containers, edits
}

func applyJSONEdits(data []byte, edits []jsonEdit) []byte {
	if len(edits) == 0 {
		return data
	}
	var result bytes.Buffer
	written := 0
	for _, edit := range edits {
		result.Write(data[written:edit.start])
		result.Write(edit.replacement)
		written = edit.end
	}
	result.Write(data[written:])
	return result.Bytes()
}

func skipSeparators(data []byte, start int) int {
	for start < len(data) && strings.ContainsRune(" \t\r\n,:", rune(data[start])) {
		start++
	}
	return start
}

func redactJSONToken(token json.Token, field string, current *redactionRules) []byte {
	switch value := token.(type) {
	case string:
		safe := redactText(value, current)
		if safe != Marker && looksLikeJSON([]byte(value)) {
			if nested, ok := redactJSON([]byte(value), current); ok {
				safe = string(nested)
			}
		}
		if credentialField.MatchString(field) && opaqueCredentialValue.MatchString(value) {
			safe = Marker
		}
		if safe == value {
			return nil
		}
		encoded, err := json.Marshal(safe)
		if err == nil {
			return encoded
		}
	case json.Number:
		// Numeric metrics can happen to equal a numeric password. Preserve
		// their values, but mask numbers explicitly stored as credentials.
		if credentialField.MatchString(field) && (redactText(string(value), current) != string(value) || opaqueCredentialValue.MatchString(string(value))) {
			return []byte("0")
		}
	}
	return nil
}
