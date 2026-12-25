package codexinput_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/codexinput"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/common"
)

// item lists: whether Parse vouches for them, and which items are special.
var itemCases = []struct {
	name, items string
	ok          bool
	special     []int
}{
	{"empty", ``, true, nil},
	{"history", `{"type":"message","role":"user","content":[{"type":"input_text","text":"a \"b\"\n\u00e9"}]},{"type":"reasoning","summary":[],"encrypted_content":"x"},{"type":"function_call","name":"f","arguments":"{}","call_id":"c1"},{"type":"function_call_output","call_id":"c1","output":"ok"}`, true, nil},
	{"no type", `{"role":"user","content":"hi"}`, true, nil},
	{"custom tools", `{"type":"custom_tool_call","call_id":"c","input":"x"},{"type":"custom_tool_call_output","call_id":"c","output":[{"type":"input_image","image_url":"data:"}]}`, true, nil},
	{"system role", `{"role":"user","content":"a"},{"role":"system","content":"b"}`, true, []int{1}},
	{"input audio", `{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_audio","data":"x"}]}`, true, []int{0}},
	{"audio only as text", `{"role":"user","content":"input_audio"}`, true, nil},
	{"blank arguments", `{"type":"function_call","arguments":" ","call_id":"c"}`, true, []int{0}},
	{"escaped arguments", `{"type":"function_call","arguments":"\n","call_id":"c"}`, true, []int{0}},
	{"updates and searches", `{"type":"configuration_update","reasoning":{"effort":"low"}},{"type":"message"},{"type":"web_search_call","id":"ws_1"}`, true, []int{0, 2}},
	{"unknown type", `{"type":"brand_new"}`, true, []int{0}},
	{"compaction", `{"type":"compaction","encrypted_content":"x"}`, true, []int{0}},
	{"orphan output", `{"type":"function_call_output","output":"x"}`, false, nil},
	{"blank call id", `{"type":"function_call_output","call_id":" ","output":"x"}`, false, nil},
	{"padded call id", `{"type":"function_call_output","call_id":"c ","output":"x"}`, false, nil},
	{"numeric call id", `{"type":"function_call_output","call_id":5,"output":"x"}`, false, nil},
	{"padded type", `{"type":" message"}`, false, nil},
	{"escaped type", `{"type":"mess\u0061ge"}`, false, nil},
	{"escaped key", `{"\u0074ype":"message"}`, false, nil},
	{"numeric type", `{"type":1}`, false, nil},
	{"second type", `{"type":"message","type":"compaction"}`, false, nil},
	{"second part type", `{"content":[{"type":"input_text","type":"input_audio"}]}`, false, nil},
	{"breakpoint on item", `{"type":"message","prompt_cache_breakpoint":true}`, false, nil},
	{"breakpoint on part", `{"content":[{"type":"input_text","prompt_cache_breakpoint":true}]}`, false, nil},
	{"clock", `{"type":"clock_call"}`, false, nil},
	{"string item", `"hi"`, false, nil},
	{"null item", `null`, false, nil},
	{"trailing comma", `{"type":"message"},`, false, nil},
	{"control character", "{\"content\":\"a\tb\"}", false, nil},
	{"bad escape", `{"content":"\x"}`, false, nil},
	{"bad literal", `{"content":tru}`, false, nil},
	{"bad number", `{"content":01}`, false, nil},
}

func TestParse(t *testing.T) {
	for _, tc := range itemCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, layout := range []string{`{"model":"m","input":[%s],"stream":true}`, "\n{ \"input\" : [ %s ] , \"model\" : \"m\" }\n"} {
				body := []byte(fmt.Sprintf(layout, tc.items))
				b := codexinput.Parse(body)
				if (b != nil) != tc.ok {
					t.Fatalf("Parse(%s) vouches = %v, want %v", body, b != nil, tc.ok)
				}
				if b == nil {
					continue
				}
				if fmt.Sprint(b.Special) != fmt.Sprint(tc.special) {
					t.Fatalf("special = %v, want %v", b.Special, tc.special)
				}
				check(t, body)
			}
		})
	}
}

func TestParseBodies(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{``, false}, {`{}`, false}, {`[]`, false}, {`{"input":"text"}`, false}, {`{"input":null}`, false},
		{`{"input":[]}`, true}, {`{"input":[]}x`, false}, {`{"input":[]`, false}, {`{"input":[],}`, false},
		{`{"input":[],"input":[]}`, false}, {`{"\u0069nput":[]}`, false}, {`{"input":[],"a\nb":1}`, false},
		{`{"input":[],"a":-1.5e+3,"b":[true,false,null,{}],"c":{"d":[]}}`, true},
		{`{"input":[],"a":1.}`, false}, {`{"input":[],"a":-}`, false}, {`{"input":[],"a":1e}`, false},
		{`{"input":[],"a":` + strings.Repeat("[", 500) + strings.Repeat("]", 500) + `}`, false},
	} {
		if got := codexinput.Parse([]byte(tc.body)) != nil; got != tc.ok {
			t.Errorf("Parse(%.60s) vouches = %v, want %v", tc.body, got, tc.ok)
		}
		check(t, []byte(tc.body))
	}
}

func TestPlainIDs(t *testing.T) {
	long := strings.Repeat("a", 62)
	for _, tc := range []struct {
		typ, id string
		plain   bool
	}{
		{"message", "msg_1", true}, {"message", "", true}, {"message", "x_1", false}, {"message", "msg.1", false},
		{"message", "msg" + long[:61], true}, {"message", "msg" + long, false}, {"message", "msg_\\u0061", false},
		{"reasoning", "rs_1", true}, {"reasoning", "msg_1", false}, {"function_call", "fc_1", true}, {"function_call", "call_1", false},
		{"custom_tool_call", "ctc_1", true}, {"tool_search_call", "tsc_1", true}, {"tool_search_call", "ts_1", false},
		{"web_search_call", "anything", true}, {"web_search_call", "any thing", false},
	} {
		body := []byte(`{"input":[{"type":"` + tc.typ + `","id":"` + tc.id + `","arguments":"{}"}]}`)
		b := codexinput.Parse(body)
		if b == nil || b.PlainIDs != tc.plain {
			t.Errorf("%s %q: %+v, want plain = %v", tc.typ, tc.id, b, tc.plain)
		}
		check(t, body)
	}
}

// check compares everything Parse claims about body with the code it stands in for.
func check(t *testing.T, body []byte) {
	t.Helper()
	whole := string(body)
	b := codexinput.Parse(body)
	if b == nil {
		return
	}
	if !ojson.ValidBytes(body) {
		t.Fatalf("Parse accepts malformed JSON: %q", body)
	}
	if translatorcommon.SanitizeOrphanResponsesToolOutputsDoc(ojson.NewDocString(whole)) {
		t.Fatalf("Parse vouches for tool outputs that upstream repairs: %s", body)
	}
	input := ojson.Get(whole, "input")
	items := input.Array()
	if b.Input != input.Raw || len(items) != len(b.Items) {
		t.Fatalf("input differs in %s", body)
	}
	for i := range items {
		if got, want := b.Items[i], items[i]; got.Raw != want.Raw || got.Index != want.Index || got.Type != want.Type {
			t.Fatalf("item %d = %+v, want %+v", i, got, want)
		}
	}
	if b.PlainIDs {
		if got := helps.SanitizeCodexInputItemIDs(body); string(got) != whole {
			t.Fatalf("IDs count as plain, but upstream changes them:\n%s\n%s", body, got)
		}
	}
	lean := b.Lean()
	if !ojson.ValidBytes(lean) {
		t.Fatalf("Lean is malformed: %s", lean)
	}
	left := ojson.GetBytes(lean, "input").Array()
	if len(left) != len(b.Special) {
		t.Fatalf("Lean has %d items, want %d", len(left), len(b.Special))
	}
	for n, i := range b.Special {
		if left[n].Raw != items[i].Raw {
			t.Fatalf("Lean item %d = %s, want %s", n, left[n].Raw, items[i].Raw)
		}
	}
	if restored := strings.Replace(string(lean), ojson.GetBytes(lean, "input").Raw, input.Raw, 1); len(b.Special) > 0 && restored != whole && !strings.Contains(whole[:input.Index], "[") {
		t.Fatalf("Lean changed more than the input:\n%s\n%s", lean, body)
	}
}

func FuzzParse(f *testing.F) {
	for _, tc := range itemCases {
		f.Add([]byte(`{"model":"m","input":[` + tc.items + `],"stream":true}`))
	}
	f.Add([]byte(`{"input":[{"a":[1,-0.5e9,"\ud83d\ude00",{"b":null}],"id":"msg_1"}],"tools":[{"type":"function"}]}`))
	f.Fuzz(func(t *testing.T, body []byte) { check(t, body) })
}

func BenchmarkParse(b *testing.B) {
	text := strings.Repeat(`keeps every \"conversation\" on one account while its prompt cache is warm.\n\tfmt.Println() `, 40)
	item := `{"type":"function_call_output","call_id":"call_1","output":"` + text + `"}`
	body := []byte(`{"input":[` + strings.Repeat(item+",", 150) + item + `]}`)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if codexinput.Parse(body) == nil {
			b.Fatal("not parsed")
		}
	}
}
