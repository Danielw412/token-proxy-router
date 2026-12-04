package openai

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	tprcatalog "github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/catalog"
)

// tprHideClaudeFromCodex keeps the Claude pool's models out of the catalog
// Codex's model picker loads from the hub. Upstream lists them so Codex can
// call Claude through the proxy; TPR keeps the two pools apart. The tests in
// this package turn it off so upstream's catalog tests keep their coverage.
var tprHideClaudeFromCodex = true

func tprCodexPickerModels(models []map[string]any, modelRegistry *registry.ModelRegistry) []map[string]any {
	if !tprHideClaudeFromCodex {
		return models
	}
	return tprcatalog.CodexPickerModels(models, modelRegistry.GetModelProviders)
}
