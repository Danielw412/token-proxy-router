package openai

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	codexmodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/models"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	tprcatalog "github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/catalog"
	responsesclaude "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/claude/openai/responses"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

// writeCachedCodexClientModels serves GET /v1/models?client_version=... from
// TPR's bounded catalog cache. Returning false falls back to upstream's
// uncached path.
func (h *OpenAIAPIHandler) writeCachedCodexClientModels(c *gin.Context, clientVersion string) bool {
	if h == nil || c == nil || h.PluginHost != nil {
		return false
	}
	// Pi advertises Decisions based on current credential eligibility.
	if clientVersion == "pi" {
		return false
	}
	if _, detail := c.Get(handlers.ModelDetailIDContextKey); detail {
		return false
	}

	optimizeMultiAgentV2 := false
	enableApplyPatch := false
	var applyPatchCapabilityForModel codexmodels.ApplyPatchCapabilityForModelFunc
	if cfg := h.CurrentConfig(); cfg != nil {
		optimizeMultiAgentV2 = cfg.Client.Codex.OptimizeMultiAgentV2
		enableApplyPatch = cfg.Client.Codex.EnableApplyPatch
		if enableApplyPatch {
			applyPatchCapabilityForModel = h.SupportsApplyPatchModel
		}
	}
	allowCompress := c.GetBool("tpr_response_compression")
	toolSearchEnabled := responsesclaude.ClientToolSearchEnabled()
	var toolSearchCapabilityForModel codexmodels.ToolSearchCapabilityForModelFunc
	if toolSearchEnabled {
		toolSearchCapabilityForModel = h.SupportsNativeToolSearchModel
	}

	modelRegistry := registry.GetGlobalRegistry()
	models := tprcatalog.CodexPickerModels(h.Models(), modelRegistry.GetModelProviders)
	key := tprcatalog.CodexCatalogKey(
		clientVersion,
		registry.GetCodexClientModelsRevision(),
		optimizeMultiAgentV2,
		enableApplyPatch,
		toolSearchEnabled,
		models,
		modelRegistry.GetModelProviders,
		modelRegistry.GetResponsesWebSearchCapability,
		applyPatchCapabilityForModel,
		toolSearchCapabilityForModel,
	)

	entry, errBuild := tprcatalog.GetOrBuildCodexCatalog(key, func() ([]byte, error) {
		payload := codexmodels.BuildResponseForClientWithToolCapabilities(
			models,
			modelRegistry.GetModelProviders,
			modelRegistry.GetResponsesWebSearchCapability,
			applyPatchCapabilityForModel,
			toolSearchCapabilityForModel,
			optimizeMultiAgentV2,
			clientVersion,
		)
		return codexmodels.MarshalCompact(payload)
	})
	if errBuild != nil {
		c.JSON(http.StatusInternalServerError, handlers.ErrorResponse{
			Error: handlers.ErrorDetail{
				Message: fmt.Sprintf("Failed to encode model list: %v", errBuild),
				Type:    "server_error",
			},
		})
		return true
	}
	entry.WriteHTTP(c, allowCompress)
	return true
}
