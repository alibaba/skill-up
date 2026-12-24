// Command redact-artifacts sanitizes CI upload paths before publication.
package main

import (
	"fmt"
	"os"

	"github.com/alibaba/skill-up/internal/redact"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: redact-artifacts PATH [PATH ...]")
		os.Exit(1)
	}
	for _, path := range os.Args[1:] {
		if err := redact.Tree(path); err != nil {
			fmt.Fprintln(os.Stderr, redact.Text(fmt.Sprintf("artifact sanitization failed: %v", err)))
			os.Exit(1)
		}
	}
}
