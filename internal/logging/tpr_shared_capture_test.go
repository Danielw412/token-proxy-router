package logging

import (
	"io"
	"strings"
	"testing"
	"time"
)

type tprBodyRenderer struct {
	body             []byte
	empty, truncated bool
}

func (r tprBodyRenderer) Render() []byte { return r.body }
func (r tprBodyRenderer) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(r.body)
	return int64(n), err
}

func TestTPRRecordSharedRequestKeepsWhatACopyKeeps(t *testing.T) {
	copied, shared := NewDeferredAPICapture(), NewDeferredAPICapture()
	for _, size := range []int{0, 1, 5000, MaxDeferredAPIRequestBodyBytes / 2, MaxDeferredAPIRequestBodyBytes, 10} {
		body := []byte(strings.Repeat("x", size))
		var got, want tprBodyRenderer
		build := func(to *tprBodyRenderer) func(int, time.Time, []byte, bool, bool) DeferredAPIRequestRenderer {
			return func(_ int, _ time.Time, captured []byte, empty, truncated bool) DeferredAPIRequestRenderer {
				*to = tprBodyRenderer{captured, empty, truncated}
				return *to
			}
		}
		_, wantUsed, wantOK := copied.RecordRequestRenderer(body, build(&want))
		_, used, ok := shared.TPRRecordSharedRequest(body, build(&got))
		if used != wantUsed || ok != wantOK || string(got.body) != string(want.body) || got.empty != want.empty || got.truncated != want.truncated {
			t.Errorf("size %d: kept %d bytes, used %d, %v %v %v; want %d, %d, %v %v %v", size, len(got.body), used, ok, got.empty, got.truncated, len(want.body), wantUsed, wantOK, want.empty, want.truncated)
		}
		if len(got.body) > 0 && &got.body[0] != &body[0] {
			t.Errorf("size %d was copied", size)
		}
	}
}
