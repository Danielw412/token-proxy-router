package codexinput

import "math/bits"

// This file is a strict JSON scanner: every function returns the index after
// what it read, or -1 when the text is not valid JSON (RFC 8259) or is nested
// deeper than maxDepth. It accepts nothing that ojson.Valid rejects, which the
// fuzz test checks.

const (
	maxDepth = 128
	lsb      = 0x0101010101010101
	msb      = 0x8080808080808080
)

func load(s string, i int) uint64 {
	b := s[i : i+8]
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

// stops marks the bytes of w a string scan must look at: quotes, backslashes
// and control characters. Only the lowest mark is exact.
func stops(w uint64) uint64 {
	q, b := w^lsb*'"', w^lsb*'\\'
	return ((w-lsb*0x20)&^w | (q-lsb)&^q | (b-lsb)&^b) & msb
}

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' }

func space(s string, i int) int {
	for i < len(s) && isSpace(s[i]) {
		i++
	}
	return i
}

// simpleEscape marks the bytes that make a two-byte escape after a backslash.
var simpleEscape = [256]bool{'"': true, '\\': true, '/': true, 'b': true, 'f': true, 'n': true, 'r': true, 't': true}

// text reads the string whose opening quote is at i.
func text(s string, i int) (end int, escaped bool) {
	i++
	for i < len(s) {
		if i+8 <= len(s) {
			m := stops(load(s, i))
			if m == 0 {
				i += 8
				continue
			}
			i += bits.TrailingZeros64(m) >> 3
		} else if c := s[i]; c >= ' ' && c != '"' && c != '\\' {
			i++
			continue
		}
		switch {
		case s[i] == '"':
			return i + 1, escaped
		case s[i] != '\\' || i+1 >= len(s):
			return -1, false
		case simpleEscape[s[i+1]]:
			i += 2
		case s[i+1] == 'u' && i+6 <= len(s) && hex(s[i+2]) && hex(s[i+3]) && hex(s[i+4]) && hex(s[i+5]):
			i += 6
		default:
			return -1, false
		}
		escaped = true
	}
	return -1, false
}

func hex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func digits(s string, i int) int {
	from := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == from {
		return -1
	}
	return i
}

func number(s string, i int) int {
	if s[i] == '-' {
		i++
	}
	if i < len(s) && s[i] == '0' {
		i++
	} else if i = digits(s, i); i < 0 {
		return -1
	}
	if i < len(s) && s[i] == '.' {
		if i = digits(s, i+1); i < 0 {
			return -1
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		i = digits(s, i)
	}
	return i
}

func literal(s string, i int, want string) int {
	if len(s)-i < len(want) || s[i:i+len(want)] != want {
		return -1
	}
	return i + len(want)
}

// value reads any value at i.
func value(s string, i, depth int) int {
	if i >= len(s) || depth > maxDepth {
		return -1
	}
	switch c := s[i]; c {
	case '"':
		end, _ := text(s, i)
		return end
	case '{':
		i = space(s, i+1)
		if i < len(s) && s[i] == '}' {
			return i + 1
		}
		for {
			if i >= len(s) || s[i] != '"' {
				return -1
			}
			if i, _ = text(s, i); i < 0 {
				return -1
			}
			if i = space(s, i); i >= len(s) || s[i] != ':' {
				return -1
			}
			if i = value(s, space(s, i+1), depth+1); i < 0 {
				return -1
			}
			more, next := after(s, i, '}')
			if !more {
				return next
			}
			i = next
		}
	case '[':
		return elements(s, i, func(i int) int { return value(s, i, depth+1) })
	case 't':
		return literal(s, i, "true")
	case 'f':
		return literal(s, i, "false")
	case 'n':
		return literal(s, i, "null")
	default:
		if c == '-' || c >= '0' && c <= '9' {
			return number(s, i)
		}
		return -1
	}
}

// after reads what follows a member or element: a comma, when there is more, or
// the closing bracket.
func after(s string, i int, closing byte) (more bool, next int) {
	if i = space(s, i); i >= len(s) {
		return false, -1
	}
	switch s[i] {
	case ',':
		return true, space(s, i+1)
	case closing:
		return false, i + 1
	}
	return false, -1
}

// members reads the object at i. visit gets each key and the index of its value,
// and returns the index after that value. A key with an escape counts as invalid
// here: it may spell a key that a caller looks for.
func members(s string, i int, visit func(key string, i int) int) int {
	i = space(s, i+1)
	if i < len(s) && s[i] == '}' {
		return i + 1
	}
	for {
		if i >= len(s) || s[i] != '"' {
			return -1
		}
		end, escaped := text(s, i)
		if end < 0 || escaped {
			return -1
		}
		key := s[i+1 : end-1]
		if i = space(s, end); i >= len(s) || s[i] != ':' {
			return -1
		}
		if i = space(s, i+1); i >= len(s) {
			return -1
		}
		if i = visit(key, i); i < 0 {
			return -1
		}
		more, next := after(s, i, '}')
		if !more {
			return next
		}
		i = next
	}
}

// elements reads the array at i the way members reads an object.
func elements(s string, i int, visit func(i int) int) int {
	i = space(s, i+1)
	if i < len(s) && s[i] == ']' {
		return i + 1
	}
	for {
		if i >= len(s) {
			return -1
		}
		if i = visit(i); i < 0 {
			return -1
		}
		more, next := after(s, i, ']')
		if !more {
			return next
		}
		i = next
	}
}
