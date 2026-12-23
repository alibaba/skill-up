package redact

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
)

type documentDigest [sha256.Size]byte

// registeredJSONDocument records a structural fingerprint alongside a complete
// registered credential. Using a decoded representation makes whitespace,
// property ordering and JSON string escaping irrelevant to matching.
func registeredJSONDocument(secret string) (int, documentDigest, bool) {
	data := bytes.TrimSpace([]byte(secret))
	if len(data) == 0 || (data[0] != '{' && data[0] != '[') || !json.Valid(data) {
		return 0, documentDigest{}, false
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
			return 0, documentDigest{}, false
		}
		count++
	}
	digest, ok := fingerprintDocument(data)
	return count, digest, ok
}

func fingerprintDocument(data []byte) (documentDigest, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return documentDigest{}, false
	}
	normalized, err := json.Marshal(value)
	if err != nil {
		return documentDigest{}, false
	}
	return sha256.Sum256(normalized), true
}

// Keying the candidates by token count avoids normalizing every enclosing
// object in deeply nested reports. Only a complete matching credential is
// masked, so unrelated structural values and numeric metrics remain intact.
func (r *redactionRules) matchesDocument(data []byte, count int) bool {
	candidates := r.documents[count]
	if len(candidates) == 0 {
		return false
	}
	digest, ok := fingerprintDocument(data)
	if !ok {
		return false
	}
	_, matched := candidates[digest]
	return matched
}
