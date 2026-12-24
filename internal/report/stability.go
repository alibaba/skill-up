// Package report — stability.go persists the per-case trial counts that one
// --iteration command collected, so later tooling can read them from disk.
package report

import (
	"fmt"
	"os"
	"path/filepath"
)

// StabilitySchemaVersion identifies the stability.json document shape.
const StabilitySchemaVersion = "v1alpha1"

// StabilitySummary holds the per-case counts for one command's samples.
type StabilitySummary struct {
	SchemaVersion string          `json:"schema_version"`
	SkillName     string          `json:"skill_name"`
	Iterations    int             `json:"iterations"`
	Cases         []StabilityCase `json:"cases"`
}

// StabilityCase holds one case's PASS count (k) out of its trials (n), plus
// the full status distribution the trials were counted from.
type StabilityCase struct {
	CaseID       string         `json:"case_id"`
	Passes       int            `json:"passes"`
	Trials       int            `json:"trials"`
	StatusCounts map[string]int `json:"status_counts"`
}

// WriteStability writes stability.json into rootDir, the workspace root that
// holds the iteration-N directories of the same command.
func WriteStability(rootDir string, summary *StabilitySummary) error {
	path := filepath.Join(rootDir, "stability.json")
	if err := writeJSONFile(path, summary, "stability json"); err != nil {
		return fmt.Errorf("write stability.json: %w", err)
	}
	return nil
}

// RemoveStability removes any existing stability.json regular file from rootDir
// so a reused workspace does not retain a stale summary from an earlier
// command, while leaving any directory named stability.json untouched.
func RemoveStability(rootDir string) error {
	path := filepath.Join(rootDir, "stability.json")
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat stability.json: %w", err)
	}
	if info.IsDir() {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stability.json: %w", err)
	}
	return nil
}
