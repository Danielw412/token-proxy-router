package engine

import (
	"net/textproto"
	"strings"
	"unicode/utf8"
)

// headerNames is a set of headers to look for, whatever case they are written in.
// Reading a header map costs one pass over it, however many names there are.
type headerNames struct {
	byLength [48][]headerName
	initials string // the letters the names start with, in both cases
	// unusual rewrites a header name with spaces or letters outside ASCII, which HTTP
	// does not allow, to what it counts as.
	unusual func(string) string
}

type headerName struct {
	name  string // in canonical form
	index int
}

// foundHeader is a header's value and the name it was sent under.
type foundHeader struct{ name, value string }

func newHeaderNames(unusual func(string) string, names []string) *headerNames {
	n := &headerNames{unusual: unusual}
	for i, name := range names {
		n.byLength[len(name)] = append(n.byLength[len(name)], headerName{textproto.CanonicalMIMEHeaderKey(name), i})
		if initial := strings.ToLower(name[:1]); !strings.Contains(n.initials, initial) {
			n.initials += initial + strings.ToUpper(initial)
		}
	}
	return n
}

// find returns the index of the name this header has, or -1.
func (n *headerNames) find(header string) int {
	if header == "" {
		return -1
	}
	if c := header[0]; c > ' ' && c < utf8.RuneSelf && strings.IndexByte(n.initials, c) < 0 {
		return -1
	}
	if i := n.lookup(header); i >= 0 {
		return i
	}
	for i := range len(header) {
		if c := header[i]; c <= ' ' || c >= utf8.RuneSelf {
			return n.lookup(n.unusual(header))
		}
	}
	return -1
}

func (n *headerNames) lookup(header string) int {
	if len(header) < len(n.byLength) {
		for _, h := range n.byLength[len(header)] {
			if header == h.name || strings.EqualFold(header, h.name) {
				return h.index
			}
		}
	}
	return -1
}

// put stores a header's value. Of a header sent in several spellings, the first
// in byte order counts, which is the canonical one if it is among them.
func (f *foundHeader) put(name, value string) {
	if f.name == "" || name < f.name {
		f.name, f.value = name, value
	}
}
