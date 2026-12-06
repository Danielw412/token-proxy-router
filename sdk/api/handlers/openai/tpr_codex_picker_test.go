package openai

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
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

func TestTPRPiCatalogReflectsCurrentDecisionsEligibility(t *testing.T) {
	const provider = "tpr-decisions-test"
	const clientID = "tpr-decisions-test-client"
	const modelID = "tpr-decisions-test-model"
	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient(clientID, provider, []*registry.ModelInfo{{ID: modelID, SupportsDecisions: true}})
	t.Cleanup(func() { modelRegistry.UnregisterClient(clientID) })

	manager := auth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(executor.NewOpenAICompatExecutor(provider, &config.Config{}))
	handler := NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(&config.SDKConfig{}, manager))
	check := func(version string, wantDecisions bool) {
		t.Helper()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models?client_version="+version, nil)
		handler.OpenAIModels(c)

		model := ojson.Get(recorder.Body.String(), `models.#(slug=="`+modelID+`")`)
		if recorder.Code != http.StatusOK || !model.Exists() {
			t.Fatalf("client_version=%s: HTTP %d, model present = %t", version, recorder.Code, model.Exists())
		}
		flag := model.Get("supports_decisions")
		if flag.Exists() != wantDecisions || (wantDecisions && flag.Type != ojson.True) {
			t.Errorf("client_version=%s: supports_decisions = %q, want advertised = %t", version, flag.Raw, wantDecisions)
		}
	}
	check("pi", false)
	if _, errRegister := manager.Register(t.Context(), &auth.Auth{ID: clientID, Provider: provider, Status: auth.StatusActive}); errRegister != nil {
		t.Fatal(errRegister)
	}
	check("pi", true)
	check("0.169.0", false)
}
