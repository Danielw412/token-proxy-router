package catalog

import "strings"

// CodexPickerModels drops the models only Claude accounts serve from the list
// the hub sends Codex's model picker.
//
// tpr connect points Codex's model_catalog_url at the hub, and upstream fills
// that catalog from every provider, so without this the Claude pool's models
// show up in Codex. A model with no known provider, or one any other provider
// also serves, stays listed.
func CodexPickerModels(models []map[string]any, providersForModel func(string) []string) []map[string]any {
	if providersForModel == nil {
		return models
	}
	out := make([]map[string]any, 0, len(models))
	for _, model := range models {
		id, _ := model["id"].(string)
		if !claudeOnly(providersForModel(id)) {
			out = append(out, model)
		}
	}
	return out
}

func claudeOnly(providers []string) bool {
	if len(providers) == 0 {
		return false
	}
	for _, provider := range providers {
		if !strings.EqualFold(strings.TrimSpace(provider), "claude") {
			return false
		}
	}
	return true
}
