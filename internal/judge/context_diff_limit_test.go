package judge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/skill-up/internal/config"
)

func TestMaterializeJudgeContext_WorkspaceDiffLineLimit(t *testing.T) {
	t.Parallel()
	const (
		diff       = "+one\n+two\n+three\n+four\n"
		firstTwo   = "+one\n+two\n"
		tableNote  = "truncated to the first 2 lines, in the file at path too; later lines are not available"
		inlineNote = "The text below is truncated. The file at the path above holds only the first 2 lines; later lines are not available."
	)
	for _, tt := range []struct {
		name       string
		mode       string
		maxLines   int
		maxBytes   int
		wantMode   string
		wantFile   string
		wantInline string
		wantBytes  int
		wantCut    bool
	}{
		{name: "file_ref", mode: "file_ref", maxLines: 2, wantMode: "file_ref", wantFile: firstTwo, wantBytes: len(firstTwo), wantCut: true},
		{name: "include", mode: "include", maxLines: 2, wantMode: "include", wantFile: firstTwo, wantInline: firstTwo, wantBytes: len(firstTwo), wantCut: true},
		{name: "include downgraded to file_ref", mode: "include", maxLines: 2, maxBytes: 6, wantMode: "file_ref", wantFile: firstTwo, wantBytes: len(firstTwo), wantCut: true},
		{name: "truncate cuts the excerpt further", mode: "truncate", maxLines: 2, maxBytes: 6, wantMode: "truncate", wantFile: firstTwo, wantInline: "+one\n+", wantBytes: 6, wantCut: true},
		{name: "diff exactly at the limit", mode: "include", maxLines: 4, wantMode: "include", wantFile: diff, wantInline: diff, wantBytes: len(diff)},
		{name: "no limit", mode: "include", wantMode: "include", wantFile: diff, wantInline: diff, wantBytes: len(diff)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mc, err := MaterializeJudgeContext(t.Context(), nil, &config.JudgeContextConfig{
				WorkspaceDiff: tt.mode,
				Limits:        &config.JudgeContextLimits{MaxBytes: tt.maxBytes, WorkspaceDiffMaxLines: tt.maxLines},
			}, Input{WorkspaceDiff: diff}, filepath.Join(t.TempDir(), "run"))
			if err != nil {
				t.Fatal(err)
			}

			want := ContextMaterialManifest{
				Key:           "workspace_diff",
				Mode:          tt.wantMode,
				Path:          "judge/context/workspace.diff",
				Bytes:         tt.wantBytes,
				OriginalBytes: len(diff),
				Truncated:     tt.wantCut,
			}
			if got := readWorkspaceDiffManifest(t, mc.Dir); got != want {
				t.Errorf("manifest.json entry = %+v, want %+v", got, want)
			}
			if len(mc.Materials) != 1 || mc.Materials[0].ContextMaterialManifest != want || mc.Materials[0].InlineContent != tt.wantInline {
				t.Errorf("materials = %+v, want one with manifest %+v and inline content %q", mc.Materials, want, tt.wantInline)
			}
			file, err := os.ReadFile(filepath.Join(mc.Dir, "workspace.diff"))
			if err != nil {
				t.Fatal(err)
			}
			if string(file) != tt.wantFile {
				t.Errorf("workspace.diff = %q, want %q", file, tt.wantFile)
			}

			prompt := buildJudgePrompt(t.Context(), []string{"check the change"}, mc)
			if got := strings.Contains(prompt, tableNote); got != tt.wantCut {
				t.Errorf("prompt has table note = %t, want %t:\n%s", got, tt.wantCut, prompt)
			}
			if got, want := strings.Contains(prompt, inlineNote), tt.wantCut && tt.wantInline != ""; got != want {
				t.Errorf("prompt has inline note = %t, want %t:\n%s", got, want, prompt)
			}
			for _, claim := range []string{"full text is at path", "read the full file"} {
				if strings.Contains(prompt, claim) {
					t.Errorf("prompt points the judge to a fuller file with %q:\n%s", claim, prompt)
				}
			}
		})
	}
}

func readWorkspaceDiffManifest(t *testing.T, dir string) ContextMaterialManifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest ContextManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, material := range manifest.Materials {
		if material.Key == "workspace_diff" {
			return material
		}
	}
	t.Fatalf("workspace_diff not found in %s", data)
	return ContextMaterialManifest{}
}
