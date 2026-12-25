package stream

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func responsesDelta(kind, rest string) string {
	return "event: " + kind + "\ndata: {\"type\":\"" + kind + "\"" + rest + "}\n\n"
}

func messagesDelta(rest string) string {
	return "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":" + rest + "}\n\n"
}

const text = "response.output_text.delta"

func TestDeltaFrameAccepts(t *testing.T) {
	for _, tc := range []struct {
		format Format
		frame  string
	}{
		{Responses, responsesDelta(text, `,"sequence_number":4,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hi"`)},
		{Responses, responsesDelta(text, `,"delta":"é \"q\" \\ \n \u00e9 \ud83d\ude00","logprobs":[],"obfuscation":"abc"`)},
		{Responses, responsesDelta("response.function_call_arguments.delta", `,"item_id":"fc_1","output_index":1,"delta":"{\"a\":1}"`)},
		{Responses, responsesDelta("response.custom_tool_call_input.delta", `,"delta":"*** Begin"`)},
		{Responses, responsesDelta("response.reasoning_summary_text.delta", `,"summary_index":0,"delta":"x"`)},
		{Responses, responsesDelta("response.reasoning_text.delta", `,"content_index":0,"delta":"x"`)},
		{Responses, responsesDelta("response.refusal.delta", `,"content_index":0,"delta":"x"`)},
		{Messages, messagesDelta(`{"type":"text_delta","text":"Hi"}`)},
		{Messages, messagesDelta(`{"type":"text_delta","text":"Hi"}         `)},
		{Messages, messagesDelta(`{"type":"input_json_delta","partial_json":"{\"a\""}`)},
		{Messages, messagesDelta(`{"type":"thinking_delta","thinking":"hm"}`)},
		{Messages, "event: content_block_delta\ndata: { \"type\" : \"content_block_delta\" , \"index\" : 12 , \"delta\" : { \"type\" : \"text_delta\" , \"text\" : \"\" } }\n\n"},
	} {
		n, name, v := deltaFrame(tc.format, []byte(tc.frame+"event: more"))
		if v != plain || n != len(tc.frame) || !strings.HasPrefix(tc.frame, "event: "+name+"\n") {
			t.Errorf("%q: got %d %q %d", tc.frame, n, name, v)
		}
		// Until its data line is complete, a frame may still turn into a delta.
		dataEnd := len(tc.frame) - 1
		for i := range tc.frame {
			want := partial
			if i >= dataEnd {
				want = other // acted on at once, without waiting for the blank line
			}
			if _, _, v := deltaFrame(tc.format, []byte(tc.frame[:i])); v != want {
				t.Errorf("%q cut at %d: got %d, want %d", tc.frame, i, v, want)
			}
		}
	}
}

func TestDeltaFrameRejects(t *testing.T) {
	good := responsesDelta(text, `,"delta":"x"`)
	for name, tc := range map[string]struct {
		format Format
		frame  string
	}{
		"other event":              {Responses, "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"},
		"wrong protocol":           {Messages, good},
		"error member":             {Responses, responsesDelta(text, `,"delta":"x","error":{"message":"boom"}`)},
		"null error":               {Responses, responsesDelta(text, `,"delta":"x","error":null`)},
		"usage member":             {Responses, responsesDelta(text, `,"delta":"x","usage":{}`)},
		"model member":             {Responses, responsesDelta(text, `,"delta":"x","model":"m"`)},
		"unknown member":           {Responses, responsesDelta(text, `,"delta":"x","new":1`)},
		"escaped member name":      {Responses, responsesDelta(text, `,"\u0065rror":"x"`)},
		"duplicate type":           {Responses, responsesDelta(text, `,"type":"response.failed"`)},
		"duplicate delta":          {Responses, responsesDelta(text, `,"delta":"a","delta":"b"`)},
		"type differs from event":  {Responses, "event: " + text + "\ndata: {\"type\":\"response.failed\",\"delta\":\"x\"}\n\n"},
		"escaped type":             {Responses, "event: " + text + "\ndata: {\"type\":\"response.output\\u005ftext.delta\"}\n\n"},
		"no type":                  {Responses, "event: " + text + "\ndata: {\"delta\":\"x\"}\n\n"},
		"filled logprobs":          {Responses, responsesDelta(text, `,"delta":"x","logprobs":[{"token":"x"}]`)},
		"delta is a number":        {Responses, responsesDelta(text, `,"delta":1`)},
		"negative index":           {Responses, responsesDelta(text, `,"output_index":-1`)},
		"leading zero":             {Responses, responsesDelta(text, `,"output_index":01`)},
		"index is a string":        {Responses, responsesDelta(text, `,"output_index":"1"`)},
		"control character":        {Responses, responsesDelta(text, ",\"delta\":\"a\tb\"")},
		"bad escape":               {Responses, responsesDelta(text, `,"delta":"\x"`)},
		"bad unicode escape":       {Responses, responsesDelta(text, `,"delta":"\u12g4"`)},
		"trailing comma":           {Responses, responsesDelta(text, `,`)},
		"trailing bytes":           {Responses, strings.Replace(good, "}\n\n", "} x\n\n", 1)},
		"two values":               {Responses, strings.Replace(good, "}\n\n", "}{}\n\n", 1)},
		"CRLF":                     {Responses, strings.ReplaceAll(good, "\n", "\r\n")},
		"no event line":            {Responses, good[strings.Index(good, "data:"):]},
		"no space after data":      {Responses, strings.Replace(good, "data: ", "data:", 1)},
		"an id line":               {Responses, strings.Replace(good, "\n\n", "\nid: 1\n\n", 1)},
		"a second data line":       {Responses, strings.Replace(good, "\n\n", "\ndata: {}\n\n", 1)},
		"citation":                 {Messages, messagesDelta(`{"type":"citations_delta","citation":{}}`)},
		"signature":                {Messages, messagesDelta(`{"type":"signature_delta","signature":"x"}`)},
		"unknown inner member":     {Messages, messagesDelta(`{"type":"text_delta","text":"x","more":"y"}`)},
		"inner member of another":  {Messages, messagesDelta(`{"type":"text_delta","thinking":"x"}`)},
		"inner type not first":     {Messages, messagesDelta(`{"text":"x","type":"text_delta"}`)},
		"inner type alone":         {Messages, messagesDelta(`{"type":"text_delta"}`)},
		"duplicate inner type":     {Messages, messagesDelta(`{"type":"text_delta","type":"text_delta"}`)},
		"error beside the delta":   {Messages, strings.Replace(messagesDelta(`{"type":"text_delta","text":"x"}`), `"index":0`, `"error":"x"`, 1)},
		"stop reason in the delta": {Messages, messagesDelta(`{"type":"text_delta","stop_reason":"end_turn"}`)},
	} {
		if _, _, v := deltaFrame(tc.format, []byte(tc.frame)); v != other {
			t.Errorf("%s: got %d for %q", name, v, tc.frame)
		}
	}
}

// FuzzDeltaFrame checks the promise the other stages rely on: whatever is taken for a
// plain delta is one whole event with valid JSON and nothing but known members.
func FuzzDeltaFrame(f *testing.F) {
	f.Add(false, []byte(responsesDelta(text, `,"sequence_number":4,"item_id":"m","delta":"\u00e9","logprobs":[]`)))
	f.Add(true, []byte(messagesDelta(`{"type":"text_delta","text":"Hi"}  `)))
	f.Add(true, []byte(messagesDelta(`{"type":"input_json_delta","partial_json":"{\"a\""}`)))
	f.Fuzz(func(t *testing.T, messages bool, data []byte) {
		format := Responses
		if messages {
			format = Messages
		}
		n, name, v := deltaFrame(format, data)
		if v != plain {
			return
		}
		frame := data[:n]
		if bytes.Index(frame, frameEnd) != n-2 {
			t.Fatalf("not one whole event: %q", frame)
		}
		lines := bytes.Split(frame[:n-2], []byte("\n"))
		if len(lines) != 2 || string(lines[0]) != "event: "+name {
			t.Fatalf("unexpected lines: %q", frame)
		}
		payload := bytes.TrimPrefix(lines[1], []byte("data: "))
		var members map[string]json.RawMessage
		if !json.Valid(payload) || json.Unmarshal(payload, &members) != nil {
			t.Fatalf("invalid JSON taken for a delta: %q", payload)
		}
		known := []string{"type", "sequence_number", "item_id", "output_index", "content_index", "summary_index", "delta", "logprobs", "obfuscation"}
		if messages {
			known = []string{"type", "index", "delta"}
		}
		for member := range members {
			if !slices.Contains(known, member) {
				t.Fatalf("unknown member %q in %q", member, payload)
			}
		}
		if string(members["type"]) != `"`+name+`"` {
			t.Fatalf("type %s in event %s", members["type"], name)
		}
		if got := bytes.Count(payload, []byte(`"type"`)); !messages && got != 1 && !bytes.Contains(payload, []byte(`\"type\"`)) {
			t.Fatalf("%d types in %q", got, payload)
		}
	})
}
