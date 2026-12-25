package thinking

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody/reqbodytest"
)

// TestTPRSettingsReadTheSame compares what is read from a whole body with the
// shortcuts off and on, and from the stand-in the handlers use.
func TestTPRSettingsReadTheSame(t *testing.T) {
	formats := []string{"claude", "openai", "openai-response", "codex", "xai", "gemini", "antigravity", "interactions", "kimi", "other"}
	found := map[string]int{}
	for _, body := range append(reqbodytest.Bodies(), reqbodytest.Settings()...) {
		raw := []byte(body)
		small := reqbody.Settings(raw)
		for _, format := range formats {
			enable := reqbody.Disable()
			summary := ExtractSummaryConfig(raw, format)
			effort := ExtractReasoningEffort(raw, format, "m")
			translated := ExtractTranslatedReasoningEffort(raw, format)
			enable()
			if got := ExtractSummaryConfig(raw, format); got != summary {
				t.Errorf("%s: summary = %+v, want %+v\n%.300s", format, got, summary, body)
			}
			if got := ExtractReasoningEffort(small, format, "m"); got != effort {
				t.Errorf("%s: effort = %q, want %q\n%.300s", format, got, effort, body)
			}
			if got := ExtractTranslatedReasoningEffort(small, format); got != translated {
				t.Errorf("%s: translated effort = %q, want %q\n%.300s", format, got, translated, body)
			}
			if summary != (SummaryConfig{}) {
				found["summary "+format]++
			}
			if effort != "" {
				found["effort "+format]++
			}
		}
	}
	for _, format := range []string{"claude", "openai", "openai-response", "codex"} {
		if found["summary "+format] == 0 || found["effort "+format] == 0 {
			t.Errorf("no body has a summary and an effort for %s: %v", format, found)
		}
	}
}
