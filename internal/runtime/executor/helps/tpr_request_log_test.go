package helps

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/codexinput"
)

var tprLogTime = regexp.MustCompile(`\d{4}-\d\d-\d\dT[^\s]+`)

// The log of a failed request reads the same whether the body was copied or not.
func TestTPRRequestLogMatchesUpstream(t *testing.T) {
	for _, size := range []int{1, 5000, 200000, logging.TPRHeldRequestLimit + 1} {
		body := codexinput.Parse([]byte(`{"model":"m","input":[{"role":"user","content":"` + strings.Repeat("x", size) + `"}],"stream":true}`))
		doc := ojson.NewDoc(body.Lean())
		_ = doc.Set("store", false)
		_ = doc.SetRaw("input", body.Input)
		_ = doc.Set("input.0.role", "developer")
		var logs [2][]byte
		var written [2]bytes.Buffer
		for i, held := range []bool{false, true} {
			info := UpstreamRequestLog{URL: "https://example.invalid/responses", Method: http.MethodPost, Headers: http.Header{"X": {"y"}}, Provider: "codex", AuthID: "a", BodyWriter: doc, BodyLen: doc.Len()}
			if held {
				info.BodyWriter = TPRLogBody{Doc: doc, Input: body.Input}
			}
			capture := logging.NewDeferredAPICapture()
			for range 2 {
				if _, _, ok := deferAPIRequestToCapture(capture, info); !ok {
					t.Fatal("the request was not recorded")
				}
			}
			logs[i] = capture.RenderAPIRequests()
			if _, err := capture.WriteAPIRequestsTo(&written[i]); err != nil {
				t.Fatal(err)
			}
		}
		for _, pair := range [][2][]byte{{logs[0], logs[1]}, {written[0].Bytes(), written[1].Bytes()}} {
			want, got := tprLogTime.ReplaceAll(pair[0], []byte("T")), tprLogTime.ReplaceAll(pair[1], []byte("T"))
			if !bytes.Contains(want, []byte("developer")) || !bytes.Equal(got, want) {
				t.Fatalf("%d bytes: the logs differ: %d and %d bytes", size, len(got), len(want))
			}
		}
	}
}
