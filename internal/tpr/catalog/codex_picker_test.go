package catalog

import (
	"reflect"
	"testing"
)

func TestCodexPickerModelsDropsClaudeOnlyModels(t *testing.T) {
	HideClaudeFromCodex = true
	defer func() { HideClaudeFromCodex = false }()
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

func TestCodexPickerModelsKeepsEverythingWhenOffOrWithoutProviders(t *testing.T) {
	models := []map[string]any{{"id": "claude-sonnet-5-5"}}
	claude := func(string) []string { return []string{"claude"} }
	if got := CodexPickerModels(models, claude); len(got) != 1 {
		t.Fatalf("off: got %v, want the list unchanged", got)
	}
	HideClaudeFromCodex = true
	defer func() { HideClaudeFromCodex = false }()
	if got := CodexPickerModels(models, nil); len(got) != 1 {
		t.Fatalf("no providers: got %v, want the list unchanged", got)
	}
}
