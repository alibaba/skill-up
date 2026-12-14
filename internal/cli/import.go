package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/alibaba/skill-up/internal/config"
)

const (
	importDirMode         = 0o755
	importFileMode        = 0o600
	localPathSkillSource  = "local_path"
	currentDirectorySkill = "."
)

var importCmd = &cobra.Command{
	Use:   "import [path to evals.json]",
	Short: "Import Anthropic evals.json format to skill-up case.yaml files",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		evalsPath := args[0]

		data, err := os.ReadFile(evalsPath)
		if err != nil {
			return fmt.Errorf("failed to read evals.json: %w", err)
		}

		var evalsData anthropicEvals
		if err := json.Unmarshal(data, &evalsData); err != nil {
			return fmt.Errorf("failed to parse evals.json: %w", err)
		}

		if evalsData.SkillName == "" {
			return errors.New("evals.json missing required field: skill_name")
		}
		if len(evalsData.Evals) == 0 {
			return errors.New("evals.json must contain at least one eval")
		}

		// Convert every eval, files included, before writing anything, so a
		// missing file leaves earlier output untouched.
		cases, err := convertAnthropicEvals(evalsData, anthropicSkillRoot(evalsPath), nil)
		if err != nil {
			return err
		}

		// Determine output directory
		outputDir, _ := cmd.Flags().GetString("output")
		if outputDir == "" {
			outputDir = filepath.Dir(evalsPath)
		}
		casesDir := filepath.Join(outputDir, "cases")
		if err := os.MkdirAll(casesDir, importDirMode); err != nil {
			return fmt.Errorf("failed to create cases directory: %w", err)
		}

		caseIDs := make([]string, 0, len(cases))
		for i, caseCfg := range cases {
			eval := evalsData.Evals[i]
			caseIDs = append(caseIDs, caseCfg.ID)

			// Marshal to YAML
			yamlData, err := yaml.Marshal(caseCfg)
			if err != nil {
				return fmt.Errorf("failed to marshal case %d: %w", eval.ID, err)
			}

			// Write to cases/{id}.yaml
			caseFileName := caseCfg.ID + ".yaml"
			casePath := filepath.Join(casesDir, caseFileName)
			if err := os.WriteFile(casePath, yamlData, importFileMode); err != nil {
				return fmt.Errorf("failed to write case file %s: %w", casePath, err)
			}

			fmt.Printf("Imported case %d -> %s\n", eval.ID, casePath) //nolint:forbidigo
		}

		// Generate or update eval.yaml
		evalCfg := generateEvalConfig(caseIDs, outputDir)
		evalYaml, err := yaml.Marshal(evalCfg)
		if err != nil {
			return fmt.Errorf("failed to marshal eval.yaml: %w", err)
		}

		evalYamlPath := filepath.Join(outputDir, "eval.yaml")
		if err := os.WriteFile(evalYamlPath, evalYaml, importFileMode); err != nil {
			return fmt.Errorf("failed to write eval.yaml: %w", err)
		}

		fmt.Printf("\nGenerated eval.yaml -> %s\n", evalYamlPath)      //nolint:forbidigo
		fmt.Printf("Total: %d cases imported\n", len(evalsData.Evals)) //nolint:forbidigo

		return nil
	},
}

func init() {
	importCmd.Flags().String("output", "", "Output directory (default: same as evals.json)")
}

// anthropicEvals represents the Anthropic evals.json format.
type anthropicEvals struct {
	SkillName string          `json:"skill_name"`
	Evals     []anthropicEval `json:"evals"`
}

type anthropicEval struct {
	ID             int      `json:"id"`
	Prompt         string   `json:"prompt"`
	ExpectedOutput string   `json:"expected_output"`
	Files          []string `json:"files"`
	Expectations   []string `json:"expectations"`
}

// anthropicSkillRoot returns the Skill root that evals.json file paths are
// relative to: the nearest directory holding SKILL.md above evals.json, or the
// parent of the directory containing evals.json.
func anthropicSkillRoot(evalsJSONPath string) string {
	evalsDir := filepath.Dir(evalsJSONPath)
	if abs, err := filepath.Abs(evalsDir); err == nil {
		evalsDir = abs
	}
	skillDir, _ := config.FindSkillDir(evalsDir)
	return skillDir
}

// convertAnthropicEvals converts evals to cases and reads the files each one
// lists. Files are not read for cases whose ID selected rejects, so a case the
// run will filter out cannot fail it; such cases are still returned, so the
// caller's filter reports matches as before. A nil selected reads all files.
func convertAnthropicEvals(evalsData anthropicEvals, skillDir string, selected func(caseID string) bool) ([]*config.CaseConfig, error) {
	root, err := os.OpenRoot(skillDir)
	if err != nil {
		return nil, fmt.Errorf("failed to open skill directory %s: %w", skillDir, err)
	}
	defer root.Close() //nolint:errcheck

	cases := make([]*config.CaseConfig, 0, len(evalsData.Evals))
	seen := make(map[int]bool, len(evalsData.Evals))
	for _, eval := range evalsData.Evals {
		caseCfg := convertEvalToCase(eval, evalsData.SkillName)
		cases = append(cases, caseCfg)
		if selected != nil && !selected(caseCfg.ID) {
			continue
		}
		if seen[eval.ID] {
			return nil, fmt.Errorf("duplicate eval ID %d: both entries map to %s", eval.ID, caseCfg.ID)
		}
		seen[eval.ID] = true
		files, err := readEvalFiles(eval, root)
		if err != nil {
			return nil, err
		}
		caseCfg.Context.Files = files
	}
	return cases, nil
}

// readEvalFiles reads the files an eval lists. skill-creator's evals.json
// paths are relative to the Skill root; reading through os.Root keeps every
// read inside it, symlinks included.
func readEvalFiles(eval anthropicEval, root *os.Root) (map[string]string, error) {
	if len(eval.Files) == 0 {
		return nil, nil
	}
	files := make(map[string]string, len(eval.Files))
	for _, f := range eval.Files {
		if !filepath.IsLocal(filepath.FromSlash(f)) {
			return nil, fmt.Errorf("eval %d: file %q must be a relative path inside the skill directory", eval.ID, f)
		}
		content, err := root.ReadFile(filepath.FromSlash(f))
		if err != nil {
			return nil, fmt.Errorf("eval %d: failed to read file %q: %w", eval.ID, f, err)
		}
		files[f] = string(content)
	}
	return files, nil
}

// convertEvalToCase converts an Anthropic eval entry to a skill-up CaseConfig.
// Its context files are filled in by convertAnthropicEvals.
func convertEvalToCase(eval anthropicEval, skillName string) *config.CaseConfig {
	caseID := importedCaseID(eval.ID)

	// Since expectations are natural language, use agent_judge
	judgeCfg := config.JudgeConfig{
		Type:     "agent_judge",
		Model:    "anthropic/claude-sonnet-4-6",
		Criteria: eval.Expectations,
	}

	return &config.CaseConfig{
		ID:          caseID,
		Title:       fmt.Sprintf("%s - %d", skillName, eval.ID),
		Description: eval.ExpectedOutput,
		Tag:         "functional_test",
		Input: config.Input{
			Prompt: eval.Prompt,
		},
		Expect: config.Expect{},
		Judge:  judgeCfg,
	}
}

// generateEvalConfig creates a basic EvalConfig for imported cases.
// outputDir is the directory where cases were written, used to compute
// case file paths relative to the skill root directory.
func generateEvalConfig(caseIDs []string, outputDir string) *config.EvalConfig {
	cfg := config.DefaultEvalConfig()

	// Resolve the relative prefix from skill root to the output directory.
	// The loader resolves case paths relative to the skill root (where SKILL.md lives),
	// so we need to compute the relative path from skill root to the output directory.
	relPrefix := computeOutputRelPrefix(outputDir)

	caseFiles := make([]string, len(caseIDs))
	for i, caseID := range caseIDs {
		// eval.yaml is a portable config consumed by the loader on any OS;
		// always use forward slashes for case paths regardless of the host.
		caseFiles[i] = path.Join(filepath.ToSlash(relPrefix), "cases", caseID+".yaml")
	}

	cfg.Cases.Files = caseFiles
	cfg.Skills = []config.SkillRef{
		{Source: localPathSkillSource, Path: currentDirectorySkill},
	}
	cfg.Judge.Type = "agent_judge"
	if cfg.Engine.Model.Provider != "" && cfg.Engine.Model.Name != "" {
		cfg.Judge.Model = cfg.Engine.Model.Provider + "/" + cfg.Engine.Model.Name
	}
	cfg.Judge.Criteria = []string{
		"Imported Anthropic eval cases define their own case-level criteria.",
	}
	cfg.Report.Formats = []string{"json", "html"}
	cfg.Report.Artifacts = []string{"transcript"}

	return cfg
}

func importedCaseID(evalID int) string {
	return fmt.Sprintf("case-%d", evalID)
}

// computeOutputRelPrefix determines the relative path prefix from the skill root
// to the output directory. It reuses config.FindSkillDir to walk upward from
// outputDir looking for SKILL.md. If found, it returns the relative path from
// skill root to outputDir; otherwise falls back to the basename of outputDir
// (e.g. "evals").
func computeOutputRelPrefix(outputDir string) string {
	absOut, err := filepath.Abs(outputDir)
	if err != nil {
		return filepath.Base(outputDir)
	}

	skillDir, fallback := config.FindSkillDir(absOut)
	if fallback {
		return filepath.Base(absOut)
	}

	rel, err := filepath.Rel(skillDir, absOut)
	if err != nil {
		return filepath.Base(absOut)
	}
	return rel
}
