// Package codexinput reads the input items of a Responses request once, so that
// the many request passes between a client and Codex need not walk them again.
//
// A Codex CLI request is mostly history: hundreds of messages, tool calls and
// tool outputs that every pass walks and leaves alone. Parse sorts the items into
// plain ones, which no pass changes or takes a decision from, and special ones.
// The passes can then run on Lean, a body whose input holds the special items
// only. See internal/runtime/executor/tpr_codex_input.go.
//
// Parse vouches only for bodies it understands completely. It returns nil for
// malformed JSON, repeated or escaped keys, tool outputs without a call ID and
// anything else that needs the original code.
package codexinput

import (
	"strings"
	"unsafe"

	"github.com/MoeForge/moego/ojson"
)

// Body is a parsed Responses request.
type Body struct {
	// Input is the text of the input array.
	Input string
	// Items holds every input item, as Result.Array returns them.
	Items []ojson.Result
	// Special holds the indices of the items a pass may change or decide on.
	Special []int
	// PlainIDs reports that every item ID is one Codex accepts as it is.
	PlainIDs bool
	// Compaction reports a compaction item.
	Compaction bool

	body       string
	start, end int // of Input in body
}

// view returns b as a string without a copy. Request bodies are never changed in
// place: ojson.Doc relies on that in the same way.
func view(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }

// Parse reads body. It returns nil when the original code has to look at it.
func Parse(body []byte) *Body {
	s := view(body)
	i := space(s, 0)
	if i >= len(s) || s[i] != '{' {
		return nil
	}
	b := &Body{body: s, PlainIDs: true}
	end := members(s, i, func(key string, i int) int {
		if key != "input" {
			return value(s, i, 1)
		}
		if s[i] != '[' || b.Input != "" {
			return -1
		}
		b.start, b.end = i, b.items(s, i)
		if b.end < 0 {
			return -1
		}
		b.Input = s[i:b.end]
		return b.end
	})
	if end < 0 || space(s, end) != len(s) || b.Input == "" {
		return nil
	}
	return b
}

// Lean returns the body with only the special items in its input.
func (b *Body) Lean() []byte {
	size := len(b.body) - len(b.Input) + 2
	for _, i := range b.Special {
		size += len(b.Items[i].Raw) + 1
	}
	out := append(make([]byte, 0, size), b.body[:b.start]...)
	out = append(out, '[')
	for n, i := range b.Special {
		if n > 0 {
			out = append(out, ',')
		}
		out = append(out, b.Items[i].Raw...)
	}
	out = append(out, ']')
	return append(out, b.body[b.end:]...)
}

func (b *Body) items(s string, i int) int {
	b.Items = make([]ojson.Result, 0, min(max(len(s)/1024, 8), 4096))
	return elements(s, i, func(i int) int {
		if s[i] != '{' {
			return -1
		}
		end, special := b.item(s, i)
		if end < 0 {
			return -1
		}
		if special {
			b.Special = append(b.Special, len(b.Items))
		}
		b.Items = append(b.Items, ojson.Result{Type: ojson.JSON, Raw: s[i:end], Index: i})
		return end
	})
}

// The keys of an item that a pass reads. Each may occur once.
const (
	keyType = 1 << iota
	keyRole
	keyID
	keyCallID
	keyArguments
	keyContent
	keyOutput
)

func keyBit(key string) int {
	switch key {
	case "type":
		return keyType
	case "role":
		return keyRole
	case "id":
		return keyID
	case "call_id":
		return keyCallID
	case "arguments":
		return keyArguments
	case "content":
		return keyContent
	case "output":
		return keyOutput
	}
	return 0
}

// item reads the item at i and reports whether it is special.
func (b *Body) item(s string, i int) (end int, special bool) {
	var (
		seen           int
		typ, id        string
		linked, noArgs bool
	)
	end = members(s, i, func(key string, i int) int {
		if key == "prompt_cache_breakpoint" {
			return -1
		}
		bit := keyBit(key)
		if seen&bit != 0 {
			return -1
		}
		seen |= bit
		if (bit == keyContent || bit == keyOutput) && s[i] == '[' {
			audio, end := parts(s, i)
			special = special || audio
			return end
		}
		if s[i] != '"' || bit == 0 || bit == keyContent || bit == keyOutput {
			if bit == keyType {
				return -1
			}
			return value(s, i, 3)
		}
		end, escaped := text(s, i)
		if end < 0 {
			return -1
		}
		v := s[i+1 : end-1]
		switch bit {
		case keyArguments:
			// An escape may spell a space, so only a visible first byte counts.
			noArgs = v == "" || v[0] <= ' ' || v[0] >= 0x7f || v[0] == '\\'
		case keyID:
			id = v
			if escaped {
				id = "\\" // not an ID Codex accepts
			}
		default:
			if escaped {
				return -1
			}
			switch bit {
			case keyType:
				typ = v
			case keyRole:
				special = special || v == "system"
			case keyCallID:
				linked = v != "" && strings.TrimSpace(v) == v
			}
		}
		return end
	})
	if end < 0 || strings.TrimSpace(typ) != typ {
		return -1, false
	}
	switch typ {
	case "", "message", "reasoning", "custom_tool_call", "local_shell_call", "local_shell_call_output", "image_generation_call":
	case "function_call":
		special = special || noArgs
	case "function_call_output", "custom_tool_call_output":
		if !linked {
			return -1, false
		}
	case "clock_call", "clock_call_output", "reasoning_deadline":
		return -1, false
	case "compaction":
		b.Compaction, special = true, true
	default:
		special = true
	}
	b.PlainIDs = b.PlainIDs && plainID(typ, id)
	return end, special
}

// parts reads the content or output array at i. A pass rewrites input_audio parts
// and removes cache breakpoints.
func parts(s string, i int) (audio bool, end int) {
	end = elements(s, i, func(i int) int {
		if s[i] != '{' {
			return value(s, i, 4)
		}
		typed := false
		return members(s, i, func(key string, i int) int {
			switch key {
			case "prompt_cache_breakpoint":
				return -1
			case "type":
				if typed || s[i] != '"' {
					return -1
				}
				typed = true
				end, escaped := text(s, i)
				if end < 0 || escaped {
					return -1
				}
				audio = audio || s[i+1:end-1] == "input_audio"
				return end
			}
			return value(s, i, 5)
		})
	})
	return audio, end
}

// plainID reports whether helps.SanitizeCodexInputItemIDs leaves the ID of an item
// of this type alone.
func plainID(typ, id string) bool {
	if id == "" {
		return true
	}
	prefix := ""
	switch typ {
	case "message":
		prefix = "msg"
	case "reasoning":
		prefix = "rs"
	case "function_call":
		prefix = "fc"
	case "custom_tool_call":
		prefix = "ctc"
	case "custom_tool_call_output":
		prefix = "ctco"
	case "tool_search_call":
		prefix = "tsc"
	}
	if len(id) > 64 || !strings.HasPrefix(id, prefix) {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
