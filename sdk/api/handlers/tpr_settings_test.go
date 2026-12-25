package handlers

import (
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody/reqbodytest"
)

// TestTPRMetadataFromSettings compares the metadata set from a whole body with the
// metadata set from the stand-in that the execution functions pass.
func TestTPRMetadataFromSettings(t *testing.T) {
	shorter := 0
	for _, body := range append(reqbodytest.Bodies(), reqbodytest.Settings()...) {
		for _, format := range []string{"claude", "openai", "openai-response", "gemini", "interactions"} {
			set := func(raw []byte) map[string]any {
				meta := map[string]any{}
				setReasoningEffortMetadata(meta, format, "m", raw)
				setServiceTierMetadata(meta, raw)
				setGenerateMetadata(meta, raw)
				return meta
			}
			small := reqbody.Settings([]byte(body))
			if len(small) < len(body) {
				shorter++
			}
			if got, want := set(small), set([]byte(body)); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: metadata = %v, want %v\n%.300s", format, got, want, body)
			}
		}
	}
	if shorter == 0 {
		t.Error("no body was shortened")
	}
}
