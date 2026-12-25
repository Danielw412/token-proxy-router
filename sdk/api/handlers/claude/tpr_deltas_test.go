package claude

import (
	"bytes"
	"testing"
)

// Writing plain deltas directly must leave the stream state exactly as ObserveChunk
// would, whatever came before.
func TestTPRWriteDeltasMatchesObserveChunk(t *testing.T) {
	frames := []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"a\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"b\"}}\n\n")
	for name, before := range map[string]string{
		"nothing":               "",
		"a whole event":         "event: message_start\ndata: {\"type\":\"message_start\"}\n\n",
		"a single newline":      "event: ping\ndata: {}\n",
		"an unfinished line":    "event: message_st",
		"an unfinished event":   "event: error\n",
		"an unfinished payload": "event: error\ndata: {\"error\":{}}\n",
		"an error":              "event: error\ndata: {\"type\":\"error\"}\n\n",
		"the end":               "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	} {
		run := func(direct bool) (*claudeSSEStreamState, string) {
			s := &claudeSSEStreamState{trailingNewlines: 2}
			var out bytes.Buffer
			s.ObserveChunk([]byte(before))
			if direct {
				s.tprWriteDeltas(&out, frames)
			} else {
				s.ObserveChunk(frames)
				out.Write(frames)
			}
			s.FlushPendingLine()
			return s, out.String()
		}
		want, wantOut := run(false)
		got, gotOut := run(true)
		if gotOut != wantOut {
			t.Errorf("%s: wrote %q, want %q", name, gotOut, wantOut)
		}
		if got.sawErrorEvent != want.sawErrorEvent || got.sawMessageStop != want.sawMessageStop || got.sawBareMessageJSON != want.sawBareMessageJSON ||
			got.trailingNewlines != want.trailingNewlines || got.currentEvent != want.currentEvent || len(got.eventData) != len(want.eventData) || got.lineBuf.String() != want.lineBuf.String() {
			t.Errorf("%s: the state is %+v, want %+v", name, got, want)
		}
	}
}
