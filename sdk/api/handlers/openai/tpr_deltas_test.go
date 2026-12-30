package openai

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

// Writing plain deltas directly must leave the output and the framer exactly as
// WriteChunk would, whatever came before.
func TestTPRWriteDeltasMatchesWriteChunk(t *testing.T) {
	delta := func(kind, text string) string {
		return "event: " + kind + "\ndata: {\"type\":\"" + kind + "\",\"sequence_number\":7,\"delta\":\"" + text + "\"}\n\n"
	}
	const outputText, arguments = "response.output_text.delta", "response.function_call_arguments.delta"
	completed := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"output\":[]}}\n\n"
	for name, before := range map[string][]string{
		"nothing":                    nil,
		"a whole event":              {"event: response.created\ndata: {\"type\":\"response.created\"}\n\n"},
		"lines of an event":          {"event: response.created", "data: {\"type\":\"response.created\"}"},
		"an unfinished event":        {"event: response.created"},
		"an unfinished data line":    {"event: response.created\ndata: {\"type\":\"resp"},
		"a data line without a type": {"data: {\"x\":1}"},
		"an empty data line":         {"event: x\ndata:"},
		"the end of the reply":       {completed},
		"a dropped private event":    {"event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\",\"sequence_number\":1}\n\n"},
		"an error":                   {"event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"boom\"}}\n\n"},
	} {
		for _, codex := range []bool{true, false} {
			frames := delta(outputText, "a") + delta(outputText, "b\\n") + delta(arguments, "{}")
			run := func(direct bool) (*responsesSSEFramer, string) {
				f := &responsesSSEFramer{isCodexClient: codex, failureEvent: "error"}
				var out bytes.Buffer
				for _, chunk := range before {
					f.WriteChunk(&out, []byte(chunk))
				}
				if direct {
					f.tprWriteDeltas(&out, []byte(frames), 3, arguments)
				} else {
					f.WriteChunk(&out, []byte(frames))
				}
				f.WriteChunk(&out, []byte(completed))
				f.Flush(&out)
				return f, out.String()
			}
			want, wantOut := run(false)
			got, gotOut := run(true)
			if gotOut != wantOut {
				t.Errorf("%s: wrote\n%q\nwant\n%q", name, gotOut, wantOut)
			}
			if got.dataFrames != want.dataFrames || got.lastEvent != want.lastEvent || got.terminalEvent != want.terminalEvent ||
				!reflect.DeepEqual(got.terminalError, want.terminalError) || got.writeErr != want.writeErr || !bytes.Equal(got.pending, want.pending) {
				t.Errorf("%s: the framer is %+v, want %+v", name, got, want)
			}
		}
	}
	f := &responsesSSEFramer{}
	var out strings.Builder
	f.tprWriteDeltas(&out, []byte(delta(outputText, "a")), 1, outputText)
	if f.lastEvent != outputText || f.dataFrames != 1 || out.String() != delta(outputText, "a") {
		t.Errorf("got %+v and %q", f, out.String())
	}
}
