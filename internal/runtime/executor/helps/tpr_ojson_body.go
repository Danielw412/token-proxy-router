package helps

import (
	"io"
	"iter"
	"net/http"
	"sync"

	"github.com/MoeForge/moego/ojson"
)

// tprDocBody streams a Doc like ojsonDocReadCloser, without the pipe and the
// goroutine behind it: handing over every chunk between two goroutines wakes a
// thread each time. A coroutine runs Doc.WriteTo and stops at every chunk until Read
// has copied it out.
type tprDocBody struct {
	mu     sync.Mutex
	doc    *ojson.Doc // until the first Read or WriteTo
	next   func() ([]byte, bool)
	stop   func()
	rest   []byte // what Read has not copied yet of the last chunk
	err    error  // of Doc.WriteTo
	closed bool
}

func newTPRDocBody(doc *ojson.Doc) io.ReadCloser {
	if doc == nil || doc.Len() == 0 {
		return http.NoBody
	}
	return &tprDocBody{doc: doc}
}

// tprChunkWriter passes what it is given to a coroutine's yield.
type tprChunkWriter func([]byte) bool

func (yield tprChunkWriter) Write(p []byte) (int, error) {
	if len(p) > 0 && !yield(p) {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func (b *tprDocBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, io.ErrClosedPipe
	}
	if len(p) == 0 {
		return 0, nil
	}
	if b.doc != nil {
		doc := b.doc
		b.doc = nil
		b.next, b.stop = iter.Pull(func(yield func([]byte) bool) {
			_, b.err = doc.WriteTo(tprChunkWriter(yield))
		})
	}
	n := 0
	for n < len(p) {
		if len(b.rest) == 0 && !b.advance() {
			if n > 0 {
				return n, nil
			}
			return 0, b.end()
		}
		copied := copy(p[n:], b.rest)
		b.rest = b.rest[copied:]
		n += copied
	}
	return n, nil
}

// advance gets the next chunk. It is valid until the next call.
func (b *tprDocBody) advance() bool {
	if b.next == nil {
		return false
	}
	var ok bool
	b.rest, ok = b.next()
	return ok
}

func (b *tprDocBody) end() error {
	if b.err != nil {
		return b.err
	}
	return io.EOF
}

func (b *tprDocBody) WriteTo(w io.Writer) (int64, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	doc := b.doc
	b.doc = nil
	if doc != nil {
		// w may block, and Close must not wait for it.
		b.mu.Unlock()
		return doc.WriteTo(w)
	}
	b.mu.Unlock()
	return io.Copy(w, struct{ io.Reader }{b})
}

func (b *tprDocBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed, b.doc, b.rest = true, nil, nil
	if b.stop != nil {
		b.stop()
	}
	return nil
}
