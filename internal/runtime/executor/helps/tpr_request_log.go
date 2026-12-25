package helps

import (
	"io"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/codexinput"
)

// TPRLogBody is an UpstreamRequestLog.BodyWriter that names the input array most of
// the body comes from. With it, keeping the body for a possible error log takes no
// copy of the conversation.
type TPRLogBody struct {
	*ojson.Doc
	Input string
}

// tprCaptureRequest records info with its body in pieces. It reports false when the
// original code has to do it.
func tprCaptureRequest(capture *logging.DeferredAPICapture, info UpstreamRequestLog) (request logging.DeferredAPIRequest, bytesUsed int, ok, done bool) {
	body, isLogBody := info.BodyWriter.(TPRLogBody)
	if !isLogBody || len(info.Body) > 0 || body.Len() == 0 || body.Len() > logging.TPRHeldRequestLimit {
		return nil, 0, false, false
	}
	segments, err := codexinput.Segment(body.Doc, body.Input)
	if err != nil {
		return nil, 0, false, false
	}
	info.BodyWriter = nil
	request, bytesUsed, ok = capture.RecordHeldRequestRenderer(func(index int, capturedAt time.Time) logging.DeferredAPIRequestRenderer {
		return &tprRequestLog{info: info, index: index, capturedAt: capturedAt, body: segments}
	})
	return request, bytesUsed, ok, true
}

// tprRequestLog is deferredAPIRequestLog with a body that is put together when the
// log is written, which happens for failed requests only.
type tprRequestLog struct {
	info       UpstreamRequestLog
	index      int
	capturedAt time.Time
	body       *codexinput.Segments
}

func (l *tprRequestLog) log() *deferredAPIRequestLog {
	return newDeferredAPIRequestLog(l.info, l.index, l.capturedAt, l.body.Bytes(), false, false)
}

func (l *tprRequestLog) WriteTo(w io.Writer) (int64, error) { return l.log().WriteTo(w) }

func (l *tprRequestLog) Render() []byte { return l.log().Render() }
