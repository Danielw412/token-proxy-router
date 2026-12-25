package reqbody

import (
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/MoeForge/moego/ojson"
)

// off turns every shortcut off, so that tests can compare with upstream's code.
var off atomic.Bool

// Disable makes every function here refuse to answer until the returned function
// is called. Only tests use it.
func Disable() (enable func()) {
	off.Store(true)
	return func() { off.Store(false) }
}

// tracked is what is known about a document while one request is prepared. Each
// outline is compared with the document's current text before every use, so an
// edit makes it stale and never wrong.
type tracked struct {
	doc                     *ojson.Doc
	messages, tools, system *outline
}

func (t *tracked) end() {
	if t.doc != nil {
		docs.Delete(t.doc)
		t.messages.free()
		t.tools.free()
		t.system.free()
		*t = tracked{}
	}
}

// docs holds the tracked documents. An entry keeps its document alive, so a key
// never comes to mean another document, and it is gone before the request is sent.
var docs sync.Map // *ojson.Doc -> *tracked

// Track prepares doc, a fresh document for body, for the questions the functions
// below answer, until ForHeaders or the returned function is called. Only one
// goroutine may use the document meanwhile. A body out of the ordinary is not
// tracked.
func Track(doc *ojson.Doc, body []byte) (release func()) {
	if off.Load() || doc == nil || doc.Len() != len(body) {
		return func() {}
	}
	t := &tracked{doc: doc}
	raw := unsafe.String(unsafe.SliceData(body), len(body))
	first, ok := t.scan(raw)
	if !ok {
		t.messages.free()
		return func() {}
	}
	// A Doc rescans its text for every Get until its second edit splits it into
	// members. Writing a member's own text back twice changes nothing and gets it
	// there, after which finding a member costs a few comparisons.
	if first.plain {
		_ = doc.SetRaw(first.key, first.val)
		_ = doc.SetRaw(first.key, first.val)
	}
	docs.Store(doc, t)
	return t.end
}

type member struct {
	key, val string
	plain    bool // the key can be used as a path
}

// scan outlines the messages of raw and checks that no top-level key repeats. An
// edit never adds a key that is already there, so that stays true.
func (t *tracked) scan(raw string) (first member, ok bool) {
	p := parser{s: raw}
	if len(raw) > math.MaxInt32 || p.next() != '{' {
		return first, false
	}
	p.i++
	var keys []field
	for {
		k, okKey := p.key()
		if !okKey || len(keys) == 2*maxFields || hasKey(raw, keys, k.of(raw)) {
			return first, false
		}
		lo := p.i
		if k.of(raw) == "messages" && raw[lo] == '[' {
			o := newOutline("")
			p.o, t.messages = o, o
			if !p.array(true) {
				return first, false
			}
			p.o = nil
			o.raw = raw[lo:p.i]
			o.rebase(int32(lo))
		} else if _, okValue := p.skip(); !okValue {
			return first, false
		}
		if len(keys) == 0 {
			first = member{key: k.of(raw), val: raw[lo:p.i]}
			_, first.plain = word(raw[k.lo-1 : k.hi+1])
			first.plain = first.plain && strings.Trim(first.key, "0123456789") != ""
		}
		keys = append(keys, field{key: k})
		more, okSep := p.sep('}')
		if !okSep {
			return first, false
		}
		if !more {
			return first, p.next() == 0 && p.i == len(raw)
		}
	}
}

// rebase makes the positions of o relative to by.
func (o *outline) rebase(by int32) {
	for i := range o.messages {
		m := &o.messages[i]
		m.at = shift(m.at, -by)
		if m.role.hi > 0 {
			m.role = shift(m.role, -by)
		}
		if m.content.hi > 0 {
			m.content = shift(m.content, -by)
		}
	}
	for _, fields := range [][]field{o.fields, o.blockFields} {
		for i := range fields {
			fields[i] = field{shift(fields[i].key, -by), shift(fields[i].val, -by)}
		}
	}
	for i := range o.blocks {
		if b := &o.blocks[i]; b.typ.hi > 0 {
			b.typ = shift(b.typ, -by)
		}
	}
}

func trackedDoc(doc *ojson.Doc) *tracked {
	if doc == nil || off.Load() {
		return nil
	}
	if t, ok := docs.Load(doc); ok {
		return t.(*tracked)
	}
	return nil
}

// current returns an outline of doc's member key as it is now, reusing *known
// when its text still matches. It returns nil when there is no array under key,
// or none that can be outlined.
func current(doc *ojson.Doc, key string, known **outline) (*outline, ojson.Result) {
	r := doc.Get(key)
	if !r.IsArray() {
		return nil, r
	}
	o := *known
	if o == nil || o.raw != r.Raw { // compares pointers first
		keepText(doc, key, r.Raw)
		o.free()
		if o = outlineOf(r.Raw, key == "messages"); o == nil {
			o = &outline{raw: r.Raw, odd: true}
		}
		*known = o
	} else if unsafe.StringData(o.raw) != unsafe.StringData(r.Raw) {
		keepText(doc, key, r.Raw)
		o.raw = r.Raw
	}
	if o.odd {
		return nil, r
	}
	return o, r
}

// keepText writes back the text Get had to put together from the pieces an edit
// left, so that the next Get returns it as it is.
func keepText(doc *ojson.Doc, key, raw string) { _ = doc.SetRaw(key, raw) }

func messagesOf(doc *ojson.Doc) (*outline, ojson.Result) {
	t := trackedDoc(doc)
	if t == nil {
		return nil, doc.Get("messages")
	}
	return current(doc, "messages", &t.messages)
}

// Messages returns doc's messages when a block of one of the given types may be
// among them, and an empty result when there is certainly none.
func Messages(doc *ojson.Doc, types ...string) ojson.Result {
	o, r := messagesOf(doc)
	if o != nil && !o.hasType(types...) {
		return ojson.Result{}
	}
	return r
}

// AdvisorMessages is Messages for the blocks that carry the advisor tool's state,
// which can also stand inside a tool result.
func AdvisorMessages(doc *ojson.Doc) ojson.Result {
	o, r := messagesOf(doc)
	if o != nil && !o.advisorResult && !o.hasType("server_tool_use", "advisor_tool_result", advisorResultType) {
		return ojson.Result{}
	}
	return r
}

// SystemMessages returns an array of the messages with the role system.
func SystemMessages(doc *ojson.Doc) ojson.Result {
	o, r := messagesOf(doc)
	if o == nil {
		return r
	}
	var out []byte
	for _, m := range o.messages {
		if o.roleOf(m) != "system" {
			continue
		}
		out = append(append(out, ','), m.at.of(o.raw)...)
	}
	if out == nil {
		return ojson.Result{}
	}
	out[0] = '['
	return ojson.ParseBytes(append(out, ']'))
}

// EmptyTextMessages is Messages for text blocks whose text is "".
func EmptyTextMessages(doc *ojson.Doc) ojson.Result {
	o, r := messagesOf(doc)
	if o == nil {
		return r
	}
	for _, b := range o.blocks {
		if o.typeOf(b) == "text" && o.value(o.blockFieldsOf(b), "text") == `""` {
			return r
		}
	}
	return ojson.Result{}
}

// ToolIDMessages returns doc's messages unless every tool call ID in them is made
// of letters, digits, '_' and '-'.
func ToolIDMessages(doc *ojson.Doc) ojson.Result {
	o, r := messagesOf(doc)
	if o == nil {
		return r
	}
	for _, b := range o.blocks {
		key := ""
		switch o.typeOf(b) {
		case "tool_use":
			key = "id"
		case "tool_result":
			key = "tool_use_id"
		default:
			continue
		}
		if raw := o.value(o.blockFieldsOf(b), key); len(raw) > 2 && raw[0] == '"' && !portable(raw[1:len(raw)-1]) {
			return r
		}
	}
	return ojson.Result{}
}

func portable(id string) bool {
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// SignaturesSettled reports that no tool call carries a field another provider
// adds to it, and that settled accepts the signature of every thinking block. A
// block without a signature passes "". False means yes or unknown.
func SignaturesSettled(doc *ojson.Doc, settled func(signature string) bool) bool {
	t := trackedDoc(doc)
	if t == nil {
		return false
	}
	o, _ := current(doc, "messages", &t.messages)
	if o == nil {
		return false
	}
	for _, b := range o.blocks {
		switch o.typeOf(b) {
		case "tool_use":
			for _, f := range o.blockFieldsOf(b) {
				switch f.key.of(o.raw) {
				case "type", "id", "name", "input", "cache_control", "caller":
				default:
					return false
				}
			}
		case "thinking":
			signature := ""
			if raw := o.value(o.blockFieldsOf(b), "signature"); raw != "" {
				signature = ojson.Parse(raw).String()
			}
			if !settled(signature) {
				return false
			}
		}
	}
	return true
}

// AnySignature reports whether match accepts the signature of a thinking block, or
// that it cannot tell.
func AnySignature(doc *ojson.Doc, match func(signature string) bool) bool {
	t := trackedDoc(doc)
	if t == nil {
		return true
	}
	o, r := current(doc, "messages", &t.messages)
	if o == nil {
		return r.Exists()
	}
	for _, b := range o.blocks {
		if o.typeOf(b) != "thinking" {
			continue
		}
		if raw := o.value(o.blockFieldsOf(b), "signature"); raw != "" && match(ojson.Parse(raw).String()) {
			return true
		}
	}
	return false
}

// Sound reports that doc is valid JSON and that no top-level key repeats. False
// means no or unknown. The messages are validated once per request, so asking again
// costs little.
func Sound(doc *ojson.Doc) bool {
	t := trackedDoc(doc)
	if t == nil {
		return false
	}
	o, _ := current(doc, "messages", &t.messages)
	if o == nil || !o.isValid() {
		return false
	}
	w := restWriter{messages: o.raw}
	if _, err := doc.WriteTo(&w); err != nil {
		return false
	}
	return ojson.ValidBytes(w.rest)
}

// restWriter keeps what a Doc writes, with an empty array instead of its messages.
// A Doc writes a long unedited value as it is, in one piece.
type restWriter struct {
	messages string
	rest     []byte
}

func (w *restWriter) Write(p []byte) (int, error) {
	if len(p) == len(w.messages) && len(p) > 0 && unsafe.SliceData(p) == unsafe.StringData(w.messages) {
		w.rest = append(w.rest, "[]"...)
	} else {
		w.rest = append(w.rest, p...)
	}
	return len(p), nil
}

// UniqueMessages reports that doc has only one member messages.
func UniqueMessages(doc *ojson.Doc) bool { return trackedDoc(doc) != nil }

// EachCacheControl calls visit for every cache_control of a tool, a system block,
// a content block and the request itself, in that order, with the path of what
// carries it, until visit returns false. It reports false when it cannot tell
// where they are, and has not called visit then.
func EachCacheControl(doc *ojson.Doc, visit func(path string, cacheControl ojson.Result) bool) bool {
	t := trackedDoc(doc)
	if t == nil {
		return false
	}
	type found struct{ path, raw string }
	var buf [8]found
	all := buf[:0]
	for _, part := range []struct {
		key   string
		known **outline
	}{{"tools", &t.tools}, {"system", &t.system}} {
		o, r := current(doc, part.key, part.known)
		if o == nil {
			if r.IsArray() {
				return false
			}
			continue
		}
		for i, m := range o.messages {
			if raw := o.value(o.fieldsOf(m), "cache_control"); raw != "" {
				all = append(all, found{part.key + "." + strconv.Itoa(i), raw})
			}
		}
	}
	o, r := current(doc, "messages", &t.messages)
	if o == nil && r.Exists() {
		return false
	}
	if o != nil {
		for i, m := range o.messages {
			for j, b := range o.blocksOf(m) {
				if raw := o.value(o.blockFieldsOf(b), "cache_control"); raw != "" {
					all = append(all, found{"messages." + strconv.Itoa(i) + ".content." + strconv.Itoa(j), raw})
				}
			}
		}
	}
	if top := doc.Get("cache_control"); top.Exists() {
		all = append(all, found{"", top.Raw})
	}
	for _, f := range all {
		if !visit(f.path, ojson.Parse(f.raw)) {
			break
		}
	}
	return true
}
