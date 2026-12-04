package catalog

import (
	"reflect"
	"testing"
)

func TestCodexPickerModelsDropsClaudeOnlyModels(t *testing.T) {
	providers := map[string][]string{
		"gpt-6.2-sol":       {"codex"},
		"claude-sonnet-5-5": {"claude"},
		"claude-opus-5-5":   {"Claude "},
		"shared":            {"claude", "openai-compatibility"},
	}
	models := []map[string]any{
		{"id": "gpt-6.2-sol"}, {"id": "claude-sonnet-5-5"}, {"id": "claude-opus-5-5"}, {"id": "shared"}, {"id": "unknown"},
	}

	got := CodexPickerModels(models, func(id string) []string { return providers[id] })

	var ids []string
	for _, model := range got {
		ids = append(ids, model["id"].(string))
	}
	if want := []string{"gpt-6.2-sol", "shared", "unknown"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

func TestCodexPickerModelsWithoutProvidersKeepsEverything(t *testing.T) {
	models := []map[string]any{{"id": "claude-sonnet-5-5"}}
	if got := CodexPickerModels(models, nil); len(got) != 1 {
		t.Fatalf("got %v, want the list unchanged", got)
	}
}
