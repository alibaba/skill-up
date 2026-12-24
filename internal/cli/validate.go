package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/mcp"
)

var validateCmd = &cobra.Command{
	Use:   "validate [path to eval.yaml or skill directory]",
	Short: "Validate evaluation configuration and case files, or lint a skill's content with --skill",
	Long: `Validate evaluation configuration and case files, or lint a skill's content
with --skill.

The argument is a path to eval.yaml, or a skill directory, which resolves to
<directory>/evals/eval.yaml. run and list-cases accept the same two forms.
If no path is given, the current directory and its parents are searched for
SKILL.md together with evals/eval.yaml; the first match wins.

Examples:
  skill-up validate
  skill-up validate ./evals/eval.yaml
  skill-up validate ./my-skill          # loads ./my-skill/evals/eval.yaml
  skill-up validate --skill ./my-skill  # lints SKILL.md, not the eval config`,
	Args: usageOnError(cobra.MaximumNArgs(1)),
	RunE: func(cmd *cobra.Command, args []string) error {
		skillDir, _ := cmd.Flags().GetString("skill")
		if skillDir != "" {
			return runSkillContentCheck(cmd, args, skillDir)
		}

		strict, _ := cmd.Flags().GetBool("strict")
		if strict {
			return errors.New("--strict only applies to the --skill content check; eval config validation already fails on any error")
		}
		if uncited, _ := cmd.Flags().GetBool("uncited"); uncited {
			return errors.New("--uncited only applies to the --skill content check")
		}

		evalPath, err := resolveEvalPath(cmd.Context(), args)
		if err != nil {
			return err
		}

		loader := config.NewLoader(evalPath)
		result, err := loader.LoadAll()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		validator := config.NewValidator()
		if err := validator.ValidateAll(result); err != nil {
			return fmt.Errorf("validation failed: %w", err)
		}
		// engine.custom env resolution and validation are deferred by the
		// loader (the final engine name can be changed by --engine); run them
		// here so `validate` still checks the custom engine block.
		if err := config.ResolveCustomEngineConfig(result.Eval); err != nil {
			return fmt.Errorf("validation failed: %w", err)
		}
		if err := validateMockedFixtures(loader.SkillDir(), result); err != nil {
			return fmt.Errorf("validation failed: %w", err)
		}
		if err := validateRealServers(result); err != nil {
			return fmt.Errorf("validation failed: %w", err)
		}

		fmt.Printf("✓ eval.yaml is valid (loaded %d case(s))\n", len(result.Cases)) //nolint:forbidigo

		return nil
	},
}

func validateMockedFixtures(skillDir string, result *config.EvalResult) error {
	provisioner := mcp.Provisioner{SkillDir: skillDir}
	if err := provisioner.ValidateMockedFixtures(result.Eval.MCP); err != nil {
		return fmt.Errorf("eval: %w", err)
	}
	for _, c := range result.Cases {
		if err := provisioner.ValidateMockedFixtures(c.MCP); err != nil {
			return fmt.Errorf("case %s: %w", c.ID, err)
		}
	}
	return nil
}

// validateRealServers checks the real servers each case provisions at run
// time. A real server that every case replaces with a mocked one never runs,
// so it is not checked.
func validateRealServers(result *config.EvalResult) error {
	for _, c := range result.Cases {
		effective, err := config.MergeCaseMCP(result.Eval.MCP, c.MCP)
		if err != nil {
			return fmt.Errorf("case %s: %w", c.ID, err)
		}
		if err := mcp.ValidateRealServers(effective); err != nil {
			return fmt.Errorf("case %s: %w", c.ID, err)
		}
	}
	return nil
}

// runSkillContentCheck lints the skill rooted at skillDir: SKILL.md
// frontmatter and attachment paths the body cites that are missing, plus —
// with --uncited — attachment files on disk the body never reaches. It is a
// source-level check: it validates the directory as authored and does not see
// what a run actually installs after skills.include/skills.exclude filtering.
func runSkillContentCheck(cmd *cobra.Command, args []string, skillDir string) error {
	if len(args) > 0 {
		return errors.New("pass either --skill <dir> or a positional eval.yaml path or skill directory, not both")
	}

	var warnings []string
	if _, err := os.Stat(filepath.Join(skillDir, "SKILL.md")); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("skill check failed: %w", err)
		}
		// CheckSkillIntegrity stays silent for non-skill directories, but a
		// directory named explicitly via --skill must not fail silently.
		warnings = []string{skillDir + ": no SKILL.md found (not a skill directory)"}
	} else {
		warnings = config.CheckSkillIntegrity(skillDir)
		if uncited, _ := cmd.Flags().GetBool("uncited"); uncited {
			warnings = append(warnings, config.CheckSkillUncitedAttachments(skillDir)...)
		}
	}

	for _, warning := range warnings {
		logging.Warnf("skill integrity: %s", warning)
	}

	strict, _ := cmd.Flags().GetBool("strict")
	switch {
	case strict && len(warnings) > 0:
		return fmt.Errorf("skill integrity check failed with %d warning(s); run without --strict to tolerate them", len(warnings))
	case len(warnings) > 0:
		logging.Warnf("skill integrity: %d issue(s) found; re-run with --strict to fail on them", len(warnings))
	default:
		fmt.Printf("✓ skill content check passed (%s)\n", skillDir) //nolint:forbidigo
	}

	return nil
}

func init() {
	validateCmd.Flags().String("skill", "", "Lint the content integrity of the skill rooted at this directory (SKILL.md frontmatter, cited attachment paths) instead of validating an eval config")
	validateCmd.Flags().Bool("uncited", false, "With --skill, also report files under references/, assets/, scripts/ that SKILL.md never reaches (heuristic: a file a script loads through a computed path is reported too)")
	validateCmd.Flags().Bool("strict", false, "Fail when the --skill content check reports warnings")
}
