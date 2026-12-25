package reqbody

import (
	"math"
	"unsafe"

	"github.com/MoeForge/moego/ojson"
)

// smallBody is the size below which a stand-in is not worth building.
const smallBody = 4 << 10

func view(body []byte) string { return unsafe.String(unsafe.SliceData(body), len(body)) }

// boringBlocks lists the fields of the content blocks that say nothing about a
// request beyond being there.
var boringBlocks = map[string][]string{
	"text":              {"type", "text"},
	"thinking":          {"type", "thinking", "signature"},
	"redacted_thinking": {"type", "data"},
	"tool_use":          {"type", "id", "name", "input"},
	"tool_result":       {"type", "tool_use_id", "content", "is_error"},
	"image":             {"type", "source"},
}

func onlyKeys(raw string, fields []field, allowed []string) bool {
next:
	for _, f := range fields {
		key := f.key.of(raw)
		for _, a := range allowed {
			if key == a {
				continue next
			}
		}
		return false
	}
	return true
}

// ForHeaders returns a small stand-in for body, the final text of the tracked doc
// apart from edits outside its messages. It is for code that derives headers and
// other settings from a Claude request.
//
// Tools lose their description and schema. Of the ordinary user and assistant
// messages, only the first and last two stay, with their role and block types and
// without their text. Whatever else a message or a block carries, such
// as cache_control, or a role or type not known here, keeps the whole message. The
// requests whose text upstream reads to classify them, quota probes and title
// helpers, are returned as they are, and so is invalid JSON.
//
// It is the last question about a document and ends its tracking.
func ForHeaders(doc *ojson.Doc, body []byte) []byte {
	t := trackedDoc(doc)
	if t == nil {
		return body
	}
	defer t.end()
	if len(body) < smallBody {
		return body
	}
	o, _ := current(doc, "messages", &t.messages)
	if o == nil || o.evictOnComplete {
		return body
	}
	if doc.Get("max_tokens").Int() == 1 || doc.Get("output_config.format").Exists() {
		return body
	}
	// Find both arrays in body. Their texts must be the ones that are outlined.
	var tools *outline
	var toolsAt, messagesAt span
	ojson.Parse(view(body)).ForEach(func(key, value ojson.Result) bool {
		switch key.Str {
		case "messages":
			messagesAt = locate(body, value.Raw, o)
		case "tools":
			if tools, _ = current(doc, "tools", &t.tools); tools != nil && !tools.evictOnComplete {
				toolsAt = locate(body, value.Raw, tools)
			}
		}
		return true
	})
	if messagesAt.hi == 0 {
		return body
	}
	out := make([]byte, 0, len(body)-len(o.raw)+4096)
	at := int32(0)
	stub := func(from span, write func()) {
		out = append(out, body[at:from.lo]...)
		write()
		at = from.hi
	}
	stubTools := func() { out = tools.appendToolStubs(out) }
	if toolsAt.hi > 0 && toolsAt.lo < messagesAt.lo {
		stub(toolsAt, stubTools)
	}
	stub(messagesAt, func() { out = o.appendStubs(out) })
	if toolsAt.lo > messagesAt.lo {
		stub(toolsAt, stubTools)
	}
	out = append(out, body[at:]...)
	// What is left out of the tools is not in out any more, so it is checked apart.
	if !ojson.ValidBytes(out) || !o.isValid() || toolsAt.hi > 0 && !tools.isValid() {
		return body
	}
	return out
}

// locate returns where value, a part of body, stands in it, or an empty span when
// it is not the text o describes.
func locate(body []byte, value string, o *outline) span {
	at := uintptr(unsafe.Pointer(unsafe.StringData(value))) - uintptr(unsafe.Pointer(unsafe.SliceData(body)))
	if value != o.raw || at > uintptr(len(body)) || at+uintptr(len(value)) > uintptr(len(body)) {
		return span{}
	}
	return span{int32(at), int32(at) + int32(len(value))}
}

func (o *outline) appendStubs(out []byte) []byte {
	out = append(out, '[')
	for i, m := range o.messages {
		if i >= 2 && i < len(o.messages)-2 && o.isOrdinary(m) {
			continue
		}
		if i > 0 {
			out = append(out, ',')
		}
		out = o.appendStub(out, m)
	}
	return append(out, ']')
}

// isOrdinary reports whether m is a user or assistant message that only carries
// conversation.
func (o *outline) isOrdinary(m message) bool {
	if role := o.roleOf(m); role != "user" && role != "assistant" || m.content.hi == 0 ||
		!onlyKeys(o.raw, o.fieldsOf(m), []string{"role", "content"}) {
		return false
	}
	for _, b := range o.blocksOf(m) {
		allowed, known := boringBlocks[o.typeOf(b)]
		if !known || !onlyKeys(o.raw, o.blockFieldsOf(b), allowed) {
			return false
		}
	}
	return true
}

// appendToolStubs appends an array of tools without their descriptions and schemas.
func (o *outline) appendToolStubs(out []byte) []byte {
	out = append(out, '[')
	for i, m := range o.messages {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, '{')
		for j, f := range o.fieldsOf(m) {
			if j > 0 {
				out = append(out, ',')
			}
			key, value := f.key.of(o.raw), f.val.of(o.raw)
			switch {
			case key == "description" && value[0] == '"':
				value = `""`
			case key == "input_schema" && value[0] == '{':
				value = `{}`
			}
			out = append(append(append(append(out, '"'), key...), `":`...), value...)
		}
		out = append(out, '}')
	}
	return append(out, ']')
}

// appendStub appends m without its text, or all of m when it is not ordinary.
func (o *outline) appendStub(out []byte, m message) []byte {
	whole := m.at.of(o.raw)
	if len(whole) < 256 || !o.isOrdinary(m) {
		return append(out, whole...)
	}
	out = append(append(append(out, `{"role":"`...), o.roleOf(m)...), `","content":`...)
	if o.raw[m.content.lo] == '"' {
		return append(out, `"-"}`...)
	}
	out = append(out, '[')
	for i, b := range o.blocksOf(m) {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(append(append(out, `{"type":"`...), o.typeOf(b)...), `"}`...)
	}
	return append(out, `]}`...)
}

// ordinaryItems lists, per top-level array of a conversation, the fields of the
// elements that carry conversation and no settings.
var ordinaryItems = map[string][]string{
	"messages": {"role", "content", "id", "type", "name", "tool_calls", "tool_call_id", "function_call", "refusal", "reasoning_content", "annotations"},
	"input": {"role", "content", "id", "type", "name", "status", "phase", "call_id", "arguments", "output", "input", "summary",
		"encrypted_content", "action", "metadata"},
}

// ordinaryInput lists the types of input items that are part of a conversation.
var ordinaryInput = map[string]bool{
	"message": true, "reasoning": true, "function_call": true, "function_call_output": true, "custom_tool_call": true,
	"custom_tool_call_output": true, "local_shell_call": true, "local_shell_call_output": true, "web_search_call": true,
}

// Settings returns a stand-in for a request body in any format that has the same
// top-level settings but not the conversation, instructions and tools. Elements of
// messages and input that may carry a setting, such as an effort directive, stay.
// Invalid JSON and anything out of the ordinary is returned as it is.
func Settings(body []byte) []byte {
	if off.Load() || len(body) < smallBody {
		return body
	}
	raw := view(body)
	p := parser{s: raw}
	if len(raw) > math.MaxInt32 || p.next() != '{' {
		return body
	}
	p.i++
	out := append(make([]byte, 0, 1024), '{')
	var keys []field
	for {
		k, ok := p.key()
		if !ok || len(keys) == 2*maxFields || hasKey(raw, keys, k.of(raw)) {
			return body
		}
		keys = append(keys, field{key: k})
		name, lo := k.of(raw), p.i
		if len(keys) > 1 {
			out = append(out, ',')
		}
		out = append(append(append(append(out, '"'), name...), '"'), ':')
		switch allowed := ordinaryItems[name]; {
		case allowed != nil && raw[lo] == '[':
			o := newOutline(raw)
			p.o = o
			if !p.array(false) {
				o.free()
				return body
			}
			p.o = nil
			out = o.appendSettings(out, name, allowed)
			o.free()
		default:
			v, okValue := p.skip()
			if !okValue {
				return body
			}
			switch {
			case name != "tools" && name != "system" && name != "instructions":
				out = append(out, v.of(raw)...)
			case raw[lo] == '[':
				out = append(out, `[]`...)
			case raw[lo] == '"':
				out = append(out, `""`...)
			default:
				out = append(out, v.of(raw)...)
			}
		}
		more, okSep := p.sep('}')
		if !okSep {
			return body
		}
		if !more {
			break
		}
	}
	if p.next() != 0 || p.i != len(raw) || !ojson.ValidBytes(body) {
		return body
	}
	return append(out, '}')
}

// appendSettings appends an array of the elements that may carry a setting.
func (o *outline) appendSettings(out []byte, name string, allowed []string) []byte {
	out = append(out, '[')
	some := false
	for _, m := range o.messages {
		fields := o.fieldsOf(m)
		if onlyKeys(o.raw, fields, allowed) {
			if name == "messages" {
				continue
			}
			value := o.value(fields, "type")
			if value == "" {
				continue
			}
			if typ, plain := word(value); plain && ordinaryInput[typ.of(value)] {
				continue
			}
		}
		if some {
			out = append(out, ',')
		}
		some = true
		out = append(out, m.at.of(o.raw)...)
	}
	return append(out, ']')
}

// Reader returns a function that answers like ojson.GetBytesNoCopy(body, path) for
// valid JSON, but walks body once instead of once per path. Results share memory
// with body.
func Reader(body []byte) func(path string) ojson.Result {
	type member struct {
		key   string
		value ojson.Result
	}
	slow := func(path string) ojson.Result { return ojson.GetBytesNoCopy(body, path) }
	if off.Load() || len(body) < smallBody {
		return slow
	}
	var members []member
	usable := true
	root := ojson.Parse(view(body))
	if !root.IsObject() {
		return slow
	}
	root.ForEach(func(key, value ojson.Result) bool {
		if key.Type != ojson.String || len(key.Raw) != len(key.Str)+2 || len(members) == 2*maxFields {
			usable = false
			return false
		}
		for _, m := range members {
			if m.key == key.Str {
				usable = false
				return false
			}
		}
		members = append(members, member{key.Str, value})
		return true
	})
	if !usable {
		return slow
	}
	return func(path string) ojson.Result {
		if path == "" {
			return slow(path)
		}
		first, rest, nested := path, "", false
		for i := 0; i < len(path); i++ {
			c := path[i]
			if c == '.' {
				if !nested {
					first, rest, nested = path[:i], path[i+1:], true
				}
				continue
			}
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '_' {
				return slow(path)
			}
		}
		for _, m := range members {
			if m.key != first {
				continue
			}
			if !nested {
				return m.value
			}
			if m.value.Type != ojson.JSON {
				return ojson.Result{}
			}
			return m.value.Get(rest)
		}
		return ojson.Result{}
	}
}

// Distinct returns bodies without those that are the same slice as an earlier one.
func Distinct(bodies [][]byte) [][]byte {
	if len(bodies) == 2 && len(bodies[0]) == len(bodies[1]) && unsafe.SliceData(bodies[0]) == unsafe.SliceData(bodies[1]) {
		return bodies[:1]
	}
	return bodies
}
