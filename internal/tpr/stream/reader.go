package stream

import (
	"bytes"
	"context"
	"io"
)

const bufferSize = 32 << 10

var (
	frameEnd  = []byte("\n\n")
	dataField = []byte("\ndata:")
)

// Reader sits between an upstream reply and the scanner that reads its lines. It
// passes the bytes on unchanged until Start. From then on it takes whole plain deltas
// out and sends them down the lane, as long as the lane accepts them.
//
// It relies on one property of a line scanner: it asks for more bytes only after it
// has returned every line it was given. So when Read is called, the executor has
// already dealt with all earlier events, and order is kept.
type Reader struct {
	ctx    context.Context
	body   io.Reader
	format Format
	lane   *Lane
	owner  uint64
	ready  func() bool
	log    func(line []byte)

	started bool
	primed  bool // a plain delta has taken the normal path
	tail    [2]byte
	fresh   bool // nothing has been passed on yet

	buf   []byte
	start int // buf[start:end] has been read but not passed on
	end   int
	pass  int // buf[start:start+pass] goes to the scanner next
	err   error
}

// NewReader wraps an upstream reply. The context decides the lane.
func NewReader(ctx context.Context, body io.Reader, format Format) *Reader {
	lane := FromContext(ctx)
	return &Reader{ctx: ctx, body: body, format: format, lane: lane, owner: lane.claim(), fresh: true}
}

// Start begins taking plain deltas out, once ready (if any) reports true. The first
// one always takes the normal path, so the executor sees that tokens have started. log
// gets the lines the scanner no longer sees, in as few pieces as keep the same meaning.
// ready and log run on the goroutine that reads.
func (r *Reader) Start(ready func() bool, log func(line []byte)) {
	if r.lane == nil {
		return
	}
	r.started, r.ready, r.log = true, ready, log
}

// atFrameStart reports whether all bytes passed on so far are whole events.
func (r *Reader) atFrameStart() bool {
	return r.fresh || r.tail == [2]byte{'\n', '\n'}
}

func (r *Reader) passed(p []byte) {
	switch n := len(p); {
	case n >= 2:
		r.tail = [2]byte{p[n-2], p[n-1]}
	case n == 1:
		r.tail = [2]byte{r.tail[1], p[0]}
	default:
		return
	}
	r.fresh = false
}

func (r *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.start == r.end && r.err == nil && !(r.started && r.lane.usable(r.owner)) {
		n, err := r.body.Read(p)
		r.passed(p[:n])
		return n, err
	}
	for {
		if r.pass == 0 && r.start < r.end {
			r.pass = r.next()
		}
		if r.pass > 0 {
			n := copy(p, r.buf[r.start:r.start+r.pass])
			r.passed(p[:n])
			r.start += n
			r.pass -= n
			return n, nil
		}
		if r.err != nil {
			return 0, r.err
		}
		r.fill()
	}
}

// fill reads once more from the upstream.
func (r *Reader) fill() {
	if r.buf == nil {
		r.buf = make([]byte, bufferSize)
	}
	if r.start > 0 {
		r.end = copy(r.buf, r.buf[r.start:r.end])
		r.start = 0
	}
	n, err := r.body.Read(r.buf[r.end:])
	r.end += n
	r.err = err
}

// next deals with the buffered bytes. It sends the plain deltas they start with down
// the lane and returns how many bytes after them go to the scanner. 0 means it needs
// more bytes to tell.
func (r *Reader) next() (pass int) {
	pending := r.buf[r.start:r.end]
	defer func() {
		// A bug here must not end the reply, let alone the server.
		if recover() != nil {
			r.lane.Off()
			pass = r.end - r.start
		}
	}()
	if !r.atFrameStart() {
		return r.restOfFrame(pending)
	}
	size, count, last := 0, 0, ""
	n, name, v := deltaFrame(r.format, pending)
	if v == plain && (!r.primed || !r.lane.usable(r.owner) || (r.ready != nil && !r.ready())) {
		r.primed = true
		return n
	}
	for v == plain {
		size, count, last = size+n, count+1, name
		n, name, v = deltaFrame(r.format, pending[size:])
	}
	if count > 0 {
		if !r.lane.send(r.ctx, r.owner, pending[:size], count, last) {
			return size
		}
		r.logFrames(pending[:size])
		r.start += size
		pending = pending[size:]
	}
	if len(pending) == 0 {
		return 0
	}
	if v == partial && r.err == nil && len(pending) < len(r.buf) {
		return 0
	}
	if end := bytes.Index(pending, frameEnd); end >= 0 {
		return end + len(frameEnd)
	}
	return len(pending)
}

// restOfFrame returns the length up to and including the blank line that ends the
// event the scanner has already seen part of.
func (r *Reader) restOfFrame(pending []byte) int {
	if r.tail[1] == '\n' && pending[0] == '\n' {
		return 1
	}
	if end := bytes.Index(pending, frameEnd); end >= 0 {
		return end + len(frameEnd)
	}
	return len(pending)
}

// logFrames reports frames in two pieces, split before the last data line. The
// request log then reads as if it had been given every line.
func (r *Reader) logFrames(frames []byte) {
	if r.log == nil {
		return
	}
	split := bytes.LastIndex(frames, dataField) + 1
	r.log(frames[:split])
	r.log(frames[split : len(frames)-len(frameEnd)])
}
