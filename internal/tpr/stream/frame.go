package stream

import "bytes"

// Format is the protocol of a stream whose upstream and client speak the same one.
type Format uint8

const (
	// Responses is the OpenAI Responses stream, as Codex uses it.
	Responses Format = iota
	// Messages is the Anthropic Messages stream, as Claude Code uses it.
	Messages
)

// Plain deltas are the events that carry a few tokens of text, reasoning or tool
// input. They are nearly all of a stream, and no stage between the upstream and the
// client does anything with one but pass it on.
//
// deltaFrame recognises only the exact shape the providers send:
//
//	event: <type>\n
//	data: {"type":"<type>", ...}\n
//	\n
//
// with a complete, valid JSON object whose every member is on the event's list, each
// at most once, with the expected kind of value. Anything else is not a plain delta
// and takes the normal path, so an error, a usage report, a model name or an unknown
// field can never be mistaken for one.

type valueKind uint8

const (
	kindType   valueKind = iota // the string that repeats the event type
	kindString                  // any string
	kindNumber                  // a non-negative integer
	kindEmpty                   // an empty array
	kindDelta                   // the Messages delta object
)

type member struct {
	name string
	kind valueKind
}

type deltaEvent struct {
	name    string
	line    []byte // "event: <name>\n"
	members []member
}

func newDeltaEvent(name string, members ...member) deltaEvent {
	return deltaEvent{name: name, line: []byte("event: " + name + "\n"), members: append([]member{{"type", kindType}}, members...)}
}

var responsesDeltas = func() []deltaEvent {
	common := []member{{"sequence_number", kindNumber}, {"item_id", kindString}, {"output_index", kindNumber}, {"delta", kindString}, {"obfuscation", kindString}}
	with := func(more ...member) []member { return append(append([]member{}, common...), more...) }
	return []deltaEvent{
		newDeltaEvent("response.output_text.delta", with(member{"content_index", kindNumber}, member{"logprobs", kindEmpty})...),
		newDeltaEvent("response.function_call_arguments.delta", with()...),
		newDeltaEvent("response.custom_tool_call_input.delta", with()...),
		newDeltaEvent("response.reasoning_summary_text.delta", with(member{"summary_index", kindNumber})...),
		newDeltaEvent("response.reasoning_text.delta", with(member{"content_index", kindNumber})...),
		newDeltaEvent("response.refusal.delta", with(member{"content_index", kindNumber})...),
	}
}()

var messagesDeltas = []deltaEvent{newDeltaEvent("content_block_delta", member{"index", kindNumber}, member{"delta", kindDelta})}

// messagesInner maps a Messages delta's type to its one other member.
var messagesInner = []struct{ kind, field string }{
	{"text_delta", "text"}, {"input_json_delta", "partial_json"}, {"thinking_delta", "thinking"},
}

func (f Format) events() []deltaEvent {
	if f == Messages {
		return messagesDeltas
	}
	return responsesDeltas
}

var dataPrefix = []byte("data: ")

type verdict uint8

const (
	other   verdict = iota // not a plain delta
	partial                // the bytes so far could still become one
	plain
)

// deltaFrame looks at the start of buf. For a plain delta it returns the frame's
// length and its event name.
func deltaFrame(f Format, buf []byte) (n int, name string, v verdict) {
	events := f.events()
	var event *deltaEvent
	for i := range events {
		line := events[i].line
		if bytes.HasPrefix(buf, line) {
			event = &events[i]
			break
		}
		if len(buf) < len(line) && bytes.HasPrefix(line, buf) {
			return 0, "", partial
		}
	}
	if event == nil {
		return 0, "", other
	}
	rest := buf[len(event.line):]
	if len(rest) < len(dataPrefix) {
		if bytes.HasPrefix(dataPrefix, rest) {
			return 0, "", partial
		}
		return 0, "", other
	}
	if !bytes.HasPrefix(rest, dataPrefix) {
		return 0, "", other
	}
	rest = rest[len(dataPrefix):]
	end := bytes.IndexByte(rest, '\n')
	if end < 0 {
		return 0, "", partial
	}
	// A complete data line is acted on without waiting for the blank line, so once
	// it is here the frame is either whole or not ours.
	if len(rest) < end+2 || rest[end+1] != '\n' {
		return 0, "", other
	}
	if !plainDelta(event, rest[:end]) {
		return 0, "", other
	}
	return len(event.line) + len(dataPrefix) + end + 2, event.name, plain
}

// parser reads the small JSON subset plain deltas use.
type parser struct {
	b  []byte
	at int
}

func (p *parser) space() {
	for p.at < len(p.b) && (p.b[p.at] == ' ' || p.b[p.at] == '\t') {
		p.at++
	}
}

// take skips white space and consumes c.
func (p *parser) take(c byte) bool {
	p.space()
	if p.at < len(p.b) && p.b[p.at] == c {
		p.at++
		return true
	}
	return false
}

// text consumes a string and returns what is between its quotes, and whether that
// has no escapes.
func (p *parser) text() (raw []byte, clean, ok bool) {
	if !p.take('"') {
		return nil, false, false
	}
	start := p.at
	clean = true
	for p.at < len(p.b) {
		switch c := p.b[p.at]; {
		case c == '"':
			raw = p.b[start:p.at]
			p.at++
			return raw, clean, true
		case c < 0x20:
			return nil, false, false
		case c == '\\':
			clean = false
			p.at++
			if p.at >= len(p.b) {
				return nil, false, false
			}
			switch p.b[p.at] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				if p.at+4 >= len(p.b) {
					return nil, false, false
				}
				for _, h := range p.b[p.at+1 : p.at+5] {
					if (h < '0' || h > '9') && (h < 'a' || h > 'f') && (h < 'A' || h > 'F') {
						return nil, false, false
					}
				}
				p.at += 4
			default:
				return nil, false, false
			}
		}
		p.at++
	}
	return nil, false, false
}

func (p *parser) number() bool {
	p.space()
	start := p.at
	for p.at < len(p.b) && p.b[p.at] >= '0' && p.b[p.at] <= '9' {
		p.at++
	}
	return p.at > start && (p.b[start] != '0' || p.at == start+1)
}

// object consumes an object, calling each for every member name. each consumes the
// value.
func (p *parser) object(each func(name []byte) bool) bool {
	if !p.take('{') {
		return false
	}
	for {
		name, clean, ok := p.text()
		if !ok || !clean || !p.take(':') || !each(name) {
			return false
		}
		if p.take(',') {
			continue
		}
		return p.take('}')
	}
}

func plainDelta(event *deltaEvent, data []byte) bool {
	p := parser{b: data}
	seen := 0
	ok := p.object(func(name []byte) bool {
		for i, m := range event.members {
			if string(name) != m.name {
				continue
			}
			if seen&(1<<i) != 0 {
				return false
			}
			seen |= 1 << i
			switch m.kind {
			case kindType:
				value, _, okText := p.text()
				return okText && string(value) == event.name
			case kindString:
				_, _, okText := p.text()
				return okText
			case kindNumber:
				return p.number()
			case kindEmpty:
				return p.take('[') && p.take(']')
			case kindDelta:
				return p.messagesDelta()
			}
		}
		return false
	})
	p.space()
	// The event type is the first member on the list.
	return ok && seen&1 != 0 && p.at == len(p.b)
}

// messagesDelta consumes the delta object of a content_block_delta. Its type comes
// first, as the provider sends it.
func (p *parser) messagesDelta() bool {
	at, field := 0, ""
	ok := p.object(func(name []byte) bool {
		at++
		value, _, okText := p.text()
		if !okText {
			return false
		}
		switch at {
		case 1:
			if string(name) != "type" {
				return false
			}
			for _, inner := range messagesInner {
				if string(value) == inner.kind {
					field = inner.field
					return true
				}
			}
			return false
		case 2:
			return string(name) == field
		}
		return false
	})
	return ok && at == 2
}
