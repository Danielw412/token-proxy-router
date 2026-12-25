// Package reqbody answers questions about a large request body without scanning
// it once per question.
//
// A coding agent sends its whole conversation with every request, so a body is
// often hundreds of kilobytes, and nearly all of that is text no router code
// looks at. Upstream asks dozens of small questions about it, each with its own
// walk. This package walks the body once and keeps an outline: which messages
// there are, and which fields each content block has.
//
// Every function here gives up on anything out of the ordinary: a key twice in
// one object, a key with escapes, a value of an unexpected type, broken
// structure. The caller then runs upstream's code as if this package did not
// exist, so an answer is either the same or not given.
package reqbody

import (
	"math"
	"strings"
	"sync"

	"github.com/MoeForge/moego/ojson"
)

// span is a byte range of the text an outline was built from.
type span struct{ lo, hi int32 }

func (s span) of(raw string) string { return raw[s.lo:s.hi] }

// field is one member of an object. key has no quotes, val is raw JSON.
type field struct{ key, val span }

// block is one element of a message's content array.
type block struct {
	typ    span // the type without quotes, empty when there is none
	fields span // indexes into outline.blockFields
}

// message is one element of the array.
type message struct {
	at      span
	role    span // without quotes, empty when there is none
	content span // raw JSON, empty when there is none
	fields  span // indexes into outline.fields
	blocks  span // indexes into outline.blocks
}

// outline describes an array of objects such as messages, tools or system. All
// positions are relative to raw, so it holds for any text with the same bytes.
type outline struct {
	raw         string
	messages    []message
	fields      []field
	blocks      []block
	blockFields []field
	// advisorResult reports a string advisor_redacted_result somewhere inside a
	// block, below the fields the outline lists.
	advisorResult bool
	// evictOnComplete reports the raw text "evict_on_complete", with quotes.
	evictOnComplete bool
	// odd marks a text that cannot be outlined, so that it is not tried again.
	odd bool
	// checked and valid hold the result of isValid.
	checked, valid bool
}

// outlines holds outlines for reuse, because their slices grow with every message.
var outlines = sync.Pool{New: func() any { return new(outline) }}

func newOutline(raw string) *outline {
	o := outlines.Get().(*outline)
	*o = outline{raw: raw, messages: o.messages[:0], fields: o.fields[:0], blocks: o.blocks[:0], blockFields: o.blockFields[:0]}
	return o
}

// free makes o available for another text. Nothing may use it afterwards.
func (o *outline) free() {
	if o != nil {
		o.raw = ""
		outlines.Put(o)
	}
}

// isValid reports whether the outlined text is valid JSON, inside strings too.
func (o *outline) isValid() bool {
	if !o.checked {
		o.checked, o.valid = true, ojson.Valid(o.raw)
	}
	return o.valid
}

const (
	advisorResultType = "advisor_redacted_result"
	evictOnComplete   = "evict_on_complete"
	// maxFields bounds the members of one object, whose keys are compared with
	// each other.
	maxFields = 32
)

// parser reads JSON text from left to right. It checks the structure it walks
// through, but not the inside of strings, numbers and skipped containers.
type parser struct {
	s string
	i int
	o *outline
}

func (p *parser) space() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\r', '\n':
			p.i++
		default:
			return
		}
	}
}

// next skips whitespace and returns the byte there, or 0 at the end.
func (p *parser) next() byte {
	p.space()
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

// stringEnd returns the index of the quote that closes the string whose contents
// start at i, or -1.
func stringEnd(s string, i int) int {
	from := i
	for end := min(i+16, len(s)); from < end; from++ {
		if s[from] == '"' {
			return from
		}
		if s[from] == '\\' {
			break
		}
	}
	for {
		j := strings.IndexByte(s[from:], '"')
		if j < 0 {
			return -1
		}
		q := from + j
		k := q
		for k > i && s[k-1] == '\\' {
			k--
		}
		if (q-k)&1 == 0 {
			return q
		}
		from = q + 1
	}
}

// StringEnd returns the index of the quote that closes the JSON string whose
// contents start at body[i], or -1.
func StringEnd(body []byte, i int) int { return stringEnd(view(body), i) }

// str reads the string at p.i, whose opening quote is there, and returns its
// contents.
func (p *parser) str() (span, bool) {
	lo := p.i + 1
	hi := stringEnd(p.s, lo)
	if hi < 0 {
		return span{}, false
	}
	p.i = hi + 1
	if hi-lo == len(evictOnComplete) && p.o != nil && p.s[lo:hi] == evictOnComplete {
		p.o.evictOnComplete = true
	}
	return span{int32(lo), int32(hi)}, true
}

// skip moves past the value at p.i and returns its range.
func (p *parser) skip() (span, bool) {
	lo := p.i
	if lo >= len(p.s) {
		return span{}, false
	}
	switch p.s[lo] {
	case '"':
		if _, ok := p.str(); !ok {
			return span{}, false
		}
	case '{', '[':
		if !p.skipContainer() {
			return span{}, false
		}
	default:
		for p.i < len(p.s) && scalarByte(p.s[p.i]) {
			p.i++
		}
		if !scalar(p.s[lo:p.i]) {
			return span{}, false
		}
	}
	return span{int32(lo), int32(p.i)}, true
}

func scalarByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c == '-' || c == '+' || c == '.' || c == 'E'
}

// scalar reports whether s is a literal or a number.
func scalar(s string) bool {
	switch s {
	case "":
		return false
	case "true", "false", "null":
		return true
	}
	return ojson.Valid(s)
}

func (p *parser) skipContainer() bool {
	depth := 0
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case '"':
			s, ok := p.str()
			if !ok {
				return false
			}
			p.watch(s)
			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				p.i++
				return true
			}
		}
		p.i++
	}
	return false
}

// watch looks at a string inside a skipped container. Six bytes spell one
// escaped character, so a longer string cannot decode to the word.
func (p *parser) watch(s span) {
	n := int(s.hi - s.lo)
	if p.o == nil || p.o.advisorResult || n < len(advisorResultType) || n > 6*len(advisorResultType) {
		return
	}
	text := s.of(p.s)
	if text == advisorResultType {
		p.o.advisorResult = true
	} else if strings.Contains(text, `\u`) && ojson.Parse(p.s[s.lo-1:s.hi+1]).String() == advisorResultType {
		p.o.advisorResult = true
	}
}

// key reads a member's key and colon and stops at its value. Keys with escapes
// are refused.
func (p *parser) key() (span, bool) {
	if p.next() != '"' {
		return span{}, false
	}
	k, ok := p.str()
	if !ok || strings.IndexByte(k.of(p.s), '\\') >= 0 || p.next() != ':' {
		return span{}, false
	}
	p.i++
	return k, p.next() != 0
}

// sep reads what follows a member or element: a comma, or the closing bracket.
func (p *parser) sep(closing byte) (more, ok bool) {
	switch p.next() {
	case ',':
		p.i++
		return true, true
	case closing:
		p.i++
		return false, true
	}
	return false, false
}

func hasKey(raw string, fields []field, key string) bool {
	for _, f := range fields {
		if f.key.of(raw) == key {
			return true
		}
	}
	return false
}

// word reports whether raw is a string of lower-case letters, digits and
// underscores, which is how roles and types are written. Upstream trims and folds
// some of them, which changes nothing for a word.
func word(raw string) (span, bool) {
	if len(raw) < 2 || raw[0] != '"' {
		return span{}, false
	}
	for i := 1; i < len(raw)-1; i++ {
		c := raw[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return span{}, false
		}
	}
	return span{1, int32(len(raw) - 1)}, true
}

func shift(s span, by int32) span { return span{s.lo + by, s.hi + by} }

// outlineOf returns the outline of raw, an array of objects. With blocks set, a
// content array is outlined too and content of any other type than a string or an
// array is refused. It returns nil when raw is anything out of the ordinary.
func outlineOf(raw string, blocks bool) *outline {
	if len(raw) > math.MaxInt32 {
		return nil
	}
	o := newOutline(raw)
	p := parser{s: raw, o: o}
	if !p.array(blocks) || p.next() != 0 || p.i != len(raw) {
		o.free()
		return nil
	}
	return o
}

func (p *parser) array(blocks bool) bool {
	if p.next() != '[' {
		return false
	}
	p.i++
	if p.next() == ']' {
		p.i++
		return true
	}
	for {
		if p.next() != '{' || !p.message(blocks) {
			return false
		}
		more, ok := p.sep(']')
		if !ok {
			return false
		}
		if !more {
			return true
		}
	}
}

func (p *parser) message(blocks bool) bool {
	o := p.o
	first := int32(len(o.fields))
	m := message{at: span{lo: int32(p.i)}, blocks: span{int32(len(o.blocks)), int32(len(o.blocks))}}
	p.i++
	if p.next() == '}' {
		p.i++
	} else {
		for {
			k, ok := p.key()
			if !ok {
				return false
			}
			name := k.of(p.s)
			if len(o.fields)-int(first) == maxFields || hasKey(p.s, o.fields[first:], name) {
				return false
			}
			var v span
			if blocks && name == "content" && p.s[p.i] == '[' {
				lo := int32(p.i)
				if !p.content() {
					return false
				}
				v = span{lo, int32(p.i)}
				m.blocks.hi = int32(len(o.blocks))
			} else if v, ok = p.skip(); !ok {
				return false
			}
			if blocks {
				switch name {
				case "content":
					if c := p.s[v.lo]; c != '"' && c != '[' {
						return false
					}
					m.content = v
				case "role":
					role, plain := word(v.of(p.s))
					if !plain {
						return false
					}
					m.role = shift(role, v.lo)
				}
			}
			o.fields = append(o.fields, field{k, v})
			more, ok := p.sep('}')
			if !ok {
				return false
			}
			if !more {
				break
			}
		}
	}
	m.at.hi, m.fields = int32(p.i), span{first, int32(len(o.fields))}
	o.messages = append(o.messages, m)
	return true
}

func (p *parser) content() bool {
	o := p.o
	p.i++
	if p.next() == ']' {
		p.i++
		return true
	}
	for {
		if p.next() != '{' {
			return false
		}
		p.i++
		first := int32(len(o.blockFields))
		var b block
		if p.next() == '}' {
			p.i++
		} else {
			for {
				k, ok := p.key()
				if !ok {
					return false
				}
				name := k.of(p.s)
				if len(o.blockFields)-int(first) == maxFields || hasKey(p.s, o.blockFields[first:], name) {
					return false
				}
				v, ok := p.skip()
				if !ok {
					return false
				}
				if name == "type" {
					typ, plain := word(v.of(p.s))
					if !plain {
						return false
					}
					b.typ = shift(typ, v.lo)
				}
				o.blockFields = append(o.blockFields, field{k, v})
				more, ok := p.sep('}')
				if !ok {
					return false
				}
				if !more {
					break
				}
			}
		}
		b.fields = span{first, int32(len(o.blockFields))}
		o.blocks = append(o.blocks, b)
		more, ok := p.sep(']')
		if !ok {
			return false
		}
		if !more {
			return true
		}
	}
}

func (o *outline) roleOf(m message) string { return m.role.of(o.raw) }
func (o *outline) typeOf(b block) string   { return b.typ.of(o.raw) }

func (o *outline) fieldsOf(m message) []field { return o.fields[m.fields.lo:m.fields.hi] }
func (o *outline) blocksOf(m message) []block { return o.blocks[m.blocks.lo:m.blocks.hi] }
func (o *outline) blockFieldsOf(b block) []field {
	return o.blockFields[b.fields.lo:b.fields.hi]
}

// value returns the raw JSON of the field named key, or "".
func (o *outline) value(fields []field, key string) string {
	for _, f := range fields {
		if f.key.of(o.raw) == key {
			return f.val.of(o.raw)
		}
	}
	return ""
}

// hasType reports whether any block has one of the types.
func (o *outline) hasType(types ...string) bool {
	for _, b := range o.blocks {
		typ := o.typeOf(b)
		for _, t := range types {
			if typ == t {
				return true
			}
		}
	}
	return false
}
