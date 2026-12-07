// Package config provides evaluation configuration loading and validation.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/alibaba/skill-up/internal/logging"
)

const (
	maxSkillDirSearchDepth = 10

	// evalsSubdir is the conventional subdirectory under the skill root
	// that contains evaluation definitions and case files.
	evalsSubdir = "evals"

	// casesSubdir is the subdirectory under evalsSubdir that holds
	// individual case YAML files.
	casesSubdir = "cases"

	// fixturesSubdir is the subdirectory (relative to eval.yaml's
	// directory) that holds fixture data for test cases.
	fixturesSubdir = "fixtures"
)

// Loader loads evaluation configuration from disk.
type Loader struct {
	evalPath string
	evalDir  string
	skillDir string
}

// NewLoader creates a new Loader for the given eval.yaml path.
// evalPath is normalized with filepath.Abs so EvalDir is absolute; otherwise a
// relative path like ./evals/eval.yaml yields Dir chains such as "." and breaks
// skill root resolution (e.g. InstallSkill target becomes ".qoder/skills/.").
func NewLoader(evalPath string) *Loader {
	absEvalPath := evalPath
	if abs, err := filepath.Abs(evalPath); err == nil {
		absEvalPath = abs
	}

	evalDir := filepath.Dir(absEvalPath)
	skillDir, fallback := FindSkillDir(evalDir)
	if fallback {
		logging.Warnf("SKILL.md not found within %d levels above %s; falling back to %s", maxSkillDirSearchDepth, evalDir, skillDir)
	}

	return &Loader{
		evalPath: absEvalPath,
		evalDir:  evalDir,
		skillDir: skillDir,
	}
}

// LoadEvalConfig loads the eval.yaml file and fills in the documented
// implicit defaults (timeout_seconds, max_turns, parallelism, report.formats)
// for fields the user omitted. Other unset fields keep their zero value so the
// validator can still reject documents that omit required keys like
// schema_version, environment.type, and engine.name.
func (l *Loader) LoadEvalConfig() (*EvalConfig, error) {
	data, err := os.ReadFile(l.evalPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read eval.yaml: %w", err)
	}

	var cfg EvalConfig
	cfg.JudgeSet, cfg.JudgesSet, err = decodeConfig(data, &cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to parse eval.yaml: %w", err)
	}

	applyDocumentedDefaults(&cfg)
	// Custom engine env resolution and validation are intentionally deferred:
	// the final engine name is only known after CLI overrides (--engine), so
	// the caller invokes ResolveCustomEngineConfig once that is settled.
	return &cfg, nil
}

// applyDocumentedDefaults fills implicit defaults from defaults.yaml.
// Use -1 (or any negative value) to opt out of the case-level timeout —
// withCaseTimeout treats <=0 as "no deadline", but 0 is reserved here for
// "not configured, use default".
func applyDocumentedDefaults(cfg *EvalConfig) {
	d := DefaultEvalConfig()
	if cfg.Environment.AgentHome == "" {
		cfg.Environment.AgentHome = d.Environment.AgentHome
	}
	if cfg.Cases.Defaults.TimeoutSeconds == 0 {
		cfg.Cases.Defaults.TimeoutSeconds = d.Cases.Defaults.TimeoutSeconds
	}
	if cfg.Cases.Defaults.MaxTurns == 0 {
		cfg.Cases.Defaults.MaxTurns = d.Cases.Defaults.MaxTurns
	}
	if cfg.Cases.Parallelism == 0 {
		cfg.Cases.Parallelism = d.Cases.Parallelism
	}
	if cfg.Report.Formats == nil {
		cfg.Report.Formats = d.Report.Formats
	}
}

// LoadCaseConfig loads a single case file.
func (l *Loader) LoadCaseConfig(casePath string) (*CaseConfig, error) {
	return l.loadSelectedCase(casePath, nil)
}

func (l *Loader) loadSelectedCase(casePath string, selected func(string) bool) (*CaseConfig, error) {
	// casePath is resolved from the skill root so eval configs work the same
	// whether invoked from the skill directory or by passing evals/eval.yaml.
	if err := validateCaseFilePath(casePath); err != nil {
		return nil, err
	}

	data, err := readCaseFile(l.skillDir, casePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read case file %s in skill directory %s: %w", casePath, l.skillDir, err)
	}

	if selected != nil {
		var metadata struct {
			ID string `yaml:"id"`
		}
		if err := yaml.Unmarshal(data, &metadata); err != nil {
			return nil, fmt.Errorf("failed to parse case metadata %s: %w", casePath, err)
		}
		if metadata.ID == "" {
			metadata.ID = stripExt(filepath.Base(casePath))
		}
		if !selected(metadata.ID) {
			return nil, nil
		}
	}

	var cfg CaseConfig
	cfg.JudgeSet, cfg.JudgesSet, err = decodeConfig(data, &cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to parse case file %s: %w", casePath, err)
	}

	// Use filename (without extension) as ID if not specified
	if cfg.ID == "" {
		cfg.ID = stripExt(filepath.Base(casePath))
	}

	// Record the source path (as listed in cases.files) so duplicate-case
	// validation can name the offending file even for a filtered subset.
	cfg.SourceFile = casePath

	return &cfg, nil
}

// validateCaseFilePath rejects absolute and parent-traversal paths before the
// loader reads a cases.files entry. The separator checks are intentionally
// cross-platform so a configuration copied between operating systems cannot
// turn a Windows-style path into a traversal on another host. Names alone
// cannot show where a symbolic link leads; readCaseFile enforces that part.
func validateCaseFilePath(casePath string) error {
	if strings.TrimSpace(casePath) == "" {
		return fmt.Errorf("invalid case file path %q: path must be relative and stay within the skill directory", casePath)
	}

	normalized := strings.ReplaceAll(casePath, `\`, "/")
	if isAbsoluteCaseFilePath(casePath, normalized) {
		return fmt.Errorf("invalid case file path %q: path must be relative and stay within the skill directory", casePath)
	}
	if slices.Contains(strings.Split(normalized, "/"), "..") {
		return fmt.Errorf("invalid case file path %q: path must be relative and stay within the skill directory", casePath)
	}
	return nil
}

func isAbsoluteCaseFilePath(casePath, normalized string) bool {
	if filepath.IsAbs(casePath) || strings.HasPrefix(normalized, "/") {
		return true
	}
	return len(normalized) >= 2 &&
		((normalized[0] >= 'A' && normalized[0] <= 'Z') || (normalized[0] >= 'a' && normalized[0] <= 'z')) &&
		normalized[1] == ':'
}

// readCaseFile reads casePath, relative to skillDir, through an os.Root. The
// operating system then resolves every component of the path inside the skill
// directory, symbolic links included, so a case file or a parent directory
// that links out of it fails to open instead of being read. os.Root follows a
// link only when its target is relative and stays inside the skill directory.
func readCaseFile(skillDir, casePath string) ([]byte, error) {
	root, err := os.OpenRoot(skillDir)
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck
	return root.ReadFile(filepath.Clean(casePath))
}

// LoadAllCases loads all case files referenced in the eval config.
func (l *Loader) LoadAllCases(eval *EvalConfig) ([]*CaseConfig, error) {
	return l.LoadSelectedCases(eval, nil)
}

// LoadSelectedCases reads case IDs before strictly decoding the selected cases.
// A nil selector loads every case.
func (l *Loader) LoadSelectedCases(eval *EvalConfig, selected func(string) bool) ([]*CaseConfig, error) {
	cases := make([]*CaseConfig, 0, len(eval.Cases.Files))

	for _, caseFile := range eval.Cases.Files {
		cfg, err := l.loadSelectedCase(caseFile, selected)
		if err != nil {
			return nil, err
		}
		if cfg != nil {
			cases = append(cases, cfg)
		}
	}

	return cases, nil
}

func decodeConfig(data []byte, target any) (judgeSet, judgesSet bool, err error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(target); err != nil {
		return false, false, err
	}
	// Decode effective keys separately so null, aliases and merges retain presence.
	var fields map[string]yaml.Node
	if err := yaml.Unmarshal(data, &fields); err != nil {
		return false, false, err
	}
	_, judgeSet = fields["judge"]
	_, judgesSet = fields["judges"]
	if c, ok := target.(*CaseConfig); ok && judgeSet {
		node := fields["judge"]
		var judgeFields map[string]yaml.Node
		if err := node.Decode(&judgeFields); err != nil {
			return false, false, err
		}
		c.judgeHasFields = len(judgeFields) > 0
	}
	return judgeSet, judgesSet, nil
}

// LoadAll loads the eval config and all cases.
func (l *Loader) LoadAll() (*EvalResult, error) {
	eval, err := l.LoadEvalConfig()
	if err != nil {
		return nil, err
	}

	cases, err := l.LoadAllCases(eval)
	if err != nil {
		return nil, err
	}

	return &EvalResult{
		Eval:  eval,
		Cases: cases,
	}, nil
}

// EvalPath returns the eval.yaml path.
func (l *Loader) EvalPath() string {
	return l.evalPath
}

// EvalDir returns the directory containing eval.yaml.
func (l *Loader) EvalDir() string {
	return l.evalDir
}

// SkillDir returns the directory containing SKILL.md.
func (l *Loader) SkillDir() string {
	return l.skillDir
}

// SkillName returns the skill's declared name from the `name:` field of
// SKILL.md's YAML frontmatter in the resolved skill directory. It returns
// ("", false) when SKILL.md is absent, lacks YAML frontmatter, or declares no
// name — callers should fall back to the directory basename in that case.
func (l *Loader) SkillName() (string, bool) {
	return parseSkillName(l.skillDir)
}

// SkillNameInDir returns the `name:` declared in the YAML frontmatter of
// skillDir's SKILL.md, with the same ("", false) fallbacks as Loader.SkillName.
func SkillNameInDir(skillDir string) (string, bool) {
	return parseSkillName(skillDir)
}

// CasesDir returns the path to the cases directory.
func (l *Loader) CasesDir() string {
	return filepath.Join(l.skillDir, evalsSubdir, casesSubdir)
}

// FixtureDir returns the path to the fixtures directory under the skill root.
func (l *Loader) FixtureDir() string {
	return filepath.Join(l.evalDir, fixturesSubdir)
}

func stripExt(filename string) string {
	ext := filepath.Ext(filename)
	if ext == "" {
		return filename
	}

	return filename[:len(filename)-len(ext)]
}

// FindSkillDir walks up from startDir looking for SKILL.md. It returns the
// directory containing SKILL.md and false on success. When SKILL.md is not
// found within maxSkillDirSearchDepth levels, it returns
// filepath.Dir(startDir) and true (fallback).
func FindSkillDir(startDir string) (string, bool) {
	dir := filepath.Clean(startDir)
	for depth := 0; depth <= maxSkillDirSearchDepth; depth++ {
		if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil {
			return dir, false
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	return filepath.Dir(startDir), true
}

// skillFrontmatter holds the fields skill-up reads from a SKILL.md YAML
// frontmatter block: the loader reads the name, and CheckSkillIntegrity
// additionally requires name and description to be non-empty.
type skillFrontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// parseSkillName reads SKILL.md from skillDir and extracts the `name` field of
// its YAML frontmatter. It returns ("", false) when the file is missing, has no
// frontmatter fence, fails to parse, or declares an empty name.
func parseSkillName(skillDir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		return "", false
	}

	fm, ok := extractFrontmatter(data)
	if !ok {
		return "", false
	}

	var meta skillFrontmatter
	if err := yaml.Unmarshal(fm, &meta); err != nil {
		return "", false
	}

	name := strings.TrimSpace(meta.Name)
	if name == "" {
		return "", false
	}

	return name, true
}

// extractFrontmatter returns the bytes of the leading YAML frontmatter block
// delimited by a `---` fence at the very start of the document and the next
// `---` line. It returns (nil, false) when the content does not open with a
// frontmatter fence or the closing fence is missing, so the markdown body is
// never fed to the YAML parser.
func extractFrontmatter(data []byte) ([]byte, bool) {
	frontmatter, _, ok := splitFrontmatter(bytes.Split(data, []byte("\n")))
	return frontmatter, ok
}

// isFence reports whether a line is a `---` frontmatter fence, tolerating a
// trailing carriage return and surrounding whitespace.
func isFence(line []byte) bool {
	return string(bytes.TrimRight(line, " \t\r")) == "---"
}
