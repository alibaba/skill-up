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
	credentialField       = regexp.MustCompile(`(?i)^(?:[a-z0-9]+[_-])*(?:api[_-]?key|access[_-]?token|auth[_-]?token|client[_-]?secret|password|token|secret|authorization)$`)
	opaqueCredentialValue = regexp.MustCompile(`^[A-Za-z0-9_./+=-]{24,}`)
)

// JSON redacts a JSON value while preserving its syntax and noncredential
// numeric values, including top-level numbers in structured tool results.
func JSON(data []byte) []byte {
	current := currentReplacer()
	if safe, ok := redactJSON(data, current); ok {
		return safe
	}
	return redactBytes(data, current)
}

func redactBytes(data []byte, current *strings.Replacer) []byte {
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

func redactRecord(line []byte, current *strings.Replacer) ([]byte, bool) {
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
func redactJSONAssignment(line []byte, current *strings.Replacer) ([]byte, bool) {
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
func redactJSON(data []byte, current *strings.Replacer) ([]byte, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var result bytes.Buffer
	var field string
	previous, written := 0, 0
	var containers []jsonContainer
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			if previous == 0 || len(containers) != 0 {
				return nil, false
			}
			if written == 0 {
				return data, true
			}
			result.Write(data[written:])
			return result.Bytes(), true
		}
		if err != nil {
			return nil, false
		}
		end := int(decoder.InputOffset())
		start := skipSeparators(data, previous)
		previous = end
		if delim, ok := token.(json.Delim); ok {
			if delim == '{' || delim == '[' {
				containers = append(containers, jsonContainer{start: start, written: written, bufferLen: result.Len()})
			} else {
				last := containers[len(containers)-1]
				containers = containers[:len(containers)-1]
				if redactRegisteredContainer(data, &result, last, end, delim) {
					written = end
				}
			}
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
		result.Write(data[written:start])
		result.Write(replacement)
		written = end
	}
}

type jsonContainer struct {
	start, written, bufferLen int
}

// redactRegisteredContainer removes a complete registered document while
// retaining its JSON container type and discarding partial token replacements.
func redactRegisteredContainer(data []byte, result *bytes.Buffer, container jsonContainer, end int, delim json.Delim) bool {
	if !registeredCredentialDocument(data[container.start:end]) {
		return false
	}
	result.Truncate(container.bufferLen)
	result.Write(data[container.written:container.start])
	if delim == '}' {
		result.WriteString("{}")
	} else {
		result.WriteString("[]")
	}
	return true
}

func registeredCredentialDocument(data []byte) bool {
	mu.RLock()
	defer mu.RUnlock()
	_, registered := values[string(data)]
	return registered
}

func skipSeparators(data []byte, start int) int {
	for start < len(data) && strings.ContainsRune(" \t\r\n,:", rune(data[start])) {
		start++
	}
	return start
}

func redactJSONToken(token json.Token, field string, current *strings.Replacer) []byte {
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
