package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// registeredJSONDocument records an in-memory canonical representation of a
// complete registered credential. Whitespace, property ordering and JSON
// string escaping are irrelevant to matching.
func registeredJSONDocument(secret string) (int, string, bool) {
	data := bytes.TrimSpace([]byte(secret))
	if len(data) == 0 || (data[0] != '{' && data[0] != '[') || !json.Valid(data) {
		return 0, "", false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	count := 0
	for {
		_, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, "", false
		}
		count++
	}
	normalized, ok := normalizeDocument(data)
	return count, normalized, ok
}

func normalizeDocument(data []byte) (string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", false
	}
	normalized, err := json.Marshal(value)
	if err != nil {
		return "", false
	}
	return string(normalized), true
}

// Keying the candidates by token count avoids normalizing every enclosing
// object in deeply nested reports. Only a complete matching credential is
// masked, so unrelated structural values and numeric metrics remain intact.
func (r *redactionRules) matchesDocument(data []byte, count int) bool {
	candidates := r.documents[count]
	if len(candidates) == 0 {
		return false
	}
	normalized, ok := normalizeDocument(data)
	if !ok {
		return false
	}
	_, matched := candidates[normalized]
	return matched
}
