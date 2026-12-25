package codexinput

import (
	"io"
	"strings"
	"unsafe"
)

// Segments is a body in pieces. Pieces of the input array are views of it, so a
// copy of a request body for the logs costs next to nothing while the array is in
// memory anyway.
type Segments struct {
	input string
	parts []string
}

// Segment returns what w writes. input is the array that most of it comes from.
func Segment(w io.WriterTo, input string) (*Segments, error) {
	s := &Segments{input: input}
	_, err := w.WriteTo(s)
	return s, err
}

// Write adds p. A chunk that lies inside the input's memory becomes a part of that
// string, which never changes. Anything else is copied.
func (s *Segments) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	from, at := uintptr(unsafe.Pointer(unsafe.StringData(s.input))), uintptr(unsafe.Pointer(unsafe.SliceData(p)))
	if off := at - from; at >= from && off <= uintptr(len(s.input)) && uintptr(len(p)) <= uintptr(len(s.input))-off {
		s.parts = append(s.parts, s.input[off:off+uintptr(len(p))])
	} else {
		s.parts = append(s.parts, string(p))
	}
	return len(p), nil
}

// Bytes returns the body in one piece.
func (s *Segments) Bytes() []byte { return []byte(strings.Join(s.parts, "")) }
