package judge

import (
	"path/filepath"
	"testing"
	"unicode/utf8"

	"github.com/alibaba/skill-up/internal/config"
)

func TestJudgeContextExcerptEndsOnCharacterBoundary(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		input    string
		maxBytes int
		want     string
	}{
		{"界x", 1, ""},
		{"abc界de", 3, "abc"},
		{"abc界de", 4, "abc"},
		{"abc界de", 5, "abc"},
		{"abc界de", 6, "abc界"},
		{"abc界de", 7, "abc界d"},
	} {
		cfg := &config.JudgeContextConfig{Profile: "minimal", Limits: &config.JudgeContextLimits{MaxBytes: tt.maxBytes}}
		mc, err := MaterializeJudgeContext(t.Context(), nil, cfg, Input{FinalMessage: tt.input}, filepath.Join(t.TempDir(), "run"))
		if err != nil {
			t.Fatal(err)
		}
		got := mc.Materials[0].InlineContent
		if got != tt.want || !utf8.ValidString(got) {
			t.Errorf("%q with max_bytes %d: excerpt = %q, want %q", tt.input, tt.maxBytes, got, tt.want)
		}
		if !mc.Materials[0].Truncated {
			t.Errorf("%q with max_bytes %d: excerpt not marked truncated", tt.input, tt.maxBytes)
		}
		if !utf8.ValidString(buildJudgePrompt(t.Context(), []string{"check response"}, mc)) {
			t.Errorf("%q with max_bytes %d: judge prompt is not valid UTF-8", tt.input, tt.maxBytes)
		}
	}
}
