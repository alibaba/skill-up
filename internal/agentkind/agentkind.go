// Package agentkind holds the canonical set of built-in agent engine names.
//
// It is a tiny leaf package with no internal dependencies so both
// internal/agent (factory dispatch) and internal/config (validation) can
// import the same source of truth without creating an import cycle —
// previously the list was duplicated in both packages with a "keep in sync"
// comment.
package agentkind

import (
	"regexp"
	"strings"
)

// Built-in engine name constants. Aliases (with both - and _) are listed
// because the YAML config and CLI flag historically accept either.
const (
	ClaudeCode          = "claude_code"
	ClaudeCodeAlias     = "claude-code"
	Codex               = "codex"
	Copilot             = "copilot"
	CopilotCLIAlias     = "copilot-cli"
	Antigravity         = "antigravity"
	AntigravityCLIAlias = "antigravity-cli"
	AgyAlias            = "agy"
	Kiro                = "kiro"
	KiroCLIAlias        = "kiro-cli"
	OpenCode            = "opencode"
	QoderCLI            = "qodercli"
	QoderAlias          = "qoder"
	QoderCLIAlias       = "qoder-cli"
	QwenCode            = "qwen_code"
	QwenCodeAlias       = "qwen-code"
	QwenAlias           = "qwen"
)

var builtinNames = map[string]struct{}{
	ClaudeCode:          {},
	ClaudeCodeAlias:     {},
	Codex:               {},
	Copilot:             {},
	CopilotCLIAlias:     {},
	Antigravity:         {},
	AntigravityCLIAlias: {},
	AgyAlias:            {},
	Kiro:                {},
	KiroCLIAlias:        {},
	OpenCode:            {},
	QoderCLI:            {},
	QoderAlias:          {},
	QoderCLIAlias:       {},
	QwenCode:            {},
	QwenCodeAlias:       {},
	QwenAlias:           {},
}

const semverIdentifier = `(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)`

var exactVersionRegexp = regexp.MustCompile(
	`^v?(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)` +
		`(?:-` + semverIdentifier + `(?:\.` + semverIdentifier + `)*)?` +
		`(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`,
)

// IsBuiltin reports whether name matches a built-in agent engine.
func IsBuiltin(name string) bool {
	_, ok := builtinNames[name]
	return ok
}

// IsKiro identifies both names reserved by the Kiro CLI adapter.
func IsKiro(name string) bool {
	return name == Kiro || name == KiroCLIAlias
}

// IsCopilot identifies both names reserved by the GitHub Copilot CLI adapter.
func IsCopilot(name string) bool {
	return name == Copilot || name == CopilotCLIAlias
}

// IsAntigravity identifies every name reserved by the Antigravity CLI adapter.
func IsAntigravity(name string) bool {
	return name == Antigravity || name == AntigravityCLIAlias || name == AgyAlias
}

// KiroCustomConflict explains how to retain a wrapper that predates Kiro support.
const KiroCustomConflict = "kiro and kiro-cli are built-in engine names: rename engine.name to keep your custom wrapper or remove engine.custom to use Kiro CLI"

// CopilotCustomConflict explains how to retain a wrapper that predates Copilot support.
const CopilotCustomConflict = "copilot and copilot-cli are built-in engine names: rename engine.name to keep your custom wrapper or remove engine.custom to use GitHub Copilot CLI"

// AntigravityCustomConflict explains how to retain a wrapper that predates Antigravity support.
const AntigravityCustomConflict = "antigravity, antigravity-cli and agy are built-in engine names: rename engine.name to keep your custom wrapper or remove engine.custom to use Antigravity CLI"

// SupportsVersion reports whether the built-in adapter can select and enforce
// an engine version.
func SupportsVersion(name string) bool {
	switch name {
	case ClaudeCode, ClaudeCodeAlias, Codex, Copilot, CopilotCLIAlias, Antigravity, AntigravityCLIAlias, AgyAlias, OpenCode, QwenCode, QwenCodeAlias, QwenAlias:
		return true
	default:
		return false
	}
}

// IsExactVersion reports whether value is one complete semantic-version token.
func IsExactVersion(value string) bool {
	return exactVersionRegexp.MatchString(strings.TrimSpace(value))
}
