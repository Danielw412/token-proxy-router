package helps

import (
	"context"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// TPRTranslateRequestPair is TranslateRequestPairReturningError for a caller that
// changes neither result. When both payloads are the same slice, both results are
// too, instead of a copy of the whole body.
func TPRTranslateRequestPair(ctx context.Context, headers http.Header, cfg *config.Config, from, to sdktranslator.Format, model string, originalPayload, requestPayload []byte, stream, isCompat bool) ([]byte, []byte, error) {
	if !sameByteSlice(originalPayload, requestPayload) {
		return TranslateRequestPairReturningError(ctx, headers, cfg, from, to, model, originalPayload, requestPayload, stream, isCompat)
	}
	translated, _, err := TranslateRequestWithAPIKeyModelCompatibilityAndUpdateIntent(ctx, headers, cfg, from, to, model, originalPayload, stream, isCompat)
	return translated, translated, err
}
