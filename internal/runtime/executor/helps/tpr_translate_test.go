package helps

import (
	"context"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody/reqbodytest"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestTPRTranslateRequestPairMatches(t *testing.T) {
	bodies := reqbodytest.Bodies()
	for i, body := range bodies {
		one, other := []byte(body), []byte(bodies[(i+1)%len(bodies)])
		for _, request := range [][]byte{one, []byte(body), other} {
			for _, from := range []sdktranslator.Format{sdktranslator.FormatClaude, sdktranslator.FormatOpenAI} {
				wantOriginal, wantWorking, wantErr := TranslateRequestPairReturningError(context.Background(), nil, nil, from, sdktranslator.FormatClaude, "m", one, request, true, false)
				original, working, err := TPRTranslateRequestPair(context.Background(), nil, nil, from, sdktranslator.FormatClaude, "m", one, request, true, false)
				if string(original) != string(wantOriginal) || string(working) != string(wantWorking) || (err == nil) != (wantErr == nil) {
					t.Errorf("%s: a different result for %.300s", from, body)
				}
			}
			if string(one) != body {
				t.Fatalf("the payload was changed: %.300s", body)
			}
		}
	}
}
