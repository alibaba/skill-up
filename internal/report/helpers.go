// Package report — helpers.go provides shared utility functions
// used across report writers.
package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/alibaba/skill-up/internal/redact"
)

// writeJSONFile marshals v as indented JSON and writes it to path.
// desc is a human-readable label used in error messages (e.g. "grading json").
func writeJSONFile(path string, v any, desc string) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", desc, err)
	}
	data = append(data, '\n')

	if err := os.WriteFile(path, redact.Bytes(data), filePerm); err != nil {
		return fmt.Errorf("write %s %s: %w", desc, path, err)
	}
	return nil
}

// writeToOutput opens path for writing or falls back to stdout when path is empty.
func writeToOutput(path, desc string, fn func(w io.Writer) error) (err error) {
	var buffer bytes.Buffer
	if err := fn(&buffer); err != nil {
		return err
	}
	data := redact.Bytes(buffer.Bytes())
	if path == "" {
		_, err := os.Stdout.Write(data)
		return err
	}

	f, ferr := os.Create(path)
	if ferr != nil {
		return fmt.Errorf("create %s file: %w", desc, ferr)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close %s file: %w", desc, cerr)
		}
	}()

	_, err = f.Write(data)
	return err
}
