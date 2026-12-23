// Package redact removes credential values from diagnostic and artifact data.
package redact

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"html"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Marker replaces a credential without exposing its prefix or suffix.
const Marker = "***REDACTED***"

var (
	mu              sync.RWMutex
	values          = map[string]struct{}{}
	documents       = map[int]map[documentDigest]struct{}{}
	rules           = &redactionRules{replacer: strings.NewReplacer()}
	secretName      = regexp.MustCompile(`(?i)(^|_)(API_?KEY|ACCESS_?KEY|KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIALS?|AUTHORIZATION)(_|$)`)
	credentialShape = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{24,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{60,}|AIza[A-Za-z0-9_-]{35}|(?:AKIA|ASIA)[A-Z0-9]{16}|xox[abposr]-[A-Za-z0-9-]{20,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})`)
	privateKey      = regexp.MustCompile(`(?s)-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----.*?-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----`)
	bearer          = regexp.MustCompile(`(?i)(\b(?:Bearer|Basic)[ \t]+)[A-Za-z0-9_./+=-]{24,}`)
	assignment      = regexp.MustCompile(`(?i)(\b(?:[a-z0-9]+[_-])*(?:api[_-]?key|access[_-]?token|auth[_-]?token|client[_-]?secret|password)["']?\s*[:=]\s*["']?)[A-Za-z0-9_./+=-]{24,}`)
)

type redactionRules struct {
	replacer  *strings.Replacer
	documents map[int]map[documentDigest]struct{}
}

// Register remembers resolved credentials for the lifetime of the evaluation
// process, including credentials selected from files or explicit overrides.
// Ignore short placeholders to avoid replacing ordinary words and flags.
func Register(secrets ...string) {
	mu.Lock()
	defer mu.Unlock()
	changed := false
	for _, secret := range secrets {
		if len(secret) < 8 || strings.Contains(Marker, secret) {
			continue
		}
		if _, exists := values[secret]; exists {
			continue
		}
		values[secret] = struct{}{}
		trimmed := strings.TrimSpace(secret)
		if len(trimmed) >= 8 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid([]byte(trimmed)) {
			values[trimmed] = struct{}{}
		}
		if encoded, err := json.Marshal(secret); err == nil {
			values[string(encoded[1:len(encoded)-1])] = struct{}{}
		}
		values[url.QueryEscape(secret)] = struct{}{}
		values[html.EscapeString(secret)] = struct{}{}
		values[base64.StdEncoding.EncodeToString([]byte(secret))] = struct{}{}
		values[base64.RawStdEncoding.EncodeToString([]byte(secret))] = struct{}{}
		values[base64.RawURLEncoding.EncodeToString([]byte(secret))] = struct{}{}
		values[string(encodeUTF16(secret, binary.LittleEndian))] = struct{}{}
		values[string(encodeUTF16(secret, binary.BigEndian))] = struct{}{}
		if count, digest, ok := registeredJSONDocument(secret); ok {
			if documents[count] == nil {
				documents[count] = make(map[documentDigest]struct{})
			}
			documents[count][digest] = struct{}{}
		}
		changed = true
	}
	if changed {
		rules = buildRules(nil)
	}
}

// buildRules is called while holding the registry lock. Short explicit
// credentials can be included for an individual Agent without affecting other
// evaluations through the process-wide registry.
func buildRules(short []string) *redactionRules {
	keys := make([]string, 0, len(values))
	for value := range values {
		keys = append(keys, value)
	}
	keys = append(keys, short...)
	slices.SortFunc(keys, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, value := range keys {
		pairs = append(pairs, value, Marker)
	}
	snapshot := make(map[int]map[documentDigest]struct{}, len(documents))
	for count, digests := range documents {
		snapshot[count] = maps.Clone(digests)
	}
	return &redactionRules{replacer: strings.NewReplacer(pairs...), documents: snapshot}
}

// RegisterEnv remembers credential values supplied through runtime environment overrides.
func RegisterEnv(env map[string]string) {
	for name, value := range env {
		if secretName.MatchString(strings.ReplaceAll(name, "-", "_")) {
			Register(value)
			if strings.EqualFold(name, "authorization") {
				if _, token, ok := strings.Cut(value, " "); ok {
					Register(token)
				}
			}
		}
	}
}

// Text removes known credentials and common standalone provider token shapes.
// Environment credentials are read at the point of use, including in the CI
// upload process which has not constructed an Agent.
func Text(s string) string {
	if s == "" {
		return s
	}
	return redactText(s, currentRules())
}

func currentRules() *redactionRules {
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if secretName.MatchString(name) {
			Register(value)
		}
	}
	mu.RLock()
	current := rules
	mu.RUnlock()
	return current
}

func redactText(s string, current *redactionRules) string {
	s = current.replacer.Replace(s)
	s = credentialShape.ReplaceAllString(s, Marker)
	s = privateKey.ReplaceAllString(s, Marker)
	s = bearer.ReplaceAllString(s, "${1}"+Marker)
	return assignment.ReplaceAllString(s, "${1}"+Marker)
}

// Bytes redacts serialized text, respecting JSON and JSONL token boundaries so
// credential values cannot corrupt numeric fields in reports and artifacts.
func Bytes(data []byte) []byte { return redactBytes(data, currentRules()) }

// Content is the string form of Bytes, optionally including credentials known
// to a specific adapter (including short explicit credentials).
func Content(s string, secrets ...string) string {
	if s == "" {
		return s
	}
	if len(secrets) > 0 {
		Register(secrets...)
	}
	current := currentRules()
	var short []string
	for _, secret := range secrets {
		if secret != "" && len(secret) < 8 && !strings.Contains(Marker, secret) {
			short = append(short, secret)
		}
	}
	if len(short) > 0 {
		mu.RLock()
		current = buildRules(short)
		mu.RUnlock()
	}
	return string(redactBytes([]byte(s), current))
}

type safeError struct {
	cause   error
	message string
}

func (e safeError) Error() string { return e.message }
func (e safeError) Unwrap() error { return e.cause }

// Error preserves error identity and cancellation semantics while masking its message.
func Error(err error) error {
	if err == nil {
		return nil
	}
	safe := Text(err.Error())
	if safe == err.Error() {
		return err
	}
	return safeError{cause: err, message: safe}
}

// ErrUnsafeArtifact indicates that a file containing credentials cannot be
// rewritten without corrupting its binary format.
var ErrUnsafeArtifact = errors.New("artifact contains sensitive binary data")
