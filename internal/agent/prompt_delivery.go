package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/platform"
	"github.com/alibaba/skill-up/internal/redact"
)

const (
	defaultPromptInlineMaxBytes = 32 * 1024
	envPromptInlineMaxBytes     = "SKILL_UP_PROMPT_INLINE_MAX_BYTES"
	promptDeliveryModeInline    = "inline"
	promptDeliveryModeFile      = "file"
)

// PromptDeliveryMetadata records how an agent prompt was delivered.
type PromptDeliveryMetadata struct {
	Mode           string `json:"mode"`
	PromptBytes    int    `json:"prompt_bytes"`
	InlineMaxBytes int    `json:"inline_max_bytes"`
	PromptPath     string `json:"prompt_path,omitempty"`
	RuntimePath    string `json:"runtime_path,omitempty"`
}

type promptCommandBuilder struct {
	Inline    func(string) string
	StdinFile func(string) string
	// InlineSize optionally reports the byte size of the inline command.
	// When nil, deliverPrompt compares len(instruction) with the threshold.
	InlineSize func(string) int
}

func (r *SessionResult) recordPromptDelivery(delivery *PromptDeliveryMetadata) {
	r.PromptDelivery = delivery
	if delivery == nil || delivery.RuntimePath == "" {
		return
	}
	if r.Artifacts == nil {
		r.Artifacts = &SessionArtifacts{}
	}
	r.Artifacts.GeneratedFileSources = append(r.Artifacts.GeneratedFileSources, delivery.RuntimePath)
}

func deliverPrompt(ctx context.Context, rt Runtime, opts ExecOptions, instruction string, builder promptCommandBuilder) (string, *PromptDeliveryMetadata, error) {
	threshold := promptInlineMaxBytes()
	// MSYS2 bash can truncate quoted argv near 8 KiB when launched by a
	// native Windows process. Keep prompt contents out of that command line,
	// regardless of a configured inline threshold or the host OS.
	if rt != nil && rt.Shell().GOOS == platform.GOOSWindows {
		threshold = 0
	}
	promptBytes := len([]byte(instruction))
	meta := &PromptDeliveryMetadata{
		Mode:           promptDeliveryModeInline,
		PromptBytes:    promptBytes,
		InlineMaxBytes: threshold,
	}
	if builder.Inline == nil {
		return "", meta, errors.New("prompt delivery requires inline command builder")
	}
	inlineBytes := promptBytes
	if builder.InlineSize != nil {
		inlineBytes = builder.InlineSize(instruction)
	}
	if inlineBytes <= threshold {
		return builder.Inline(instruction), meta, nil
	}
	if builder.StdinFile == nil {
		return "", meta, fmt.Errorf("prompt delivery requires stdin file command builder for %d-byte prompt above %d-byte inline threshold", promptBytes, threshold)
	}
	if rt == nil {
		return "", meta, errors.New("prompt delivery requires runtime for file mode")
	}

	runtimePath := filepath.Join(rt.Workspace(), ".skill-up", "prompts", "prompt.txt")
	if err := persistRuntimeArtifact(ctx, rt, runtimePath, instruction); err != nil {
		return "", nil, fmt.Errorf("deliver prompt file: %w", err)
	}
	hostPath, err := mirrorPromptArtifact(opts.ArtifactDir, instruction)
	if err != nil {
		return "", nil, err
	}
	meta.Mode = promptDeliveryModeFile
	meta.PromptPath = hostPath
	meta.RuntimePath = runtimePath
	logging.InfoContextf(ctx, "prompt delivery mode=file bytes=%d threshold=%d", meta.PromptBytes, threshold)
	return builder.StdinFile(runtimePath), meta, nil
}

func promptInlineMaxBytes() int {
	raw := os.Getenv(envPromptInlineMaxBytes)
	if raw == "" {
		return defaultPromptInlineMaxBytes
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return defaultPromptInlineMaxBytes
	}
	return n
}

func mirrorPromptArtifact(artifactDir, instruction string) (string, error) {
	if artifactDir == "" {
		return "", nil
	}
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		return "", fmt.Errorf("create prompt artifact dir: %w", err)
	}
	path := filepath.Join(artifactDir, "prompt.txt")
	if err := os.WriteFile(path, redact.Bytes([]byte(instruction)), 0o600); err != nil {
		return "", fmt.Errorf("write prompt artifact: %w", err)
	}
	return path, nil
}
