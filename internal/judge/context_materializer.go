package judge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alibaba/skill-up/internal/config"
	"github.com/alibaba/skill-up/internal/logging"
	"github.com/alibaba/skill-up/internal/runtime"
	"github.com/alibaba/skill-up/pkg/transcript"
)

const (
	judgeContextProfileMinimal  = "minimal"
	judgeContextProfileStandard = "standard"

	judgeContextModeInclude  = "include"
	judgeContextModeOmit     = "omit"
	judgeContextModeTruncate = "truncate"
	judgeContextModeFileRef  = "file_ref"

	judgeContextGeneratedOmit    = "omit"
	judgeContextGeneratedIndex   = "index"
	judgeContextGeneratedInclude = "include"

	defaultJudgeContextMaxBytes = 64 * 1024
	judgeContextArtifactDir     = "judge/context"
)

// MaterializedContext describes the files and inline previews made available
// to an agent_judge invocation.
type MaterializedContext struct {
	Dir        string
	RuntimeDir string
	Manifest   ContextManifest
	Materials  []ContextMaterial
}

// ContextManifest is persisted as manifest.json and copied into reports.
type ContextManifest struct {
	Profile         string                    `json:"profile"`
	MaterializedDir string                    `json:"materialized_dir,omitempty"`
	RuntimeDir      string                    `json:"runtime_dir,omitempty"`
	Materials       []ContextMaterialManifest `json:"materials"`
}

// ContextMaterialManifest records one material's delivery decision.
type ContextMaterialManifest struct {
	Key           string `json:"key"`
	Label         string `json:"label,omitempty"`
	Mode          string `json:"mode"`
	Path          string `json:"path,omitempty"`
	Bytes         int    `json:"bytes"`
	OriginalBytes int    `json:"original_bytes,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
}

// ContextMaterial is a prompt-facing material entry.
type ContextMaterial struct {
	ContextMaterialManifest

	InlineContent string `json:"-"`
	RuntimePath   string `json:"-"`
	// FileLineLimit is the number of lines kept when the file at RuntimePath
	// was itself cut, and 0 when that file is complete.
	FileLineLimit int `json:"-"`
}

type effectiveJudgeContext struct {
	profile               string
	finalMessageMode      string
	transcriptMode        string
	workspaceDiffMode     string
	generatedFilesMode    string
	maxBytes              int
	transcriptMaxTurns    int
	workspaceDiffMaxLines int
	attachments           []config.JudgeContextAttachment
}

// MaterializeJudgeContext writes agent_judge materials to disk and uploads
// readable copies into the runtime workspace.
func MaterializeJudgeContext(ctx context.Context, rt runtime.Runtime, cfg *config.JudgeContextConfig, in Input, artifactDir string) (*MaterializedContext, error) {
	effective := resolveJudgeContext(cfg)
	hostDir, err := judgeContextHostDir(artifactDir)
	if err != nil {
		return nil, err
	}
	if err := os.RemoveAll(hostDir); err != nil {
		return nil, fmt.Errorf("clear judge context dir: %w", err)
	}
	if err := os.MkdirAll(hostDir, 0o755); err != nil {
		return nil, fmt.Errorf("create judge context dir: %w", err)
	}

	runtimeDir := ".skill-up/judge/context"
	if rt != nil && strings.TrimSpace(rt.Workspace()) != "" {
		runtimeDir = filepath.Join(rt.Workspace(), runtimeDir)
	}
	mc := &MaterializedContext{
		Dir:        hostDir,
		RuntimeDir: runtimeDir,
		Manifest: ContextManifest{
			Profile:         effective.profile,
			MaterializedDir: contextArchiveDir(in),
		},
	}

	if err := materializeText(ctx, rt, mc, "final_message", "final_message.txt", in.FinalMessage, effective.finalMessageMode, effective.maxBytes); err != nil {
		return nil, err
	}
	transcriptJSON, err := marshalTranscript(in.Transcript, effective.transcriptMaxTurns)
	if err != nil {
		return nil, err
	}
	if err := materializeText(ctx, rt, mc, "transcript", "transcript.json", transcriptJSON, effective.transcriptMode, effective.maxBytes); err != nil {
		return nil, err
	}
	if err := materializeWorkspaceDiff(ctx, rt, mc, in.WorkspaceDiff, effective); err != nil {
		return nil, err
	}
	if err := materializeGeneratedFiles(ctx, rt, mc, in.GeneratedFiles, effective.generatedFilesMode, effective.maxBytes); err != nil {
		return nil, err
	}
	if err := materializeAttachments(ctx, rt, mc, effective.attachments, in); err != nil {
		return nil, err
	}

	manifestPath := filepath.Join(hostDir, "manifest.json")
	data, err := json.MarshalIndent(mc.Manifest, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal judge context manifest: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		return nil, fmt.Errorf("write judge context manifest: %w", err)
	}
	if err := uploadRuntimeFile(ctx, rt, manifestPath, filepath.Join(runtimeDir, "manifest.json")); err != nil {
		return nil, err
	}

	logging.InfoContextf(ctx, "judge context materialized profile=%s dir=%s", effective.profile, hostDir)
	return mc, nil
}

func contextArchiveDir(in Input) string {
	if in.ContextArtifactDir != "" {
		return in.ContextArtifactDir
	}
	return judgeContextArtifactDir
}

func resolveJudgeContext(cfg *config.JudgeContextConfig) effectiveJudgeContext {
	profile := judgeContextProfileStandard
	if cfg != nil && cfg.Profile != "" {
		profile = cfg.Profile
	}
	effective := effectiveJudgeContext{
		profile:               profile,
		maxBytes:              defaultJudgeContextMaxBytes,
		generatedFilesMode:    judgeContextGeneratedIndex,
		workspaceDiffMaxLines: 0,
	}
	switch profile {
	case judgeContextProfileMinimal:
		effective.finalMessageMode = judgeContextModeTruncate
		effective.transcriptMode = judgeContextModeOmit
		effective.workspaceDiffMode = judgeContextModeOmit
		effective.generatedFilesMode = judgeContextGeneratedOmit
	default:
		effective.finalMessageMode = judgeContextModeInclude
		effective.transcriptMode = judgeContextModeFileRef
		effective.workspaceDiffMode = judgeContextModeFileRef
	}
	if cfg == nil {
		return effective
	}
	if cfg.FinalMessage != "" {
		effective.finalMessageMode = cfg.FinalMessage
	}
	if cfg.Transcript != "" {
		effective.transcriptMode = cfg.Transcript
	}
	if cfg.WorkspaceDiff != "" {
		effective.workspaceDiffMode = cfg.WorkspaceDiff
	}
	if cfg.GeneratedFiles != "" {
		effective.generatedFilesMode = cfg.GeneratedFiles
	}
	if cfg.Limits != nil {
		if cfg.Limits.MaxBytes > 0 {
			effective.maxBytes = cfg.Limits.MaxBytes
		}
		effective.transcriptMaxTurns = cfg.Limits.TranscriptMaxTurns
		effective.workspaceDiffMaxLines = cfg.Limits.WorkspaceDiffMaxLines
	}
	effective.attachments = append([]config.JudgeContextAttachment(nil), cfg.Attachments...)
	return effective
}

func judgeContextHostDir(artifactDir string) (string, error) {
	if artifactDir == "" {
		// MkdirTemp honors TMPDIR, which may itself be relative; normalize the
		// result so MaterializedContext.Dir is absolute in every branch.
		dir, err := os.MkdirTemp("", "skill-up-judge-context-*")
		if err != nil {
			return "", err
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
		return abs, nil
	}
	// Normalize here so MaterializedContext.Dir is absolute regardless of
	// whether --output-dir was given as a relative path. Downstream writes
	// must not depend on the process working directory.
	return filepath.Abs(filepath.Join(filepath.Dir(artifactDir), "context"))
}

func materializeText(ctx context.Context, rt runtime.Runtime, mc *MaterializedContext, key, fileName, content, mode string, maxBytes int) error {
	if mode == "" {
		mode = judgeContextModeFileRef
	}
	material := ContextMaterial{
		ContextMaterialManifest: ContextMaterialManifest{
			Key:           key,
			Mode:          mode,
			Bytes:         len([]byte(content)),
			OriginalBytes: len([]byte(content)),
		},
	}
	if strings.TrimSpace(content) == "" && mode != judgeContextModeOmit {
		mode = judgeContextModeOmit
		material.Mode = mode
	}
	if mode == judgeContextModeOmit {
		material.Bytes = 0
		material.OriginalBytes = 0
		mc.Manifest.Materials = append(mc.Manifest.Materials, material.ContextMaterialManifest)
		return nil
	}

	if mode == judgeContextModeInclude && len([]byte(content)) > maxBytes {
		mode = judgeContextModeFileRef
		material.Mode = mode
	}
	runtimePath, manifestPath, err := writeMaterialFile(ctx, rt, mc, fileName, content)
	if err != nil {
		return err
	}
	material.Path = manifestPath
	material.RuntimePath = runtimePath
	switch mode {
	case judgeContextModeInclude:
		material.InlineContent = content
	case judgeContextModeTruncate:
		material.InlineContent = truncateBytes(content, maxBytes)
		material.Bytes = len([]byte(material.InlineContent))
		material.Truncated = material.Bytes < material.OriginalBytes
	case judgeContextModeFileRef:
	default:
		return fmt.Errorf("unsupported judge context mode %q for %s", mode, key)
	}
	mc.Manifest.Materials = append(mc.Manifest.Materials, material.ContextMaterialManifest)
	mc.Materials = append(mc.Materials, material)
	return nil
}

func materializeWorkspaceDiff(ctx context.Context, rt runtime.Runtime, mc *MaterializedContext, diff string, effective effectiveJudgeContext) error {
	limited := limitLines(diff, effective.workspaceDiffMaxLines)
	if err := materializeText(ctx, rt, mc, "workspace_diff", "workspace.diff", limited, effective.workspaceDiffMode, effective.maxBytes); err != nil {
		return err
	}
	manifest := &mc.Manifest.Materials[len(mc.Manifest.Materials)-1]
	if len(limited) == len(diff) || manifest.Mode == judgeContextModeOmit {
		return nil
	}
	manifest.OriginalBytes = len(diff)
	manifest.Truncated = true
	material := &mc.Materials[len(mc.Materials)-1]
	material.ContextMaterialManifest = *manifest
	material.FileLineLimit = effective.workspaceDiffMaxLines
	return nil
}

func writeMaterialFile(ctx context.Context, rt runtime.Runtime, mc *MaterializedContext, fileName, content string) (runtimePath string, manifestPath string, err error) {
	safeName, err := safeMaterialRelPath(fileName)
	if err != nil {
		return "", "", err
	}
	hostPath, err := safeMaterialHostPath(mc.Dir, safeName)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(hostPath), 0o755); err != nil {
		return "", "", fmt.Errorf("create material dir: %w", err)
	}
	// #nosec G703 -- hostPath is constrained by safeMaterialRelPath and safeMaterialHostPath to stay under mc.Dir.
	if err := os.WriteFile(hostPath, []byte(content), 0o600); err != nil {
		return "", "", fmt.Errorf("write material %s: %w", fileName, err)
	}
	runtimePath = materialRuntimePath(mc, safeName)
	if err := uploadRuntimeFile(ctx, rt, hostPath, runtimePath); err != nil {
		return "", "", err
	}
	return runtimePath, materialManifestPath(mc, safeName), nil
}

func copyMaterialFile(ctx context.Context, rt runtime.Runtime, mc *MaterializedContext, fileName, sourcePath string) (runtimePath string, manifestPath string, bytes int, err error) {
	safeName, err := safeMaterialRelPath(fileName)
	if err != nil {
		return "", "", 0, err
	}
	hostPath, err := safeMaterialHostPath(mc.Dir, safeName)
	if err != nil {
		return "", "", 0, err
	}
	if err := os.MkdirAll(filepath.Dir(hostPath), 0o755); err != nil {
		return "", "", 0, fmt.Errorf("create material dir: %w", err)
	}
	// #nosec G304 -- sourcePath is resolved by resolveAttachmentPath to stay within skill/workspace roots.
	src, err := os.Open(sourcePath)
	if err != nil {
		return "", "", 0, fmt.Errorf("read judge context attachment %q: %w", sourcePath, err)
	}
	// #nosec G304 -- hostPath is constrained by safeMaterialRelPath and safeMaterialHostPath to stay under mc.Dir.
	dst, err := os.OpenFile(hostPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		if closeErr := src.Close(); closeErr != nil {
			return "", "", 0, fmt.Errorf("close judge context attachment %q: %w", sourcePath, closeErr)
		}
		return "", "", 0, fmt.Errorf("write material %s: %w", fileName, err)
	}
	copied, copyErr := io.Copy(dst, src)
	dstCloseErr := dst.Close()
	srcCloseErr := src.Close()
	if copyErr != nil {
		return "", "", 0, fmt.Errorf("copy material %s: %w", fileName, copyErr)
	}
	if dstCloseErr != nil {
		return "", "", 0, fmt.Errorf("close material %s: %w", fileName, dstCloseErr)
	}
	if srcCloseErr != nil {
		return "", "", 0, fmt.Errorf("close judge context attachment %q: %w", sourcePath, srcCloseErr)
	}
	if copied > int64(^uint(0)>>1) {
		return "", "", 0, fmt.Errorf("material %s is too large", fileName)
	}
	runtimePath = materialRuntimePath(mc, safeName)
	if err := uploadRuntimeFile(ctx, rt, hostPath, runtimePath); err != nil {
		return "", "", 0, err
	}
	return runtimePath, materialManifestPath(mc, safeName), int(copied), nil
}

func materialRuntimePath(mc *MaterializedContext, safeName string) string {
	return filepath.Join(mc.RuntimeDir, filepath.ToSlash(safeName))
}

func materialManifestPath(mc *MaterializedContext, safeName string) string {
	return pathpkg.Join(mc.Manifest.MaterializedDir, filepath.ToSlash(safeName))
}

func safeMaterialRelPath(fileName string) (string, error) {
	if fileName == "" || filepath.IsAbs(fileName) {
		return "", fmt.Errorf("invalid judge context material path %q", fileName)
	}
	clean := filepath.Clean(fileName)
	if clean == "." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || clean == ".." {
		return "", fmt.Errorf("invalid judge context material path %q", fileName)
	}
	return clean, nil
}

// safeMaterialHostPath joins rel under root and rejects paths that escape it.
// root must be absolute; judgeContextHostDir normalizes it at the source.
func safeMaterialHostPath(root, rel string) (string, error) {
	hostPath := filepath.Join(root, rel)
	cleanRoot := filepath.Clean(root)
	cleanHostPath := filepath.Clean(hostPath)
	if !isWithin(cleanHostPath, cleanRoot) {
		return "", fmt.Errorf("judge context material path escapes context dir: %q", rel)
	}
	return cleanHostPath, nil
}

func uploadRuntimeFile(ctx context.Context, rt runtime.Runtime, hostPath, runtimePath string) error {
	if rt == nil {
		return nil
	}
	if err := rt.UploadFile(ctx, hostPath, runtimePath); err != nil {
		return fmt.Errorf("upload judge context file %s: %w", filepath.Base(hostPath), err)
	}
	return nil
}

func materializeGeneratedFiles(ctx context.Context, rt runtime.Runtime, mc *MaterializedContext, files []string, mode string, maxBytes int) error {
	if mode == "" {
		mode = judgeContextGeneratedIndex
	}
	if mode == judgeContextGeneratedOmit || len(files) == 0 {
		mc.Manifest.Materials = append(mc.Manifest.Materials, ContextMaterialManifest{
			Key:  "generated_files",
			Mode: judgeContextGeneratedOmit,
		})
		return nil
	}
	content := strings.Join(files, "\n")
	if content != "" {
		content += "\n"
	}
	textMode := judgeContextModeFileRef
	if mode == judgeContextGeneratedInclude && len([]byte(content)) <= maxBytes {
		textMode = judgeContextModeInclude
	}
	return materializeText(ctx, rt, mc, "generated_files", "generated_files.txt", content, textMode, maxBytes)
}

func materializeAttachments(ctx context.Context, rt runtime.Runtime, mc *MaterializedContext, attachments []config.JudgeContextAttachment, in Input) error {
	if len(attachments) == 0 {
		return nil
	}
	for i, attachment := range attachments {
		src, err := resolveAttachmentPath(attachment.Path, in)
		if err != nil {
			return err
		}
		label := attachment.Label
		if label == "" {
			label = strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
		}
		name := fmt.Sprintf("%02d-%s%s", i+1, safeMaterialName(label), filepath.Ext(src))
		runtimePath, manifestPath, bytes, err := copyMaterialFile(ctx, rt, mc, filepath.Join("attachments", name), src)
		if err != nil {
			return err
		}
		material := ContextMaterial{
			ContextMaterialManifest: ContextMaterialManifest{
				Key:           "attachment",
				Label:         label,
				Mode:          judgeContextModeFileRef,
				Path:          manifestPath,
				Bytes:         bytes,
				OriginalBytes: bytes,
			},
			RuntimePath: runtimePath,
		}
		mc.Manifest.Materials = append(mc.Manifest.Materials, material.ContextMaterialManifest)
		mc.Materials = append(mc.Materials, material)
	}
	return nil
}

func resolveAttachmentPath(raw string, in Input) (string, error) {
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(in.SkillDir, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve judge context attachment %q: %w", raw, err)
	}
	for _, root := range []string{in.SkillDir, in.WorkspacePath} {
		if root == "" {
			continue
		}
		if isWithin(abs, root) {
			return abs, nil
		}
	}
	if in.SkillDir == "" && in.WorkspacePath == "" {
		return abs, nil
	}
	return "", fmt.Errorf("judge context attachment %q must stay within skill_dir or workspace", raw)
}

func isWithin(path, root string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func marshalTranscript(trans transcript.Transcript, maxTurns int) (string, error) {
	if len(trans) == 0 {
		return "", nil
	}
	if maxTurns > 0 && len(trans) > maxTurns {
		trans = trans[len(trans)-maxTurns:]
	}
	data, err := json.MarshalIndent(trans, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal transcript: %w", err)
	}
	return string(data), nil
}

func limitLines(s string, maxLines int) string {
	if maxLines <= 0 || s == "" {
		return s
	}
	lines := strings.SplitAfter(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	return strings.Join(lines[:maxLines], "")
}

// truncateBytes cuts s to at most maxBytes without splitting a UTF-8
// character, which the judge prompt would otherwise show as U+FFFD.
func truncateBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func safeMaterialName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if name == "" {
		return "attachment"
	}
	return name
}
