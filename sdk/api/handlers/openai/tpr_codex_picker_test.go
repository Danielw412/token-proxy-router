package openai

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	tprcatalog "github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/catalog"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestTPRCodexPickerLeavesOutClaudeModels(t *testing.T) {
	tprcatalog.HideClaudeFromCodex = true
	defer func() { tprcatalog.HideClaudeFromCodex = false }()

	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient("tpr-picker-claude", "claude", []*registry.ModelInfo{{ID: "tpr-picker-claude-model"}})
	modelRegistry.RegisterClient("tpr-picker-codex", "codex", []*registry.ModelInfo{{ID: "tpr-picker-codex-model"}})
	t.Cleanup(func() {
		modelRegistry.UnregisterClient("tpr-picker-claude")
		modelRegistry.UnregisterClient("tpr-picker-codex")
	})
	handler := NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(&config.SDKConfig{}, auth.NewManager(nil, nil, nil)))

	listed := map[string]bool{}
	for _, entry := range handler.codexClientModelsResponse("0.169.0")["models"].([]map[string]any) {
		slug, _ := entry["slug"].(string)
		listed[slug] = true
	}
	if listed["tpr-picker-claude-model"] {
		t.Error("Codex's picker lists a model only Claude accounts serve")
	}
	if !listed["tpr-picker-codex-model"] {
		t.Error("Codex's picker is missing a Codex model")
	}
}
